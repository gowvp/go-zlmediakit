package conformance

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/internal/mpegps"
	"github.com/gowvp/go-zlmediakit/internal/rtpserver/rtptest"
)

// hlsLiveCase 启动不带 Hook 的用例：开收流端口、推 frames 帧、等切片落盘并稳定，返回用例。
// overlays 是配置覆盖，stream 是流名（app 固定为 rtp）。
func hlsLiveCase(t *testing.T, mutates, stream string, frames int, overlays ...harness.ConfigOverlay) *harness.Case {
	t.Helper()
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: mutates, Start: harness.StartOptions{ExtraOverlays: overlays}})
	port := hlsOpen(c, stream)
	hlsPush(t, port, hlsPushOptions{ssrc: 0x2601, frames: frames})
	hlsSettle(t, c, stream, frames)
	return c
}

// hlsSettle 等推过去的帧都被服务处理完：轨道上的帧数达到 frames-2（最后两帧可能还留在拼帧缓存里），
// 这时最后一次切片边界（最多在倒数第十五帧附近）早已处理完，磁盘和内存里的索引不会再变。
func hlsSettle(t *testing.T, c *harness.Case, stream string, frames int) {
	t.Helper()
	deadline := time.Now().Add(hlsPollTimeout)
	for time.Now().Before(deadline) {
		if hlsMinTrackFrames(rtpQuery(t, c, "getMediaInfo", hlsStreamKV("rtsp", stream)...)) >= float64(frames-2) {
			return
		}
		time.Sleep(hlsPollInterval) // 轮询间隔，不是等结果：条件由帧数判断，上面有总超时
	}
	t.Fatalf("流 %s 的帧数在 %v 内没有达到 %d", stream, hlsPollTimeout, frames-2)
}

// hlsMinTrackFrames 返回 getMediaInfo 结果里各条轨道帧数的最小值；没有轨道返回 0。
func hlsMinTrackFrames(m map[string]any) float64 {
	tracks, _ := m["tracks"].([]any)
	least := -1.0
	for _, tr := range tracks {
		f, _ := tr.(map[string]any)["frames"].(float64)
		if least < 0 || f < least {
			least = f
		}
	}
	return max(least, 0)
}

// hlsObserveFiles 记录一路流磁盘上的状态：m3u8 文件内容和整个切片目录。
func hlsObserveFiles(t *testing.T, c *harness.Case, stream string) {
	t.Helper()
	hlsWaitFile(t, c.Server(), hlsIndexPath(stream), nil)
	c.File(hlsIndexPath(stream), harness.FileOptions{Content: true}, hlsIndexRules()...)
	hlsDiskDoc(t, c, "磁盘切片目录", stream)
}

// TestHLS_liveIndex 推 10 秒（150 帧、GOP 1 秒）的流：默认参数下磁盘上留下 hls.m3u8 和切片目录，
// 内存里的索引与磁盘文件一致，播放 m3u8 拿到 Cookie；getMediaInfo 里各协议的读者数、isMediaOnline、
// getMediaPlayerList 都和官方版一致。切片字节、大小、哈希逐一比对。
func TestHLS_liveIndex(t *testing.T) {
	c := hlsLiveCase(t, "开 RTP 收流端口 rtp/hlsl 并推 150 帧", "hlsl", hlsFrames)
	hlsObserveFiles(t, c, "hlsl")
	hlsGet(c, "/rtp/hlsl/hls.m3u8")
	for _, schema := range []string{"hls", "rtsp"} {
		hlsAPI(c, "getMediaInfo", hlsInfoRules(), hlsStreamKV(schema, "hlsl")...)
		hlsAPI(c, "isMediaOnline", nil, hlsStreamKV(schema, "hlsl")...)
	}
	hlsAPI(c, "getMediaPlayerList", hlsPlayerRules(), hlsStreamKV("hls", "hlsl")...)
}

// hlsSegParam 是一组切片参数覆盖。
type hlsSegParam struct {
	name     string
	overlays []harness.ConfigOverlay
}

// TestHLS_segParams 切片参数各取一个非默认值：切片时长、保留个数、全量列表（segNum=0）、延迟保留、
// 点播模式（segDur=0）、首片按 GOP 切（fastRegister）。每组记录磁盘上的索引和整个切片目录。
func TestHLS_segParams(t *testing.T) {
	params := []hlsSegParam{
		{"segDur1", []harness.ConfigOverlay{hlsOverlay("hls", "segDur", "1")}},
		{"segNum2Retain1", []harness.ConfigOverlay{hlsOverlay("hls", "segNum", "2"), hlsOverlay("hls", "segRetain", "1")}},
		{"segNum0", []harness.ConfigOverlay{hlsOverlay("hls", "segNum", "0")}},
		{"segRetain0", []harness.ConfigOverlay{hlsOverlay("hls", "segRetain", "0")}},
		{"segDur0", []harness.ConfigOverlay{hlsOverlay("hls", "segDur", "0")}},
		{"fastRegister", []harness.ConfigOverlay{hlsOverlay("hls", "fastRegister", "1")}},
		{"segDur3", []harness.ConfigOverlay{hlsOverlay("hls", "segDur", "3")}},
	}
	for _, p := range params {
		t.Run(p.name, func(t *testing.T) {
			c := hlsLiveCase(t, "开 RTP 收流端口 rtp/hlsp 并推 150 帧", "hlsp", hlsFrames, p.overlays...)
			hlsObserveFiles(t, c, "hlsp")
			hlsGet(c, "/rtp/hlsp/hls.m3u8")
		})
	}
}

// TestHLS_segDelay hls.segDelay 大于 0 时，除了 hls.m3u8 还生成延迟若干个切片的 hls_delay.m3u8。
func TestHLS_segDelay(t *testing.T) {
	c := hlsLiveCase(t, "开 RTP 收流端口 rtp/hlsd 并推 150 帧", "hlsd", hlsFrames, hlsOverlay("hls", "segDelay", "2"))
	hlsObserveFiles(t, c, "hlsd")
	c.File(hlsRootDir+"/rtp/hlsd/hls_delay.m3u8", harness.FileOptions{Content: true}, hlsIndexRules()...)
	hlsGet(c, "/rtp/hlsd/hls.m3u8")
	hlsGet(c, "/rtp/hlsd/hls_delay.m3u8")
}

// TestHLS_programDateTime hls.programDateTime=1 时每个切片前写一行 EXT-X-PROGRAM-DATE-TIME（UTC，毫秒，尾缀 Z）。
func TestHLS_programDateTime(t *testing.T) {
	c := hlsLiveCase(t, "开 RTP 收流端口 rtp/hlst 并推 150 帧", "hlst", hlsFrames, hlsOverlay("hls", "programDateTime", "1"))
	hlsObserveFiles(t, c, "hlst")
	hlsGet(c, "/rtp/hlst/hls.m3u8")
}

// TestHLS_audioVideo 视频加 G.711A 音频：两条轨道都进切片，索引、切片字节和轨道信息与官方版一致。
func TestHLS_audioVideo(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "开 RTP 收流端口 rtp/hlsav 并推音视频"})
	port := rtpOpen(c, "port", "0", "stream_id", "hlsav")
	hlsPush(t, port, hlsPushOptions{ssrc: 0x2602, frames: hlsFrames, audio: hlsG711()})
	hlsSettle(t, c, "hlsav", hlsFrames)
	hlsObserveFiles(t, c, "hlsav")
	hlsAPI(c, "getMediaInfo", hlsInfoRules(), hlsStreamKV("hls", "hlsav")...)
	hlsGet(c, "/rtp/hlsav/hls.m3u8")
}

// hlsG711 返回测试用的 G.711A 音频参数：20 毫秒一帧、每帧 160 字节静音样本。
func hlsG711() *rtptest.Audio {
	return &rtptest.Audio{Stream: mpegps.StreamG711A, FrameBytes: 160, IntervalMs: 20, Fill: 0xD5}
}

// TestHLS_audioOnly 只有音频：没有关键帧，按切片时长直接切，轨道只有一条音频。
func TestHLS_audioOnly(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "开 RTP 收流端口 rtp/hlsau 并推纯音频"})
	port := rtpOpen(c, "port", "0", "stream_id", "hlsau", "only_track", "1")
	a := hlsG711()
	a.Count = 500
	pkts, err := rtptest.PSRTP(nil, rtptest.Options{SSRC: 0x2603, FPS: hlsFPS, Audio: a})
	if err != nil {
		t.Fatal(err)
	}
	conn := rtpUDPConn(t, port)
	for _, p := range pkts {
		if _, err := conn.Write(p); err != nil {
			t.Fatal(err)
		}
		if p[1]&0x80 != 0 {
			time.Sleep(hlsPace / 4) // 推流节奏：每个音频帧一个短间隔，不是等结果
		}
	}
	hlsWaitFile(t, c.Server(), hlsIndexPath("hlsau"), func(s string) bool { return strings.Count(s, "#EXTINF:") == 3 })
	hlsObserveFiles(t, c, "hlsau")
	hlsGet(c, "/rtp/hlsau/hls.m3u8")
}

// TestHLS_cookie Cookie 会话：首次请求 m3u8 回调 on_play 并下发 Cookie；带 Cookie 重复请求不再回调且刷新 Cookie；
// 同一个查询串（uid）不带 Cookie 也复用会话；不同查询串重新回调。切片请求要带 Cookie，支持 Range，
// 路径不存在返回 404；播放器列表和读者数反映两个会话。
func TestHLS_cookie(t *testing.T) {
	c, hs := hlsPlayHookCase(t, "推流 rtp/hlsk 并用 Cookie 播放", `{"code":0,"msg":"success"}`)
	port := hlsOpen(c, "hlsk")
	hlsPush(t, port, hlsPushOptions{ssrc: 0x2604, frames: hlsFrames})
	hlsSettle(t, c, "hlsk", hlsFrames)
	const idx = "/rtp/hlsk/hls.m3u8"
	first := hlsGet(c, idx+"?token=abc")
	c1 := hlsSetCookie(t, c, first, "cookie")
	c.HookWait(hlsPlayHook, 1, hlsHookWait, hlsHookRules()...)
	hlsSameCookie(t, c1, hlsGet(c, idx+"?token=abc", hdr("Cookie", "{{cookie}}")))
	hlsSameCookie(t, c1, hlsGet(c, idx, hdr("Cookie", "{{cookie}}")))
	hlsSameCookie(t, c1, hlsGet(c, idx+"?token=abc"))
	second := hlsGet(c, idx+"?token=xyz")
	if c2 := hlsSetCookie(t, c, second, "cookie2"); c2 == c1 {
		t.Fatalf("不同查询串应当是新会话，Cookie 却相同: %s", c2)
	}
	c.HookWait(hlsPlayHook, 2, hlsHookWait, hlsHookRules()...)
	hlsMustRecords(t, hs, hlsPlayHook, 2)
	hlsObserveSegments(t, c, "hlsk", first.Body, c1)
	hlsAPI(c, "getMediaPlayerList", hlsPlayerRules(), hlsStreamKV("hls", "hlsk")...)
	hlsAPI(c, "getMediaInfo", hlsInfoRules(), hlsStreamKV("rtsp", "hlsk")...)
}

// hlsSetCookie 取响应里的 Cookie（name=value），记成用例变量 name，并返回它。
func hlsSetCookie(t *testing.T, c *harness.Case, resp harness.Response, name string) string {
	t.Helper()
	pair := hlsCookiePair(t, resp)
	c.SetVar(name, pair)
	return pair
}

// hlsSameCookie 断言响应重新下发的 Cookie 和之前的相同：会话被复用，只是刷新了有效期。
func hlsSameCookie(t *testing.T, want string, resp harness.Response) {
	t.Helper()
	if got := hlsCookiePair(t, resp); got != want {
		t.Fatalf("Cookie 应当复用 %s，实际 %s", want, got)
	}
}

// hlsSegRE 匹配 m3u8 里的第一行切片名。
var hlsSegRE = regexp.MustCompile(`\S+\.ts`)

// hlsObserveSegments 用 index 里的第一个切片检查切片请求：带 Cookie 整段下载、带 Range、不带 Cookie、不存在的切片。
// 切片名带服务器时间，请求目标不进金样，所以用 doc 观测记录状态、响应头、大小和哈希。
func hlsObserveSegments(t *testing.T, c *harness.Case, stream string, index []byte, cookie string) {
	t.Helper()
	name := hlsSegRE.FindString(string(index))
	if name == "" {
		t.Fatalf("索引里没有切片: %s", index)
	}
	base := "/rtp/" + stream + "/"
	withCookie := []harness.Header{{Name: "Cookie", Value: cookie}}
	hlsFetchObserve(c, "切片带 Cookie 整段下载", base+name, withCookie...)
	hlsFetchObserve(c, "切片带 Cookie 和 Range", base+name, append(withCookie, harness.Header{Name: "Range", Value: "bytes=0-99"})...)
	hlsFetchObserve(c, "切片带 Cookie 和开放区间 Range", base+name, append(withCookie, harness.Header{Name: "Range", Value: "bytes=1000-"})...)
	hlsFetchObserve(c, "切片不带 Cookie", base+name)
	hlsFetchObserve(c, "不存在的切片带 Cookie", base+"nothing.ts", withCookie...)
}

// hlsPlayCase 是 on_play 应答的一组取值。
type hlsPlayCase struct {
	name  string
	body  string
	delay time.Duration
}

// TestHLS_playHook on_play 的各种应答对 HLS 播放的影响：放行之外，code 非 0 拒绝、应答不是合法 JSON、
// Hook 超时都是 401；被拒绝的会话带 Cookie 再来不重复回调，换查询串才重新回调；被拒绝时 Cookie 仍然下发。
func TestHLS_playHook(t *testing.T) {
	harness.ParallelGo(t)
	cases := []hlsPlayCase{
		{"deny", `{"code":-1,"msg":"forbidden"}`, 0},
		{"denyNoMsg", `{"code":1}`, 0},
		{"illegal", `not json`, 0},
		{"timeout", `{"code":0,"msg":"success"}`, 3 * time.Second},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { hlsPlayHookCaseRun(t, tc) })
	}
}

// hlsPlayHookCaseRun 跑一个 on_play 应答取值：推流后请求三次 m3u8，再取切片和播放器列表。
func hlsPlayHookCaseRun(t *testing.T, tc hlsPlayCase) {
	t.Helper()
	hs := harness.StartHookServer(t)
	hs.SetHandler(hlsPlayHook, harness.HookHandler{
		Headers: []harness.Header{{Name: "Content-Type", Value: "application/json"}},
		Body:    []byte(tc.body), Delay: tc.delay,
	})
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "推流 rtp/hlsh 并请求被 Hook 处理的 m3u8", Start: harness.StartOptions{
		Hook: hs, HookNames: []string{"on_play"}, ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("hook", "timeoutSec", "1")},
	}})
	port := hlsOpen(c, "hlsh")
	hlsPush(t, port, hlsPushOptions{ssrc: 0x2605, frames: hlsFrames})
	hlsSettle(t, c, "hlsh", hlsFrames)
	const idx = "/rtp/hlsh/hls.m3u8"
	first := hlsGet(c, idx+"?token=a")
	cookie := hlsSetCookie(t, c, first, "cookie")
	c.HookWait(hlsPlayHook, 1, hlsHookWait, hlsHookRules()...)
	hlsGet(c, idx+"?token=a", hdr("Cookie", "{{cookie}}"))
	hlsGet(c, idx+"?token=b")
	c.HookWait(hlsPlayHook, 2, hlsHookWait, hlsHookRules()...)
	hlsFetchObserve(c, "被拒绝的会话取切片", "/rtp/hlsh/nothing.ts", harness.Header{Name: "Cookie", Value: cookie})
	hlsAPI(c, "getMediaPlayerList", hlsPlayerRules(), hlsStreamKV("hls", "hlsh")...)
}

// TestHLS_noStream 流不存在：m3u8 请求先回调 on_play，再等 general.maxStreamWaitMS 找流，找不到回调 on_stream_not_found 后返回 404；
// 切片请求不等待，直接 404；播放器列表接口报找不到流。
func TestHLS_noStream(t *testing.T) {
	hs := harness.StartHookServer(t)
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "请求不存在的流 rtp/hlsn", Start: harness.StartOptions{
		Hook: hs, HookNames: []string{"on_play", "on_stream_not_found"},
		ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("general", "maxStreamWaitMS", "1500")},
	}})
	hlsGet(c, "/rtp/hlsn/hls.m3u8?token=n")
	c.HookWait(hlsPlayHook, 1, hlsHookWait, hlsHookRules()...)
	c.HookWait(hlsNotFoundHook, 1, hlsHookWait, hlsHookRules()...)
	hlsGet(c, "/rtp/hlsn/2026-01-01/00/00-00_0.ts")
	c.HTTP(harness.API("getMediaPlayerList", hlsStreamKV("hls", "hlsn")...)) // 出错的响应没有 Set-Cookie，不加通用规则
	hlsAPI(c, "isMediaOnline", nil, hlsStreamKV("hls", "hlsn")...)
}

// TestHLS_disabled protocol.enable_hls=0：不生成切片、不注册 hls 源，磁盘上没有目录；
// 播放 m3u8 等不到流返回 404，isMediaOnline 说 hls 不在线，rtsp 仍在线。
func TestHLS_disabled(t *testing.T) {
	c := hlsLiveCase(t, "开 RTP 收流端口 rtp/hlsx 并推 150 帧", "hlsx", hlsFrames,
		hlsOverlay("protocol", "enable_hls", "0"), hlsOverlay("general", "maxStreamWaitMS", "1500"))
	hlsDiskDoc(t, c, "磁盘切片目录", "hlsx")
	hlsGet(c, "/rtp/hlsx/hls.m3u8")
	for _, schema := range []string{"hls", "rtsp"} {
		hlsAPI(c, "isMediaOnline", nil, hlsStreamKV(schema, "hlsx")...)
	}
}

// TestHLS_streamClose 流被关闭：最后一个切片收尾，索引写上 EXT-X-ENDLIST，hls 源下线；
// 切片和索引在 hls.deleteDelaySec 之后才从磁盘删除，清理完成后整个流目录都应当消失。
func TestHLS_streamClose(t *testing.T) {
	c := hlsLiveCase(t, "开 RTP 收流端口 rtp/hlsc 推流后关闭", "hlsc", hlsFrames,
		hlsOverlay("hls", "deleteDelaySec", "5"), hlsOverlay("general", "maxStreamWaitMS", "1500"))
	rtpHTTP(c, harness.API("closeRtpServer", "stream_id", "hlsc"))
	hlsWaitFile(t, c.Server(), hlsIndexPath("hlsc"), func(s string) bool { return strings.Contains(s, "#EXT-X-ENDLIST") })
	hlsObserveFiles(t, c, "hlsc")
	hlsWaitOnline(t, c, "hls", "hlsc", false)
	hlsAPI(c, "isMediaOnline", nil, hlsStreamKV("hls", "hlsc")...)
	if err := hlsWaitGone(t, c.Server(), hlsIndexPath("hlsc")); err != nil {
		t.Fatal(err)
	}
	hlsDiskDoc(t, c, "删除之后的磁盘切片目录", "hlsc")
	hlsGet(c, "/rtp/hlsc/hls.m3u8")
}

// TestHLS_segKeep hls.segKeep=1：索引仍然只列最近几段，但切片全部保留，每个小时目录里生成 vod.m3u8；
// 关闭流之后不删除任何文件。
func TestHLS_segKeep(t *testing.T) {
	c := hlsLiveCase(t, "开 RTP 收流端口 rtp/hlsv 推流后关闭", "hlsv", hlsFrames,
		hlsOverlay("hls", "segKeep", "1"), hlsOverlay("hls", "deleteDelaySec", "1"))
	rtpHTTP(c, harness.API("closeRtpServer", "stream_id", "hlsv"))
	hlsWaitFile(t, c.Server(), hlsIndexPath("hlsv"), func(s string) bool { return strings.Contains(s, "#EXT-X-ENDLIST") })
	hlsObserveFiles(t, c, "hlsv")
}

// TestHLS_repush 同名流关闭后马上重推：旧流的切片按 hls.deleteDelaySec 延迟删除，重推后旧切片和新切片同时留在磁盘上（序号会重复出现）；
// 索引重新生成，序号从 0 重新开始。
func TestHLS_repush(t *testing.T) {
	c := hlsLiveCase(t, "开 RTP 收流端口 rtp/hlsr 推流关闭再重推", "hlsr", 60, hlsOverlay("hls", "deleteDelaySec", "60"))
	rtpHTTP(c, harness.API("closeRtpServer", "stream_id", "hlsr"))
	hlsWaitFile(t, c.Server(), hlsIndexPath("hlsr"), func(s string) bool { return strings.Contains(s, "#EXT-X-ENDLIST") })
	port := hlsOpen(c, "hlsr")
	hlsPush(t, port, hlsPushOptions{ssrc: 0x2607, frames: 60})
	hlsSettle(t, c, "hlsr", 60)
	hlsObserveFiles(t, c, "hlsr")
}

// hlsRecordTsRules 是 on_record_ts 请求里随环境变化的字段：开始时间取自系统时钟，文件路径和 URL 里有服务器时间和安装目录；
// 切片大小、时长是码流决定的，逐字比对。
func hlsRecordTsRules() []harness.Rule {
	return append(hlsHookRules(),
		harness.Rule{In: harness.InBody, Path: "start_time", Shape: `[0-9]+`, Tag: "start_time", Reason: "切片开始时间取自服务器系统时钟"},
		harness.Rule{
			In: harness.InBody, Regex: `"(?:file_path|folder)" : "([^"]*)/hls_root/`, Shape: `/.+`, Tag: "bin_dir",
			Reason: "官方版在容器里的 /opt/media/bin，Go 版在临时运行目录",
		},
		harness.Rule{
			In: harness.InBody, Regex: `(\d{4}-\d{2}-\d{2}/\d{2}/\d{2}-\d{2})_\d+\.ts`, Shape: `\d{4}-\d{2}-\d{2}/\d{2}/\d{2}-\d{2}`, Tag: "seg_time",
			Reason: "文件名、路径、URL 里的日期、小时、分秒取自服务器当前的本地时间",
		},
	)
}

// TestHLS_recordTs hls.broadcastRecordTs=1：每个切片收尾时回调 on_record_ts，带切片文件名、路径、大小、时长和 URL；
// 关闭流时最后一个切片也要通知。
func TestHLS_recordTs(t *testing.T) {
	hs := harness.StartHookServer(t)
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "推流 rtp/hlsrt 并收 on_record_ts", Start: harness.StartOptions{
		Hook: hs, HookNames: []string{"on_record_ts"},
		ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("hls", "broadcastRecordTs", "1")},
	}})
	port := hlsOpen(c, "hlsrt")
	hlsPush(t, port, hlsPushOptions{ssrc: 0x2608, frames: hlsFrames})
	hlsSettle(t, c, "hlsrt", hlsFrames)
	for i := 1; i <= 4; i++ {
		c.HookWait("/index/hook/on_record_ts", i, hlsHookWait, hlsRecordTsRules()...)
	}
	hlsMustRecords(t, hs, "/index/hook/on_record_ts", 4)
	rtpHTTP(c, harness.API("closeRtpServer", "stream_id", "hlsrt"))
	c.HookWait("/index/hook/on_record_ts", 5, hlsHookWait, hlsRecordTsRules()...)
}

// TestHLS_recordTsHookFail on_record_ts 的接收端报错（500、乱码）：只影响通知本身，切片照常生成。
func TestHLS_recordTsHookFail(t *testing.T) {
	hs := harness.StartHookServer(t)
	hs.SetHandler("/index/hook/on_record_ts", harness.HookHandler{StatusCode: http.StatusInternalServerError, Body: []byte("oops")})
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "推流 rtp/hlsrf，接收端报错", Start: harness.StartOptions{
		Hook: hs, HookNames: []string{"on_record_ts"},
		ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("hls", "broadcastRecordTs", "1")},
	}})
	port := hlsOpen(c, "hlsrf")
	hlsPush(t, port, hlsPushOptions{ssrc: 0x2609, frames: hlsFrames})
	hlsSettle(t, c, "hlsrf", hlsFrames)
	c.HookWait("/index/hook/on_record_ts", 1, hlsHookWait, hlsRecordTsRules()...)
	hlsObserveFiles(t, c, "hlsrf")
}

// hlsRaceClients 是并发用例里同时播放的客户端个数。
const hlsRaceClients = 20

// TestHLS_cookieRace 20 个播放端同时请求同一路流的 m3u8（各带不同的查询串）：每个都拿到 200 和自己的 Cookie，
// on_play 回调恰好 20 次，播放器列表里有 20 个，读者数是 20。用 -race 跑时还能发现会话表、读者计数上的数据竞争。
func TestHLS_cookieRace(t *testing.T) {
	c, hs := hlsPlayHookCase(t, "推流 rtp/hlsq 并发播放", `{"code":0,"msg":"success"}`)
	port := hlsOpen(c, "hlsq")
	hlsPush(t, port, hlsPushOptions{ssrc: 0x260A, frames: hlsFrames})
	hlsSettle(t, c, "hlsq", hlsFrames)
	srv := c.Server()
	errs := make(chan error, hlsRaceClients)
	var wg sync.WaitGroup
	for i := range hlsRaceClients {
		wg.Go(func() { errs <- hlsPlayOnce(srv, fmt.Sprintf("/rtp/hlsq/hls.m3u8?id=%d", i)) })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	hlsMustRecords(t, hs, hlsPlayHook, hlsRaceClients)
	hlsAPI(c, "getMediaPlayerList", hlsPlayerRules(), hlsStreamKV("hls", "hlsq")...)
	hlsAPI(c, "getMediaInfo", hlsInfoRules(), hlsStreamKV("hls", "hlsq")...)
}

// hlsPlayOnce 请求一次 m3u8，要求 200 并且下发了 Cookie。
func hlsPlayOnce(srv harness.Server, target string) error {
	f, err := hlsFetch(srv, target, nil)
	if err != nil {
		return err
	}
	if f.status != http.StatusOK {
		return fmt.Errorf("%s: 状态码 %d", target, f.status)
	}
	if !strings.Contains(strings.Join(f.header.Values("Set-Cookie"), ";"), "ZLM_HTTP_COOKIE=") {
		return fmt.Errorf("%s: 没有下发 Cookie", target)
	}
	return nil
}

// hlsFlowIdle 是流量统计用例里 RTP 收流的空闲超时：要比 Cookie 过期加清理周期（约 70 秒）长得多，
// 否则流先超时消失，播放会话就不再上报流量。
const hlsFlowIdle = "300"

// TestHLS_flowReport 播放会话的流量统计：会话上传了 m3u8、整段切片、Range 切片和 404 之后不再访问，
// Cookie 过期（60 秒无访问，每 10 秒清理一次）时回调 on_flow_report，totalBytes 是这几次响应体的字节数之和，
// protocol、schema 是 hls，player 为真；之后播放器列表为空。这个用例要等一分多钟，-short 时跳过。
func TestHLS_flowReport(t *testing.T) {
	if testing.Short() {
		t.Skip("要等 Cookie 过期，一分多钟")
	}
	harness.ParallelGo(t)
	hs := harness.StartHookServer(t)
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "推流 rtp/hlsf 并播放后等 Cookie 过期", Start: harness.StartOptions{
		Hook: hs, HookNames: []string{"on_flow_report"},
		ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("general", "flowThreshold", "0"), hlsOverlay("rtp_proxy", "timeoutSec", hlsFlowIdle)},
	}})
	port := hlsOpen(c, "hlsf")
	hlsPush(t, port, hlsPushOptions{ssrc: 0x260B, frames: hlsFrames})
	hlsSettle(t, c, "hlsf", hlsFrames)
	first := hlsGet(c, "/rtp/hlsf/hls.m3u8?token=f")
	cookie := hlsSetCookie(t, c, first, "cookie")
	hlsObserveSegments(t, c, "hlsf", first.Body, cookie)
	hlsAPI(c, "getMediaPlayerList", hlsPlayerRules(), hlsStreamKV("hls", "hlsf")...)
	c.HookWait("/index/hook/on_flow_report", 1, 3*hlsPollTimeout, hlsFlowRules()...)
	hlsAPI(c, "getMediaPlayerList", hlsPlayerRules(), hlsStreamKV("hls", "hlsf")...)
	hlsAPI(c, "getMediaInfo", hlsInfoRules(), hlsStreamKV("hls", "hlsf")...)
}

// hlsFlowRules 是 on_flow_report 请求里随环境变化的字段：时长取决于请求耗时，其余（包括 totalBytes）逐字比对。
func hlsFlowRules() []harness.Rule {
	return append(hlsHookRules(),
		harness.Rule{In: harness.InBody, Path: "duration", Shape: `[0-9]+`, Tag: "duration", Reason: "会话从创建到最后一次访问的秒数，取决于请求耗时"},
	)
}

// TestHLS_enableVhost general.enableVhost=1：切片目录多一层虚拟主机目录，索引里的切片名带 ?vhost= 查询串；
// 播放地址不变，仍然是 /app/stream/hls.m3u8。
func TestHLS_enableVhost(t *testing.T) {
	c := hlsLiveCase(t, "开 RTP 收流端口 rtp/hlsvh 并推 150 帧", "hlsvh", hlsFrames, hlsOverlay("general", "enableVhost", "1"))
	const dir = hlsRootDir + "/__defaultVhost__/rtp/hlsvh"
	hlsWaitFile(t, c.Server(), dir+"/hls.m3u8", nil)
	c.File(dir+"/hls.m3u8", harness.FileOptions{Content: true}, hlsIndexRules()...)
	hlsDiskDocAt(t, c, "磁盘切片目录", dir)
	hlsGet(c, "/rtp/hlsvh/hls.m3u8")
	hlsAPI(c, "isMediaOnline", nil, hlsStreamKV("hls", "hlsvh")...)
}

// hlsPublishCase 是 on_publish 应答里的协议选项取值。
type hlsPublishCase struct {
	name string
	body string
}

// TestHLS_publishOption on_publish 的应答可以按流覆盖 HLS 选项：hls_save_path 改保存目录（相对路径相对可执行文件目录），
// 播放请求也要从这个目录取切片；enable_hls=0 对这一路流关闭 HLS。
func TestHLS_publishOption(t *testing.T) {
	cases := []hlsPublishCase{
		{"customPath", `{"code":0,"msg":"success","hls_save_path":"./custom_hls"}`},
		{"disable", `{"code":0,"msg":"success","enable_hls":false}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { hlsPublishCaseRun(t, tc) })
	}
}

// hlsPublishCaseRun 跑一种 on_publish 应答：推流，观察两个目录下的文件、m3u8 播放和切片下载。
func hlsPublishCaseRun(t *testing.T, tc hlsPublishCase) {
	t.Helper()
	hs := harness.StartHookServer(t)
	hs.SetHandler("/index/hook/on_publish", harness.HookHandler{
		Headers: []harness.Header{{Name: "Content-Type", Value: "application/json"}},
		Body:    []byte(tc.body),
	})
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "推流 rtp/hlsy，on_publish 覆盖 HLS 选项", Start: harness.StartOptions{
		Hook: hs, HookNames: []string{"on_publish"}, ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("general", "maxStreamWaitMS", "1500")},
	}})
	port := hlsOpen(c, "hlsy")
	hlsPush(t, port, hlsPushOptions{ssrc: 0x260C, frames: hlsFrames})
	hlsSettle(t, c, "hlsy", hlsFrames)
	c.HookWait("/index/hook/on_publish", 1, hlsHookWait, hlsPublishHookRules("hlsy")...)
	hlsDiskDoc(t, c, "默认目录", "hlsy")
	hlsDiskDocAt(t, c, "自定义目录", "/opt/media/bin/custom_hls/rtp/hlsy")
	first := hlsGet(c, "/rtp/hlsy/hls.m3u8")
	if first.Status == http.StatusOK {
		hlsObserveSegments(t, c, "hlsy", first.Body, hlsCookiePair(t, first))
	}
	hlsAPI(c, "isMediaOnline", nil, hlsStreamKV("hls", "hlsy")...)
}
