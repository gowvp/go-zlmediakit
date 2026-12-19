package conformance

import (
	"bytes"
	"context"
	"crypto/md5" //nolint:gosec // 截图目录名就是 url 的 md5，要和官方版一致
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg" // 注册 JPEG 解码器：读截图的尺寸
	_ "image/png"  // 注册 PNG 解码器：读默认截图的尺寸
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

const (
	// snapRemoteRoot 是默认 api.snapRoot（./www/snap）的绝对路径；Go 版测试台把 /opt/media/ 映射到运行目录，两边用同一个写法。
	snapRemoteRoot = "/opt/media/bin/www/snap"
	// snapRemoteLogDir 是默认 ffmpeg.log（./ffmpeg/ffmpeg.log）所在的目录。
	snapRemoteLogDir = "/opt/media/bin/ffmpeg"
	// snapOracleBin 是官方镜像里 ffmpeg 的路径，也是 ffmpeg.bin 的默认值。
	snapOracleBin = "/usr/bin/ffmpeg"
	// snapFetchTimeout 是一次 HTTP 取回的上限：官方版跑在转译环境里，启动 ffmpeg 要一两秒，慢来源再加上超时。
	snapFetchTimeout = 90 * time.Second
	// snapFileTimeout 是从被测服务取一个目录或文件的上限。
	snapFileTimeout = 30 * time.Second
	// snapTextLimit 是文档里记录文本正文的最大字节数，更长的只记长度。
	snapTextLimit = 1024
	// snapLogEnd 是官方版日志头的最后一行，它之后是 ffmpeg 自己的输出。
	snapLogEnd = "#### process log #####\r\n"
	// snapSampleSeconds 是素材 MP4 的时长；snapSampleWidth、snapSampleHeight、snapSampleFPS 是它的画面参数。
	snapSampleSeconds = 3
	snapSampleWidth   = 640
	snapSampleHeight  = 360
	snapSampleFPS     = 25
	// snapGenerateTimeout 是生成素材的上限。
	snapGenerateTimeout = time.Minute
)

var (
	// snapStampRE 匹配截图文件名里的秒级时间戳：<时间戳>.jpeg 或 <时间戳>.jpeg.tmp。
	snapStampRE = regexp.MustCompile(`^(\d+)\.jpeg(\.tmp)?$`)
	// snapPidRE 匹配日志头里的进程号。
	snapPidRE = regexp.MustCompile(`pid=\d+`)
	// snapStampTextRE 匹配日志头里出现的截图临时文件名。
	snapStampTextRE = regexp.MustCompile(`/\d+\.jpeg\.tmp`)
	// snapLogNameRE 匹配日志文件名末尾的进程号。
	snapLogNameRE = regexp.MustCompile(`\.\d+$`)
	// snapRangeRE 匹配 Content-Range 响应头：区间或星号，加整体大小。
	snapRangeRE = regexp.MustCompile(`^bytes (\*|\d+-\d+)/(\d+)$`)
	// snapUnloginCookieRE 匹配未登录接口返回的 Set-Cookie，用于文档里抹掉随机值和时间。
	snapUnloginCookieRE = regexp.MustCompile(`^ZLM_UNLOGIN=[^;]+;expires=[^;]+;path=(/)$`)
)

// snapFetched 是一次 HTTP 取回的结果。
type snapFetched struct {
	status  int
	header  http.Header
	body    []byte
	elapsed time.Duration
}

// snapSampleMP4 生成截图用的素材（H.264 加 AAC 的 MP4），放在用例的临时目录里。
func snapSampleMP4(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sample.mp4")
	ctx, cancel := context.WithTimeout(context.Background(), snapGenerateTimeout)
	defer cancel()
	spec := harness.StreamSpec{
		Video: "h264", Audio: "aac", Duration: snapSampleSeconds * time.Second,
		Width: snapSampleWidth, Height: snapSampleHeight, FPS: snapSampleFPS,
	}
	if err := harness.GenerateFile(ctx, path, spec); err != nil {
		t.Fatalf("生成截图素材: %v", err)
	}
	return path
}

// snapEscape 把参数值编码成 %XX 形式（空格也编成 %20）：查询串里用加号表示空格是另一条解码路径，需要时由用例自己写。
func snapEscape(s string) string {
	return strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
}

// snapTarget 拼出 API 的请求目标：路径加查询串，自带服务的 secret；kv 是成对的参数名和值，按给定顺序排列。
func snapTarget(srv harness.Server, api string, kv ...string) string {
	parts := []string{"secret=" + snapEscape(srv.Secret())}
	for i := 0; i+1 < len(kv); i += 2 {
		parts = append(parts, snapEscape(kv[i])+"="+snapEscape(kv[i+1]))
	}
	return "/index/api/" + api + "?" + strings.Join(parts, "&")
}

// snapGet 向服务发一次 GET 请求（header 是额外的请求头，可以为空），读完整个响应体后返回。
func snapGet(srv harness.Server, target string, header http.Header) (snapFetched, error) {
	ctx, cancel := context.WithTimeout(context.Background(), snapFetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.HTTPBaseURL()+target, nil)
	if err != nil {
		return snapFetched{}, err
	}
	for name, values := range header {
		req.Header[name] = values
	}
	client := &http.Client{Transport: &http.Transport{DisableCompression: true, DisableKeepAlives: true}}
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return snapFetched{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return snapFetched{}, err
	}
	return snapFetched{status: resp.StatusCode, header: resp.Header, body: body, elapsed: time.Since(start)}, nil
}

// snapKind 判断响应体的种类：jpeg、png（默认截图）、text（可打印文本）或 other；图片同时返回宽和高。
func snapKind(body []byte) (kind string, width, height int) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(body))
	if err == nil {
		return format, cfg.Width, cfg.Height
	}
	if snapIsText(body) {
		return "text", 0, 0
	}
	return "other", 0, 0
}

// snapIsText 判断 body 是不是非空的 UTF-8 文本：除了制表符、换行和回车，不含别的控制字符。
func snapIsText(body []byte) bool {
	if len(body) == 0 || !utf8.Valid(body) {
		return false
	}
	for _, r := range string(body) {
		if r < 0x20 && r != '\t' && r != '\n' && r != '\r' || r == 0x7f {
			return false
		}
	}
	return true
}

// snapSum 返回 b 的 sha256 十六进制串。
func snapSum(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// snapLogoSum 读仓库里的 www/logo.png 并返回它的 sha256：默认截图就是这个文件，响应必须逐字节相同。
func snapLogoSum(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(harness.ModuleRoot(t), "www", "logo.png"))
	if err != nil {
		t.Fatal(err)
	}
	return snapSum(data)
}

// snapHeaderDoc 把响应头整理成文档：去掉 Date、Connection、Keep-Alive（取决于时间和连接是否保持，不是接口行为）；
// 截图的 Content-Length 随 ffmpeg 版本变化，成功截图（jpeg）不记；Content-Range 里的整体大小换成占位；
// Set-Cookie 的随机值和过期时间换成占位后照记（官方版 secret 鉴权成功的接口响应也会带它，别的响应不带，多出来或少了都算差异）。
func snapHeaderDoc(f snapFetched, kind string, fullSize int) map[string]any {
	doc := map[string]any{}
	for name, values := range f.header {
		if slices.Contains([]string{"Date", "Connection", "Keep-Alive"}, name) || kind == "jpeg" && name == "Content-Length" {
			continue
		}
		val := strings.Join(values, ", ")
		if name == "Set-Cookie" {
			val = snapMaskUnloginCookie(val)
		}
		doc[name] = snapMaskRange(name, val, fullSize)
	}
	return doc
}

// snapMaskUnloginCookie 把 ZLM_UNLOGIN 的随机值和过期时间换成占位，方便 Go 版与金样比对。
func snapMaskUnloginCookie(v string) string {
	if snapUnloginCookieRE.MatchString(v) {
		return "ZLM_UNLOGIN=<cookie>;expires=<date>;path=/"
	}
	return v
}

// snapMaskRange 在 Content-Range 的整体大小等于 fullSize 时把它换成 <size>，别的头原样返回。
func snapMaskRange(name, value string, fullSize int) string {
	if name != "Content-Range" || fullSize == 0 {
		return value
	}
	m := snapRangeRE.FindStringSubmatch(value)
	if m == nil || m[2] != strconv.Itoa(fullSize) {
		return value
	}
	return "bytes " + m[1] + "/<size>"
}

// snapDoc 把一次 getSnap 的响应整理成可比对的文档：状态、响应头、内容种类和尺寸；
// 默认截图记成 default_snap（和仓库里的 logo.png 逐字节相同），JPEG 只记格式和尺寸（字节随 ffmpeg 版本变），文本原样记。
func snapDoc(f snapFetched, logoSum string) map[string]any {
	kind, w, h := snapKind(f.body)
	doc := map[string]any{"status": f.status, "headers": snapHeaderDoc(f, kind, 0), "kind": kind}
	switch kind {
	case "jpeg":
		doc["image"] = fmt.Sprintf("%dx%d", w, h)
	case "png":
		doc["image"] = fmt.Sprintf("%dx%d", w, h)
		doc["default_snap"] = snapSum(f.body) == logoSum
	case "text":
		doc["text"] = snapText(f.body)
	default:
		doc["size"] = len(f.body)
	}
	return doc
}

// snapText 返回文本正文，过长的只留开头并注明总长度。
func snapText(body []byte) string {
	if len(body) <= snapTextLimit {
		return string(body)
	}
	return fmt.Sprintf("%s…（共 %d 字节）", body[:snapTextLimit], len(body))
}

// snapMD5 返回 s 的 md5 十六进制串，截图目录就是用 url 的 md5 命名的。
func snapMD5(s string) string {
	sum := md5.Sum([]byte(s)) //nolint:gosec // 与官方版保持一致
	return hex.EncodeToString(sum[:])
}

// snapTree 是截图目录取回后的内容：整理后的条目、每个标签目录下的截图时间戳。
type snapTree struct {
	exists  bool
	entries []string
	stamps  map[string][]int64
}

// snapReadTree 取回 remote 目录并整理：labels 把 url 的 md5 目录名换成标签，截图文件名里的时间戳换成 <ts>，
// 目录名后面加斜杠，空文件后面加（空）；目录不存在时 exists 为假。
func snapReadTree(t *testing.T, srv harness.Server, remote string, labels map[string]string) (snapTree, error) {
	t.Helper()
	local := filepath.Join(t.TempDir(), "tree")
	ctx, cancel := context.WithTimeout(context.Background(), snapFileTimeout)
	defer cancel()
	if err := srv.CopyFrom(ctx, remote, local); err != nil {
		if errors.Is(err, harness.ErrRemoteNotExist) {
			return snapTree{}, nil
		}
		return snapTree{}, err
	}
	return snapWalk(local, labels)
}

// snapWalk 遍历本地目录 root，按 snapReadTree 的规则整理每一项。
func snapWalk(root string, labels map[string]string) (snapTree, error) {
	tree := snapTree{exists: true, entries: []string{}, stamps: map[string][]int64{}}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || path == root {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		text, stamp, err := snapEntry(filepath.ToSlash(rel), d, labels)
		if err != nil {
			return err
		}
		tree.entries = append(tree.entries, text)
		if stamp != 0 {
			label, _, _ := strings.Cut(text, "/")
			tree.stamps[label] = append(tree.stamps[label], stamp)
		}
		return nil
	})
	slices.Sort(tree.entries)
	for _, s := range tree.stamps {
		slices.Sort(s)
	}
	return tree, err
}

// snapEntry 整理目录里的一项，返回整理后的文本；如果它是 .jpeg 截图，同时返回文件名里的时间戳，否则返回 0。
func snapEntry(rel string, d os.DirEntry, labels map[string]string) (text string, stamp int64, err error) {
	segs := strings.Split(rel, "/")
	for i, seg := range segs {
		if label, ok := labels[seg]; ok {
			segs[i] = label
		}
	}
	last := len(segs) - 1
	if m := snapStampRE.FindStringSubmatch(segs[last]); m != nil {
		if m[2] == "" {
			stamp, err = strconv.ParseInt(m[1], 10, 64)
		}
		segs[last] = "<ts>.jpeg" + m[2]
	}
	text = strings.Join(segs, "/")
	if d.IsDir() {
		return text + "/", 0, err
	}
	info, infoErr := d.Info()
	if infoErr != nil {
		return "", 0, infoErr
	}
	if info.Size() == 0 {
		text += "（空）"
	}
	return text, stamp, err
}

// snapTreeDoc 把整理后的目录内容变成文档。
func snapTreeDoc(tree snapTree) map[string]any {
	return map[string]any{"exists": tree.exists, "entries": tree.entries}
}

// snapNormalizer 把服务器里随目标变化的文字（ffmpeg 路径、运行目录、地址、md5 目录名）换成占位。
type snapNormalizer struct {
	replacer *strings.Replacer
}

// newSnapNormalizer 按「长的先换」的顺序组装替换表：pairs 是成对的原文和占位，已按调用方给的顺序排列。
func newSnapNormalizer(pairs ...string) snapNormalizer {
	return snapNormalizer{replacer: strings.NewReplacer(pairs...)}
}

// apply 替换文字，再把进程号和截图临时文件的时间戳抹掉。
func (n snapNormalizer) apply(s string) string {
	s = n.replacer.Replace(s)
	s = snapPidRE.ReplaceAllString(s, "pid=<pid>")
	return snapStampTextRE.ReplaceAllString(s, "/<ts>.jpeg.tmp")
}

// errSnapNotArrived 表示等了很久，来源也没有收到 ffmpeg 的请求。
var errSnapNotArrived = errors.New("来源没有收到 ffmpeg 的请求")

// snapReadLogTexts 取回 remote 目录里所有日志文件，返回「文件名 → 内容」；目录不存在时 exists 为假。
func snapReadLogTexts(t *testing.T, srv harness.Server, remote string) (texts map[string]string, exists bool, err error) {
	t.Helper()
	local := filepath.Join(t.TempDir(), "logs")
	ctx, cancel := context.WithTimeout(context.Background(), snapFileTimeout)
	defer cancel()
	if err := srv.CopyFrom(ctx, remote, local); err != nil {
		if errors.Is(err, harness.ErrRemoteNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	files, err := os.ReadDir(local)
	if err != nil {
		return nil, false, err
	}
	texts = make(map[string]string, len(files))
	for _, f := range files {
		data, err := os.ReadFile(filepath.Join(local, f.Name()))
		if err != nil {
			return nil, false, err
		}
		texts[f.Name()] = string(data)
	}
	return texts, true, nil
}

// snapReadLogs 取回日志目录里的所有 ffmpeg 日志，整理成文档列表：文件名（进程号换成占位）、整理后的日志头（按行）、
// ffmpeg 自己的输出只记「有」（版本不同输出不同）；不是 ffmpeg 输出的短文本（比如启动失败的原因）原样记录。
// 按整理后的内容排序，所以和日志文件创建的先后无关。
func snapReadLogs(t *testing.T, srv harness.Server, remote string, norm snapNormalizer) (any, error) {
	t.Helper()
	texts, exists, err := snapReadLogTexts(t, srv, remote)
	if err != nil || !exists {
		return map[string]any{"exists": false}, err
	}
	logs := make([]map[string]any, 0, len(texts))
	for name, content := range texts {
		logs = append(logs, snapLogDoc(name, content, norm))
	}
	slices.SortFunc(logs, func(a, b map[string]any) int { return strings.Compare(fmt.Sprint(a), fmt.Sprint(b)) })
	return map[string]any{"exists": true, "logs": logs}, nil
}

// snapLogDoc 整理一个日志文件：头部按回车换行拆成行（空行也保留，头部的换行数量是比对内容的一部分），头部之后的内容只在不像 ffmpeg 输出时才记原文。
func snapLogDoc(name, content string, norm snapNormalizer) map[string]any {
	head, tail, found := strings.Cut(content, snapLogEnd)
	doc := map[string]any{"name": snapLogNameRE.ReplaceAllString(name, ".<pid>")}
	if !found {
		doc["raw"] = norm.apply(snapText([]byte(content)))
		return doc
	}
	doc["header"] = strings.Split(norm.apply(head), "\r\n")
	switch {
	case tail == "":
		doc["output"] = "none"
	case strings.Contains(tail, "ffmpeg version"):
		doc["output"] = "ffmpeg"
	default:
		doc["output"] = norm.apply(snapText([]byte(tail)))
	}
	return doc
}

// snapDistinctQueries 把来源收到的查询串逐个按 URL 规则解码，排序去重后返回。
// 不同版本的 ffmpeg 对非 ASCII 字符会不会先转成 %XX 再发出去并不一样，解码之后两种写法得到同样的文字，
// 这样这一份观测只反映服务切分命令行的结果，不受 ffmpeg 版本影响。
func snapDistinctQueries(queries []string) []string {
	out := make([]string, 0, len(queries))
	for _, q := range queries {
		if decoded, err := url.QueryUnescape(q); err == nil {
			q = decoded
		}
		out = append(out, q)
	}
	slices.Sort(out)
	return slices.Compact(out)
}
