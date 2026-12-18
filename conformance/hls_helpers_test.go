package conformance

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/internal/rtpserver/rtptest"
)

const (
	// hlsRootDir 是官方镜像里 hls.m3u8 默认存放根目录（hls_save_path 默认值 ./hls_root，相对可执行文件目录）；
	// Go 版测试台把 /opt/media/ 下的路径映射到运行目录，所以两边用同一个路径取文件。
	hlsRootDir = "/opt/media/bin/hls_root"
	// hlsFPS 是素材帧率，hlsGOP 是关键帧间隔：GOP 刚好 1 秒，方便推算切片边界。
	hlsFPS = 15
	hlsGOP = 15
	// hlsFrames 是主用例推的帧数：10 秒的视频，按默认 2 秒切片会切出 5 段。
	hlsFrames = 150
	// hlsPace 是推流端每帧之间的间隔，只是控制推流节奏，不是在等结果。
	hlsPace = 20 * time.Millisecond
	// hlsPollTimeout 是等切片、文件出现或消失的最长时间；hlsPollInterval 是轮询间隔。
	hlsPollTimeout  = 30 * time.Second
	hlsPollInterval = 100 * time.Millisecond
	// hlsFileTimeout 是一次取远端文件（docker cp 或本地复制）的上限。
	hlsFileTimeout = 30 * time.Second
	// hlsPlayHook 和 hlsNotFoundHook 是 on_play、on_stream_not_found 的 Hook 路径。
	hlsPlayHook     = "/index/hook/on_play"
	hlsNotFoundHook = "/index/hook/on_stream_not_found"
	// hlsHookWait 是等 Hook 到达的最长时间。
	hlsHookWait = 20 * time.Second
)

// hlsSkippedHeaders 是 doc 观测里不记录的响应头：Date 是当前时间，Connection 和 Keep-Alive 取决于取回时是否保持连接，
// 都不是 HLS 的行为。
var hlsSkippedHeaders = []string{"Date", "Connection", "Keep-Alive"}

var (
	// hlsSegNameRE 匹配切片文件名：<日期>/<小时>/<分-秒>_<序号>.ts，日期、小时、分秒取自服务器的本地时间。
	hlsSegNameRE = regexp.MustCompile(`\d{4}-\d{2}-\d{2}/\d{2}/\d{2}-\d{2}_(\d+)\.ts`)
	// hlsBareSegRE 匹配 vod.m3u8 里不带日期和小时目录的切片名：整行只有分-秒、序号和 .ts 后缀。
	hlsBareSegRE = regexp.MustCompile(`(?m)^\d{2}-\d{2}_(\d+)\.ts$`)
	// hlsProgramTimeRE 匹配 m3u8 里的 EXT-X-PROGRAM-DATE-TIME 行。
	hlsProgramTimeRE = regexp.MustCompile(`#EXT-X-PROGRAM-DATE-TIME:[^\n]*`)
	// hlsCookieRE 匹配响应头里的 ZLM_HTTP_COOKIE：随机值、过期时间和作用路径。
	hlsCookieRE = regexp.MustCompile(`^ZLM_HTTP_COOKIE=[0-9a-f]{32};expires=[^;]+;path=(.*)$`)
	// hlsDirDateRE 匹配目录树里切片所在的日期和小时目录。
	hlsDirDateRE = regexp.MustCompile(`\d{4}-\d{2}-\d{2}/\d{2}/`)
)

// hlsUnits 按指定 GOP 造 n 个接入单元：关键帧用素材第一个单元（带 SPS、PPS、IDR），其余循环用素材里的 P 帧，
// 这样帧数和关键帧位置可以随意指定，而码流内容固定。
func hlsUnits(t *testing.T, gop, n int) [][]byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "testdata", "media", "h264_320x240_15.h264"))
	if err != nil {
		t.Fatal(err)
	}
	src := rtptest.H264AccessUnits(data)
	out := make([][]byte, 0, n)
	for i := range n {
		if i%gop == 0 {
			out = append(out, src[0])
			continue
		}
		out = append(out, src[1+(i%gop-1)%(len(src)-1)])
	}
	return out
}

// hlsPushOptions 是一次推流的参数。
type hlsPushOptions struct {
	ssrc   uint32
	frames int
	gop    int
	audio  *rtptest.Audio
}

// hlsPush 往收流端口以 UDP 推 PS 流，每个视频帧之间停 hlsPace；推完才返回。
func hlsPush(t *testing.T, port int, o hlsPushOptions) {
	t.Helper()
	if o.gop == 0 {
		o.gop = hlsGOP
	}
	pkts, err := rtptest.PSRTP(hlsUnits(t, o.gop, o.frames), rtptest.Options{SSRC: o.ssrc, FPS: hlsFPS, Audio: o.audio})
	if err != nil {
		t.Fatal(err)
	}
	conn := rtpUDPConn(t, port)
	for _, p := range pkts {
		if _, err := conn.Write(p); err != nil {
			t.Fatal(err)
		}
		if p[1]&0x80 != 0 {
			time.Sleep(hlsPace) // 推流节奏：每帧一个间隔，不是等结果
		}
	}
}

// hlsOpen 打开只收视频的 RTP 端口（app 固定是 rtp），extra 是追加的 openRtpServer 参数。
func hlsOpen(c *harness.Case, stream string, extra ...string) int {
	kv := append([]string{"port", "0", "stream_id", stream, "only_track", "2"}, extra...)
	return rtpOpen(c, kv...)
}

// hlsIndexPath 是某一路流在磁盘上的 hls.m3u8 路径。
func hlsIndexPath(stream string) string {
	return hlsRootDir + "/rtp/" + stream + "/hls.m3u8"
}

// hlsRemoteText 取远端文件的文本，不记入观测；文件不存在返回 false。
func hlsRemoteText(t *testing.T, srv harness.Server, remote string) (string, bool) {
	t.Helper()
	local := filepath.Join(t.TempDir(), "remote")
	ctx, cancel := context.WithTimeout(context.Background(), hlsFileTimeout)
	defer cancel()
	err := srv.CopyFrom(ctx, remote, local)
	if errors.Is(err, harness.ErrRemoteNotExist) {
		return "", false
	}
	if err != nil {
		t.Fatalf("取远端文件 %s: %v", remote, err)
	}
	data, err := os.ReadFile(local)
	if err != nil {
		t.Fatal(err)
	}
	return string(data), true
}

// hlsWaitFile 轮询远端文件直到 ok 认可它的内容（ok 为空表示只要存在），返回最后一次读到的内容；超时让用例失败。
func hlsWaitFile(t *testing.T, srv harness.Server, remote string, ok func(string) bool) string {
	t.Helper()
	deadline := time.Now().Add(hlsPollTimeout)
	for time.Now().Before(deadline) {
		if text, exists := hlsRemoteText(t, srv, remote); exists && (ok == nil || ok(text)) {
			return text
		}
		time.Sleep(hlsPollInterval) // 轮询间隔，不是等结果：条件由文件内容判断，上面有总超时
	}
	t.Fatalf("文件 %s 在 %v 内没有达到期望状态", remote, hlsPollTimeout)
	return ""
}

// hlsWaitGone 先等索引消失，再等切片目录消失。两步共用一个截止时间，避免清理期间反复复制整段视频。
// 最多轮询约 300 轮，只有明确报告远端路径不存在才能结束该步。
func hlsWaitGone(t *testing.T, srv harness.Server, index string) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), hlsPollTimeout)
	defer cancel()
	ticker := time.NewTicker(hlsPollInterval)
	defer ticker.Stop()
	for _, remote := range []string{index, path.Dir(index)} {
		for ctx.Err() == nil {
			err := srv.CopyFrom(ctx, remote, filepath.Join(t.TempDir(), "remote"))
			if errors.Is(err, harness.ErrRemoteNotExist) {
				break
			}
			if err != nil {
				return fmt.Errorf("检查 %s: %w", remote, err)
			}
			select {
			case <-ctx.Done():
			case <-ticker.C:
			}
		}
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("等待删除 %s（上限 %v）: %w", remote, hlsPollTimeout, err)
		}
	}
	return nil
}

// hlsFullWindow 判断 m3u8 是否已经走到 150 帧推完之后的最终窗口：默认参数下留 3 段、序号从 1 开始。
func hlsFullWindow(text string) bool {
	return strings.Count(text, "#EXTINF:") == 3 && strings.Contains(text, "#EXT-X-MEDIA-SEQUENCE:1\n")
}

// hlsMaskText 把文本里随服务器时钟变化的切片名和节目时间换成固定占位，其余字节不动。
func hlsMaskText(s string) string {
	s = hlsSegNameRE.ReplaceAllString(s, "<date>/<hour>/<min-sec>_${1}.ts")
	s = hlsBareSegRE.ReplaceAllString(s, "<min-sec>_${1}.ts")
	return hlsProgramTimeRE.ReplaceAllString(s, "#EXT-X-PROGRAM-DATE-TIME:<time>")
}

// hlsIndexRules 是 m3u8 正文里随服务器时钟变化的部分：切片名里的日期、小时、分秒和节目时间，其余逐字比对。
func hlsIndexRules() []harness.Rule {
	return []harness.Rule{
		{
			In: harness.InBody, Regex: `(\d{4}-\d{2}-\d{2}/\d{2}/\d{2}-\d{2})_\d+\.ts`, Shape: `\d{4}-\d{2}-\d{2}/\d{2}/\d{2}-\d{2}`,
			Tag: "seg_time", Optional: true,
			Reason: "切片名里的日期、小时、分秒取自服务器当前的本地时间，每次运行不同；序号和 .ts 后缀仍逐字比对",
		},
		{
			In: harness.InBody, Regex: `#EXT-X-PROGRAM-DATE-TIME:([^\n]*)`, Shape: `\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z`,
			Tag: "program_time", Optional: true,
			Reason: "节目时间是切片首帧对应的服务器系统时间，每次运行不同；格式（UTC、毫秒、尾缀 Z）仍然校验",
		},
	}
}

// hlsHTTPRules 是播放请求响应的规则：m3u8 正文的时间部分，加上 Cookie 头里的随机值和过期时间（响应没有 Cookie 头时不算失败）。
func hlsHTTPRules() []harness.Rule {
	return append(hlsIndexRules(), accessCookieRules()...)
}

// hlsGet 发一次 GET 播放请求并记录观测，请求带 Host 头和 extra 里的头。
func hlsGet(c *harness.Case, target string, extra ...harness.Header) harness.Response {
	headers := append([]harness.Header{{Name: "Host", Value: "{{host}}"}}, extra...)
	return c.HTTP(harness.Request{Method: "GET", Target: target, Headers: headers}, hlsHTTPRules()...)
}

// hlsCookiePair 取响应里 ZLM_HTTP_COOKIE 的 name=value；没有就让用例失败。
func hlsCookiePair(t *testing.T, resp harness.Response) string {
	t.Helper()
	for _, h := range resp.Headers {
		if strings.EqualFold(h.Name, "Set-Cookie") && strings.HasPrefix(h.Value, "ZLM_HTTP_COOKIE=") {
			pair, _, _ := strings.Cut(h.Value, ";")
			return pair
		}
	}
	t.Fatalf("响应里没有 ZLM_HTTP_COOKIE: %+v", resp.Headers)
	return ""
}

// hlsNoCookie 断言响应没有下发 Cookie（带着有效 Cookie 的请求，服务端不重复下发的场合用不到；这里给被拒后的重复请求用）。
func hlsNoCookie(t *testing.T, resp harness.Response) {
	t.Helper()
	for _, h := range resp.Headers {
		if strings.EqualFold(h.Name, "Set-Cookie") {
			t.Fatalf("不该下发 Cookie: %s", h.Value)
		}
	}
}

// hlsFetched 是一次不记入观测的 HTTP 取回结果。
type hlsFetched struct {
	status int
	header http.Header
	body   []byte
}

// hlsFetch 对被测服务发一次 GET（不记观测），extra 是附加请求头。
func hlsFetch(srv harness.Server, target string, extra []harness.Header) (hlsFetched, error) {
	req, err := http.NewRequest(http.MethodGet, srv.HTTPBaseURL()+target, nil)
	if err != nil {
		return hlsFetched{}, err
	}
	for _, h := range extra {
		req.Header.Set(h.Name, h.Value)
	}
	client := &http.Client{Timeout: hlsFileTimeout, Transport: &http.Transport{DisableCompression: true, DisableKeepAlives: true}}
	resp, err := client.Do(req)
	if err != nil {
		return hlsFetched{}, err
	}
	defer resp.Body.Close() //nolint:errcheck // 尽力清理：只读响应体
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return hlsFetched{}, err
	}
	return hlsFetched{status: resp.StatusCode, header: resp.Header, body: body}, nil
}

// hlsFetchDoc 把一次取回整理成可比对的文档：状态、关键响应头、正文大小和 sha256。
// 二进制正文（TS 切片）不整段写进金样，只记大小和哈希；很短的错误正文原文记录。
func hlsFetchDoc(f hlsFetched) map[string]any {
	headers := map[string]any{}
	for name, values := range f.header {
		if slices.Contains(hlsSkippedHeaders, name) {
			continue
		}
		headers[name] = hlsMaskCookie(strings.Join(values, ", "))
	}
	sum := sha256.Sum256(f.body)
	doc := map[string]any{"status": f.status, "headers": headers, "size": len(f.body), "sha256": hex.EncodeToString(sum[:])}
	if f.status >= http.StatusBadRequest && len(f.body) < 256 {
		doc["text"] = string(f.body)
	}
	return doc
}

// hlsMaskCookie 把 Set-Cookie 里的随机值和过期时间换成占位；不是这种 Cookie 的值原样返回。
func hlsMaskCookie(v string) string {
	m := hlsCookieRE.FindStringSubmatch(v)
	if m == nil {
		return v
	}
	return "ZLM_HTTP_COOKIE=<cookie>;expires=<date>;path=" + m[1]
}

// hlsFetchObserve 取一个资源并把结果记成 doc 观测（名字是 name）。
func hlsFetchObserve(c *harness.Case, name, target string, extra ...harness.Header) {
	c.Doc(name, func(srv harness.Server) (any, error) {
		f, err := hlsFetch(srv, target, extra)
		if err != nil {
			return nil, err
		}
		return hlsFetchDoc(f), nil
	})
}

// hlsDiskDoc 把某一路流的切片目录整棵取回，整理成 doc 观测：每个文件的相对路径（日期、小时换成占位）、
// m3u8 的文本（切片名换成占位）、切片的大小和 sha256。官方版和 Go 版的切片字节要一模一样，所以哈希不放宽。
func hlsDiskDoc(t *testing.T, c *harness.Case, name, stream string) {
	t.Helper()
	hlsDiskDocAt(t, c, name, hlsRootDir+"/rtp/"+stream)
}

// hlsDiskDocAt 和 hlsDiskDoc 一样，只是目录由调用方给出（自定义保存路径、带虚拟主机目录的场合）。
func hlsDiskDocAt(t *testing.T, c *harness.Case, name, remote string) {
	t.Helper()
	c.Doc(name, func(srv harness.Server) (any, error) { return hlsDiskTree(t, srv, remote) })
}

// hlsDiskTree 取回远端目录并遍历成文档；目录不存在记成 exists:false。
func hlsDiskTree(t *testing.T, srv harness.Server, remote string) (any, error) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "tree")
	ctx, cancel := context.WithTimeout(context.Background(), hlsFileTimeout)
	defer cancel()
	if err := srv.CopyFrom(ctx, remote, root); err != nil {
		if errors.Is(err, harness.ErrRemoteNotExist) {
			return map[string]any{"exists": false}, nil
		}
		return nil, err
	}
	var rels []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return walkErr
		}
		rel, err := filepath.Rel(root, path)
		rels = append(rels, filepath.ToSlash(rel))
		return err
	})
	if err != nil {
		return nil, err
	}
	files := make([]map[string]any, 0, len(rels))
	for _, rel := range rels {
		f, err := hlsFileDoc(root, rel)
		if err != nil {
			return nil, err
		}
		files = append(files, f)
	}
	slices.SortStableFunc(files, hlsFileDocCompare)
	return map[string]any{"exists": true, "files": files}, nil
}

// hlsSegIndexRE 从换成占位后的切片路径里取出前缀和序号。
var hlsSegIndexRE = regexp.MustCompile(`^(.*_)(\d+)\.ts$`)

// hlsFileDocCompare 给目录里的文件文档排序：先按换成占位后的路径（同一前缀的切片按序号的数值），再按大小、sha256。
// 不按真实文件名排：真实文件名里的分秒取自运行时的时钟，两个切片是否跨秒会改变它们的先后，
// 同样内容的目录会排成不同的顺序，金样就不稳定。
func hlsFileDocCompare(a, b map[string]any) int {
	pa, pb := a["path"].(string), b["path"].(string)
	ma, mb := hlsSegIndexRE.FindStringSubmatch(pa), hlsSegIndexRE.FindStringSubmatch(pb)
	if ma != nil && mb != nil && ma[1] == mb[1] {
		na, nb := hlsAtoi(ma[2]), hlsAtoi(mb[2])
		if na != nb {
			return na - nb
		}
	} else if c := strings.Compare(pa, pb); c != 0 {
		return c
	}
	sa, _ := a["size"].(int)
	sb, _ := b["size"].(int)
	if sa != sb {
		return sa - sb
	}
	ha, _ := a["sha256"].(string)
	hb, _ := b["sha256"].(string)
	return strings.Compare(ha, hb)
}

// hlsAtoi 把只含数字的串转成整数；调用处的正则已保证是数字。
func hlsAtoi(s string) int {
	n := 0
	for _, c := range s {
		n = n*10 + int(c-'0')
	}
	return n
}

// hlsFileDoc 整理目录树里的一个文件：m3u8 记文本，其余记大小和 sha256。
func hlsFileDoc(root, rel string) (map[string]any, error) {
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return nil, err
	}
	doc := map[string]any{"path": hlsDirDateRE.ReplaceAllString(hlsMaskText(rel), "<date>/<hour>/")}
	if strings.HasSuffix(rel, ".m3u8") {
		doc["text"] = hlsMaskText(string(data))
		return doc, nil
	}
	sum := sha256.Sum256(data)
	doc["size"] = len(data)
	doc["sha256"] = hex.EncodeToString(sum[:])
	return doc, nil
}

// hlsInfoRules 是 getMediaInfo 里随运行变化的字段：计数、时间、端口和地址；轨道的编码、宽高、帧率、采样参数、就绪状态
// 和读者数不放宽。RTP 推流源的 originSock.identifier 是流名，固定不变，也逐字比对。
func hlsInfoRules() []harness.Rule {
	const num = `[0-9]+`
	return []harness.Rule{
		volatileRule("aliveSecond", num, "seconds", "流存活秒数随时间变化"),
		volatileRule("bytesSpeed", num, "speed", "码率随推流节奏变化"),
		volatileRule("createStamp", num, "stamp", "建流时间戳"),
		volatileRule("totalBytes", num, "bytes", "已收字节数取决于取样时刻"),
		volatileRule("originSock.local_ip", `[0-9a-f.:]+`, "ip", "官方版在容器里监听双栈地址，Go 版在本机，地址不同"),
		volatileRule("originSock.local_port", num, "port", "端口由测试台分配"),
		volatileRule("originSock.peer_ip", `[0-9a-f.:]+`, "ip", "推流端地址取决于 docker 网络"),
		volatileRule("originSock.peer_port", num, "port", "推流端临时端口"),
		volatileRule("tracks[*].duration", num, "duration", "已收时长取决于取样时刻"),
		volatileRule("tracks[*].frames", num, "frames", "已收帧数取决于取样时刻"),
		volatileRule("tracks[*].key_frames", num, "frames", "已收关键帧数取决于取样时刻"),
		volatileRule("tracks[*].gop_size", num, "gop", "GOP 大小取决于取样时刻"),
		volatileRule("tracks[*].gop_interval_ms", num, "gop", "GOP 间隔取决于真实时钟"),
		ignoredNumberBodyLengthRule("计数、时间、字节数、端口"),
	}
}

// hlsPlayerRules 是 getMediaPlayerList 里播放器的连接信息：标识由线程号和 fd 组成，地址端口随环境变化。
// 没有播放器时 data 是空的，一个值都命不中，所以规则都允许不命中。
func hlsPlayerRules() []harness.Rule {
	rules := []harness.Rule{
		volatileRule("data[*].identifier", `[0-9]+-[0-9]+`, "sockid", "连接标识由线程号和 fd 组成"),
		volatileRule("data[*].local_ip", `[0-9a-f.:]+`, "ip", "官方版在容器里，Go 版在本机，地址不同"),
		volatileRule("data[*].local_port", `[0-9]+`, "port", "端口由测试台分配"),
		volatileRule("data[*].peer_ip", `[0-9a-f.:]+`, "ip", "播放端地址取决于 docker 网络，官方版看到的是网关地址"),
		volatileRule("data[*].peer_port", `[0-9]+`, "port", "播放端临时端口"),
	}
	for i := range rules {
		rules[i].Optional = true
	}
	return append(rules, ignoredNumberBodyLengthRule("对端和本端的地址、端口、连接标识"))
}

// hlsAPI 请求一个带通用规则的接口并记录观测。
func hlsAPI(c *harness.Case, name string, rules []harness.Rule, kv ...string) harness.Response {
	return c.HTTP(harness.API(name, kv...), append(rules, apiCommonRules()...)...)
}

// hlsStreamKV 返回定位 hls 流的 schema、vhost、app、stream 四个参数。
func hlsStreamKV(schema, stream string) []string {
	return []string{"schema", schema, "vhost", "__defaultVhost__", "app", "rtp", "stream", stream}
}

// hlsHookCount 返回某个 Hook 路径已收到的请求个数。
func hlsHookCount(hs *harness.HookServer, path string) int {
	n := 0
	for _, r := range hs.Records() {
		if r.Path() == path {
			n++
		}
	}
	return n
}

// hlsHookBaseRules 是各种 Hook 请求里随环境变化的公共部分：Hook 接收器的主机、长度和 mediaServerId。
func hlsHookBaseRules() []harness.Rule {
	return []harness.Rule{
		{In: harness.InHeader("Host"), Equals: "{{hook.host}}", Reason: "容器访问宿主 Hook 的主机名与端口"},
		{In: harness.InHeader("Content-Length"), Shape: `[0-9]+`, Tag: "content_length", Reason: "体里有随运行变化的地址、端口和会话号，位数不同"},
		{In: harness.InBody, Path: "mediaServerId", Equals: "{{mediaServerId}}", Reason: "mediaServerId 与配置一致"},
		{In: harness.InBody, Path: "ip", Shape: `[0-9a-f.:]+`, Tag: "ip", Optional: true, Reason: "容器里看到的是 docker 网关地址，Go 版是 127.0.0.1"},
		{In: harness.InBody, Path: "port", Shape: `[0-9]+`, Tag: "port", Optional: true, Reason: "客户端临时端口"},
	}
}

// hlsHookRules 是播放类 Hook（on_play、on_stream_not_found、on_flow_report）的规则：会话标识由线程号和 fd 组成。
func hlsHookRules() []harness.Rule {
	return append(hlsHookBaseRules(), harness.Rule{
		In: harness.InBody, Path: "id", Shape: `[0-9]+-[0-9]+`, Tag: "sockid", Optional: true, Reason: "会话标识由线程号和 fd 组成",
	})
}

// hlsPublishHookRules 是 RTP 推流的 on_publish 规则：推流会话的标识就是流名。
func hlsPublishHookRules(stream string) []harness.Rule {
	return append(hlsHookBaseRules(), harness.Rule{
		In: harness.InBody, Path: "id", Equals: stream, Reason: "RTP 推流会话的标识就是流名",
	})
}

// hlsPlayHookCase 启动一个 on_play 应答固定为 body 的用例，extra 是额外的配置覆盖。
func hlsPlayHookCase(t *testing.T, mutates, body string, extra ...harness.ConfigOverlay) (*harness.Case, *harness.HookServer) {
	t.Helper()
	hs := harness.StartHookServer(t)
	hs.SetHandler(hlsPlayHook, harness.HookHandler{
		Headers: []harness.Header{{Name: "Content-Type", Value: "application/json"}},
		Body:    []byte(body),
	})
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: mutates, Start: harness.StartOptions{
		Hook: hs, HookNames: []string{"on_play"}, ExtraOverlays: extra,
	}})
	return c, hs
}

// hlsWaitOnline 轮询 isMediaOnline 直到在线状态等于 want，不记入观测；超时让用例失败。
func hlsWaitOnline(t *testing.T, c *harness.Case, schema, stream string, want bool) {
	t.Helper()
	deadline := time.Now().Add(hlsPollTimeout)
	for time.Now().Before(deadline) {
		if rtpQuery(t, c, "isMediaOnline", hlsStreamKV(schema, stream)...)["online"] == want {
			return
		}
		time.Sleep(hlsPollInterval) // 轮询间隔，不是等结果：条件由返回内容判断，上面有总超时
	}
	t.Fatalf("流 %s/%s 的在线状态在 %v 内没有变成 %v", schema, stream, hlsPollTimeout, want)
}

// hlsMustRecords 让用例失败并给出已收到的 Hook 请求个数，用于数量不对的场合。
func hlsMustRecords(t *testing.T, hs *harness.HookServer, path string, want int) {
	t.Helper()
	if got := hlsHookCount(hs, path); got != want {
		t.Fatalf("%s 收到 %d 次，期望 %d 次", path, got, want)
	}
}

// hlsOverlay 简写一条配置覆盖。
func hlsOverlay(section, key, value string) harness.ConfigOverlay {
	return harness.ConfigOverlay{Section: section, Key: key, Value: value}
}
