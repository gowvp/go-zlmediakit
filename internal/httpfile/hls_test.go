package httpfile

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/hls"
	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/httpcookie"
	"github.com/gowvp/go-zlmediakit/internal/media"
)

const (
	// hlsBaseINI 是 HLS 测试的基础配置：流不存在时只等 50 毫秒，不用等官方默认的 15 秒。
	hlsBaseINI = "[http]\nrootPath=./www\n[general]\nmaxStreamWaitMS=50\n"
	// hlsTestFrames 是每路测试流喂的访问单元个数：40 毫秒一个、1 秒一个关键帧，约 6 秒，会切出好几个切片。
	hlsTestFrames = 150
	// hlsFrameStep 是相邻访问单元的时间间隔（毫秒）。
	hlsFrameStep = 40
	// hlsGOP 是每个关键帧之间的访问单元个数。
	hlsGOP = 25
	// hlsCookieExpire 比 HLS 播放 Cookie 的有效期（60 秒）长，用来让 Cookie 过期。
	hlsCookieExpire = 61 * time.Second
	// tsPacketSize 是 TS 包的固定长度。
	tsPacketSize = 188
	// hlsWaitLimit 是等异步结果的上限：结果到了立刻返回，只有失败时才会等满。
	hlsWaitLimit = 10 * time.Second
)

// 一个 H.264 访问单元里的各个 NAL（带 4 字节起始码）：关键帧由 SPS、PPS、IDR 组成，其余是 P 帧。
var (
	nalSPS = []byte{0, 0, 0, 1, 0x67, 0x42, 0x00, 0x1f, 0xe9}
	nalPPS = []byte{0, 0, 0, 1, 0x68, 0xce, 0x3c, 0x80}
	nalIDR = []byte{0, 0, 0, 1, 0x65, 0x88, 0x84, 0x00, 0x33}
	nalP   = []byte{0, 0, 0, 1, 0x41, 0x9a, 0x24, 0x6c}
)

// stepClock 是可以手动拨动的假时钟，并发安全。
type stepClock struct {
	mu sync.Mutex
	t  time.Time
}

// now 返回当前假时间。
func (c *stepClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

// advance 把假时间往后拨 d。
func (c *stepClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// flowCall 是记录下来的一次 on_flow_report。
type flowCall struct {
	info     media.MediaInfo
	session  hook.Session
	total    uint64
	duration uint64
	isPlayer bool
}

// flowHooks 是假的 hls.Hooks：只记录流量上报，并且认为任何流量都达到了上报阈值。
type flowHooks struct {
	mu    sync.Mutex
	calls []flowCall
}

// RecordTs 不关心切片完成通知。
func (f *flowHooks) RecordTs(context.Context, hook.RecordInfo) {}

// FlowThresholdReached 总是认为达到了阈值。
func (f *flowHooks) FlowThresholdReached(uint64) bool { return true }

// FlowReport 记录一次流量上报。
func (f *flowHooks) FlowReport(_ context.Context, info media.MediaInfo, s hook.Session, total, duration uint64, isPlayer bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, flowCall{info: info, session: s, total: total, duration: duration, isPlayer: isPlayer})
}

// snapshot 返回目前收到的全部流量上报。
func (f *flowHooks) snapshot() []flowCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]flowCall(nil), f.calls...)
}

// h264Track 是只有编码类型的假轨道：HLS 输出只看 Codec。
type h264Track struct{}

// Codec 返回编码类型。
func (h264Track) Codec() media.CodecID { return media.CodecH264 }

// Ready 总是就绪。
func (h264Track) Ready() bool { return true }

// Input 原样转发。
func (h264Track) Input(f media.Frame) ([]media.Frame, error) { return []media.Frame{f}, nil }

// Info 返回最简单的轨道信息。
func (h264Track) Info() media.TrackInfo {
	return media.TrackInfo{CodecID: media.CodecH264, Ready: true}
}

// hlsTestEnv 是带 HLS 播放的测试环境：真实的流注册表和 HLS 输出，假时钟和假的流量回调。
type hlsTestEnv struct {
	*testEnv
	reg     *media.Registry
	hls     *hls.Env
	flow    *flowHooks
	clock   *stepClock
	cookies *httpcookie.Manager
}

// startHLS 启动带 HLS 的服务：配置文字 ini 要包含 hlsBaseINI；hooks 为真时创建 Hook 客户端（on_play 等在 ini 里配）。
// 假时钟同时给 Cookie 管理器和 HLS 用，流结束后不真的删文件（测试结束时临时目录会清掉）。
func startHLS(t *testing.T, ini string, hooks bool) *hlsTestEnv {
	t.Helper()
	he := &hlsTestEnv{flow: &flowHooks{}, clock: &stepClock{t: time.Date(2026, 12, 18, 23, 28, 6, 0, time.Local)}}
	he.cookies = httpcookie.New(he.clock.now)
	he.testEnv = startEnvWith(t, ini, hooks, he.cookies, func(e *testEnv, h *Handler, _ *hook.Client) {
		he.reg = media.NewRegistry(func() media.RegistryConfig { return media.RegistryConfigFrom(e.cfg.Snapshot()) })
		he.reg.Traffic.Enable()
		he.hls = &hls.Env{
			Config: e.cfg, Registry: he.reg, Hooks: he.flow, Clock: he.clock.now,
			AbsolutePath: func(rel, root string) string { return AbsolutePath(rel, root, filepath.ToSlash(e.dir)) },
			AfterFunc:    func(time.Duration, func()) {},
		}
		h.SetHLS(hls.NewService(he.hls))
	})
	return he
}

// publish 在默认虚拟主机下登记一路 H.264 的 HLS 输出并喂满测试帧，返回输出（Close 会让流下线）。
func (he *hlsTestEnv) publish(t *testing.T, app, stream string) media.Output {
	t.Helper()
	return he.publishTuple(t, media.MediaTuple{Vhost: media.DefaultVhost, App: app, Stream: stream})
}

// publishTuple 同 publish，但流标识由调用方指定。第一个切片收尾、m3u8 写出后，hls 流才登记到注册表，登记不上说明测试写错了。
func (he *hlsTestEnv) publishTuple(t *testing.T, tuple media.MediaTuple) media.Output {
	t.Helper()
	out := he.hls.Factory()(tuple, media.NewProtocolOption(he.cfg.Snapshot()))
	t.Cleanup(out.Close)
	if !out.AddTrack(h264Track{}) {
		t.Fatal("H.264 轨道应当被接受")
	}
	for i := range hlsTestFrames {
		dts := uint64(i * hlsFrameStep)
		if i%hlsGOP != 0 {
			out.InputFrame(h264Frame(nalP, dts))
			continue
		}
		for _, nal := range [][]byte{nalSPS, nalPPS, nalIDR} {
			out.InputFrame(h264Frame(nal, dts))
		}
	}
	if he.reg.Find("hls", tuple.Vhost, tuple.App, tuple.Stream) == nil {
		t.Fatal("切片收尾后 hls 流应当已登记")
	}
	return out
}

// h264Frame 把一个 NAL 包成时间戳为 dts（毫秒）的视频帧。
func h264Frame(nal []byte, dts uint64) media.Frame {
	return media.Frame{Codec: media.CodecH264, DTS: dts, PTS: dts, Data: nal, Prefix: 4}
}

// diskFile 读出 HLS 保存目录下的文件；rel 是相对 hls_root 的路径。
func (he *hlsTestEnv) diskFile(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(he.dir, "hls_root", filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// firstSegment 返回 m3u8 里第一个切片的地址；没有切片说明测试写错了。
func firstSegment(t *testing.T, index string) string {
	t.Helper()
	seg := firstLine(index)
	if seg == "" {
		t.Fatalf("m3u8 里没有切片：%q", index)
	}
	return seg
}

// waitFor 轮询条件直到成立或超时。
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(hlsWaitLimit)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("等待超时：%s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// lastBody 返回鉴权服务最近一次收到的请求体（加锁读，避免和处理请求的 goroutine 竞争）。
func (a *accessHook) lastBody() map[string]any {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.last
}

// startPlayHook 启动带 on_play 鉴权的 HLS 服务；鉴权服务的回复内容由 reply 指定。
func startPlayHook(t *testing.T, reply string) (*hlsTestEnv, *accessHook) {
	t.Helper()
	ah := &accessHook{reply: reply}
	srv := httptest.NewServer(ah)
	t.Cleanup(srv.Close)
	ini := hlsBaseINI + fmt.Sprintf("[hook]\nenable=1\non_play=%s/hook\nretry=0\ntimeoutSec=5\n", srv.URL)
	return startHLS(t, ini, true), ah
}

// TestHLSPlayIndexAndSegment 播放 HLS：第一次取 m3u8 做鉴权并下发 Cookie（作用目录是这路流的目录），回复的是索引文本；
// 带 Cookie 取切片，文件从 HLS 保存目录取，每次响应都重新下发 Cookie；切片支持 Range。
func TestHLSPlayIndexAndSegment(t *testing.T) {
	he := startHLS(t, hlsBaseINI, false)
	he.publish(t, "live", "s")
	resp, index := he.get(t, "/live/s/hls.m3u8?token=1")
	cookie := cookieFrom(resp)
	if resp.StatusCode != 200 || cookie == "" || !strings.HasSuffix(resp.Header.Get("Set-Cookie"), ";path=/live/s/") ||
		resp.Header.Get("Content-Type") != "application/vnd.apple.mpegurl; charset=utf-8" || index != he.diskFile(t, "live/s/hls.m3u8") {
		t.Fatalf("索引: %d %v %q", resp.StatusCode, resp.Header, index)
	}
	seg := "/live/s/" + firstSegment(t, index)
	resp, ts := he.get(t, seg, "Cookie", cookie)
	if resp.StatusCode != 200 || cookieFrom(resp) != cookie || resp.Header.Get("Content-Type") != "video/mp2t; charset=utf-8" ||
		ts != he.diskFile(t, strings.TrimPrefix(seg, "/")) || len(ts) == 0 || len(ts)%tsPacketSize != 0 || ts[0] != 0x47 {
		t.Fatalf("切片: %d %v len=%d", resp.StatusCode, resp.Header, len(ts))
	}
	resp, part := he.get(t, seg, "Cookie", cookie, "Range", "bytes=0-187")
	if resp.StatusCode != 206 || len(part) != tsPacketSize || part != ts[:tsPacketSize] ||
		resp.Header.Get("Content-Range") != fmt.Sprintf("bytes 0-187/%d", len(ts)) {
		t.Fatalf("切片 Range: %d %v len=%d", resp.StatusCode, resp.Header, len(part))
	}
	wantBytes := uint64(len(index) + len(ts) + len(part))
	waitFor(t, "真实 HLS 响应累计字节", func() bool {
		measured := he.reg.Traffic.Snapshot().Data
		return len(measured) == 1 && measured[0].InboundBytes == 0 && measured[0].OutboundBytes == wantBytes && measured[0].ActiveSessions == 0
	})
}

// TestHLSSegmentNeedsCookie 切片请求没带 HLS 播放 Cookie 时按普通文件处理：到网站根目录里找，找不到就是 404。
func TestHLSSegmentNeedsCookie(t *testing.T) {
	he := startHLS(t, hlsBaseINI, false)
	he.publish(t, "live", "s")
	_, index := he.get(t, "/live/s/hls.m3u8")
	resp, body := he.get(t, "/live/s/"+firstSegment(t, index))
	if resp.StatusCode != 404 || !strings.Contains(body, "404 Not Found") || resp.Header.Get("Set-Cookie") != "" {
		t.Fatalf("没带 Cookie 的切片: %d %v %q", resp.StatusCode, resp.Header, body)
	}
}

// TestHLSMemoryIndex 流在线时索引直接取内存里的：不看磁盘文件、不理 Range，一律回 200 整份；
// 流下线之后按磁盘文件回复，这时 Range 照常生效。
func TestHLSMemoryIndex(t *testing.T) {
	he := startHLS(t, hlsBaseINI, false)
	out := he.publish(t, "live", "s")
	resp, index := he.get(t, "/live/s/hls.m3u8")
	cookie := cookieFrom(resp)
	if err := os.WriteFile(filepath.Join(he.dir, "hls_root/live/s/hls.m3u8"), []byte("DISK\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	resp, body := he.get(t, "/live/s/hls.m3u8", "Cookie", cookie, "Range", "bytes=0-4")
	if resp.StatusCode != 200 || body != index {
		t.Fatalf("在线时应回内存索引: %d %q", resp.StatusCode, body)
	}
	out.Close()
	waitFor(t, "流下线", func() bool { return he.reg.Find("hls", media.DefaultVhost, "live", "s") == nil })
	disk := he.diskFile(t, "live/s/hls.m3u8")
	resp, body = he.get(t, "/live/s/hls.m3u8", "Cookie", cookie, "Range", "bytes=0-4")
	if resp.StatusCode != 206 || body != disk[:5] || resp.Header.Get("Content-Range") != fmt.Sprintf("bytes 0-4/%d", len(disk)) {
		t.Fatalf("下线后应按磁盘文件回复: %d %v %q", resp.StatusCode, resp.Header, body)
	}
}

// TestHLSNoStream 流不在线：等待 general.maxStreamWaitMS 之后回 404 页，仍然下发 Cookie，并且发出「流不存在」事件。
func TestHLSNoStream(t *testing.T) {
	he := startHLS(t, hlsBaseINI, false)
	events := make(chan media.NotFoundEvent, 4)
	he.reg.NotFound.Subscribe(func(e media.NotFoundEvent) { events <- e })
	resp, body := he.get(t, "/live/none/hls.m3u8?token=n")
	if resp.StatusCode != 404 || !strings.Contains(body, "404 Not Found") || !strings.HasSuffix(resp.Header.Get("Set-Cookie"), ";path=/live/none/") {
		t.Fatalf("流不在线: %d %v %q", resp.StatusCode, resp.Header, body)
	}
	select {
	case e := <-events:
		if e.Info.Schema != "hls" || e.Info.App != "live" || e.Info.Stream != "none" || e.Sock == nil || e.Sock.PeerIP != "127.0.0.1" {
			t.Fatalf("流不存在事件 %+v", e)
		}
	default:
		t.Fatal("应发出流不存在事件")
	}
}

// TestHLSPlayHookAllow on_play 放行：第一次请求回调一次，之后带 Cookie 的请求不再回调。
func TestHLSPlayHookAllow(t *testing.T) {
	he, ah := startPlayHook(t, `{"code":0,"msg":"success"}`)
	he.publish(t, "live", "s")
	resp := he.resp(t, "/live/s/hls.m3u8?token=a")
	cookie := cookieFrom(resp)
	body := ah.lastBody()
	if resp.StatusCode != 200 || cookie == "" || ah.calls.Load() != 1 || body["schema"] != "hls" || body["app"] != "live" ||
		body["stream"] != "s" || body["params"] != "token=a" || body["ip"] != "127.0.0.1" {
		t.Fatalf("首次: %d %v 回调 %d 次 %v", resp.StatusCode, resp.Header, ah.calls.Load(), body)
	}
	for range 3 {
		if resp = he.resp(t, "/live/s/hls.m3u8?token=a", "Cookie", cookie); resp.StatusCode != 200 {
			t.Errorf("带 Cookie: %d", resp.StatusCode)
		}
	}
	if ah.calls.Load() != 1 {
		t.Errorf("带 Cookie 的请求不该再回调：%d 次", ah.calls.Load())
	}
}

// TestHLSPlayHookDeny on_play 拒绝：回 401 和错误文字并下发 Cookie；失败的结果被缓存，带 Cookie 重试不再回调；
// 换了查询串才重新鉴权。拒绝时没有 msg 字段，文字里写 null。
func TestHLSPlayHookDeny(t *testing.T) {
	cases := []struct{ name, reply, want string }{
		{"有原因", `{"code":-1,"msg":"forbidden"}`, `[auth failed]: code:-1 msg:"forbidden"`},
		{"没有原因", `{"code":1}`, `[auth failed]: code:1 msg:null`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			he, ah := startPlayHook(t, c.reply)
			resp, body := he.get(t, "/live/s/hls.m3u8?token=a")
			cookie := cookieFrom(resp)
			if resp.StatusCode != 401 || body != c.want || cookie == "" || resp.Header.Get("Content-Type") != "text/html; charset=utf-8" {
				t.Fatalf("拒绝: %d %v %q", resp.StatusCode, resp.Header, body)
			}
			if resp, body = he.get(t, "/live/s/hls.m3u8?token=a", "Cookie", cookie); resp.StatusCode != 401 || body != c.want || ah.calls.Load() != 1 {
				t.Errorf("失败结果应被缓存: %d %q 回调 %d 次", resp.StatusCode, body, ah.calls.Load())
			}
			if resp = he.resp(t, "/live/s/hls.m3u8?token=b", "Cookie", cookie); resp.StatusCode != 401 || ah.calls.Load() != 2 {
				t.Errorf("换了查询串应重新鉴权: %d 回调 %d 次", resp.StatusCode, ah.calls.Load())
			}
		})
	}
}

// TestHLSFlowReport 观看结束（Cookie 过期）时上报流量：字节数是索引和切片响应体之和，时长是创建到最后一次使用的整秒数。
func TestHLSFlowReport(t *testing.T) {
	he := startHLS(t, hlsBaseINI, false)
	he.publish(t, "live", "s")
	resp, index := he.get(t, "/live/s/hls.m3u8?token=1")
	cookie := cookieFrom(resp)
	he.clock.advance(5 * time.Second)
	_, ts := he.get(t, "/live/s/"+firstSegment(t, index), "Cookie", cookie)
	if len(he.flow.snapshot()) != 0 || he.reg.Find("hls", media.DefaultVhost, "live", "s").ReaderCount() != 1 {
		t.Fatal("没过期时不该上报，且这路流有 1 个观看者")
	}
	he.clock.advance(hlsCookieExpire)
	he.cookies.Sweep()
	waitFor(t, "流量上报", func() bool { return len(he.flow.snapshot()) == 1 })
	c := he.flow.snapshot()[0]
	if c.total != uint64(len(index)+len(ts)) || c.duration != 5 || !c.isPlayer || c.info.Schema != "hls" || c.info.Stream != "s" ||
		c.session.IP != "127.0.0.1" || c.session.ID == "" {
		t.Fatalf("流量上报 %+v", c)
	}
	if n := he.reg.Find("hls", media.DefaultVhost, "live", "s").ReaderCount(); n != 0 {
		t.Errorf("Cookie 过期后观看者应为 0：%d", n)
	}
}

// tryGet 发一个 GET 请求并带上 Cookie 头，错误交给调用方；不调用 t.Fatal，可以在子 goroutine 里用。
func (he *hlsTestEnv) tryGet(target, cookie string) (status int, body, setCookie string, err error) {
	req, err := http.NewRequest(http.MethodGet, he.base+target, nil)
	if err != nil {
		return 0, "", "", err
	}
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	cl := &http.Client{Timeout: hlsWaitLimit, Transport: &http.Transport{DisableKeepAlives: true}}
	resp, err := cl.Do(req)
	if err != nil {
		return 0, "", "", err
	}
	defer resp.Body.Close() //nolint:errcheck // 尽力清理：测试读完就丢
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), cookieFrom(resp), err
}

// TestHLSConcurrentPlayers 多个播放器同时取索引和切片（配 -race 检查数据竞争）：每个有自己的会话，
// 都算观看者；全部过期之后观看者回到 0，每个会话各上报一次流量。
func TestHLSConcurrentPlayers(t *testing.T) {
	const players = 8
	he := startHLS(t, hlsBaseINI, false)
	he.publish(t, "live", "s")
	var wg sync.WaitGroup
	for i := range players {
		wg.Go(func() {
			status, index, cookie, err := he.tryGet(fmt.Sprintf("/live/s/hls.m3u8?token=%d", i), "")
			if err != nil || status != 200 {
				t.Errorf("播放器 %d 取索引: %d %v", i, status, err)
				return
			}
			seg := "/live/s/" + firstLine(index)
			if status, _, _, err = he.tryGet(seg, cookie); err != nil || status != 200 {
				t.Errorf("播放器 %d 取切片: %d %v", i, status, err)
			}
		})
	}
	wg.Wait()
	src := he.reg.Find("hls", media.DefaultVhost, "live", "s")
	if src.ReaderCount() != players || len(src.Players()) != players {
		t.Fatalf("观看者 %d 个，播放列表 %d 个，期望 %d", src.ReaderCount(), len(src.Players()), players)
	}
	he.clock.advance(hlsCookieExpire)
	he.cookies.Sweep()
	waitFor(t, "全部上报", func() bool { return len(he.flow.snapshot()) == players })
	if src.ReaderCount() != 0 {
		t.Errorf("全部过期后观看者应为 0：%d", src.ReaderCount())
	}
}

// firstLine 返回 m3u8 里第一个不以 # 开头的非空行（第一个切片的地址）；没有时返回空串，可以在子 goroutine 里用。
func firstLine(index string) string {
	for line := range strings.SplitSeq(index, "\n") {
		if line != "" && !strings.HasPrefix(line, "#") {
			return line
		}
	}
	return ""
}

// TestHLSVhost 开了虚拟主机：流按请求里的 vhost 参数查找，文件在保存目录的 vhost 子目录下，m3u8 里的切片地址带 vhost 参数。
func TestHLSVhost(t *testing.T) {
	he := startHLS(t, "[http]\nrootPath=./www\n[general]\nmaxStreamWaitMS=50\nenableVhost=1\n", false)
	he.publishTuple(t, media.MediaTuple{Vhost: "v1", App: "live", Stream: "s"})
	resp, index := he.get(t, "/live/s/hls.m3u8?vhost=v1&token=1")
	cookie := cookieFrom(resp)
	if resp.StatusCode != 200 || cookie == "" || index != he.diskFile(t, "v1/live/s/hls.m3u8") || !strings.Contains(index, ".ts?vhost=v1\n") {
		t.Fatalf("索引: %d %v %q", resp.StatusCode, resp.Header, index)
	}
	seg := strings.TrimSuffix(firstSegment(t, index), "?vhost=v1")
	resp, ts := he.get(t, "/live/s/"+seg+"?vhost=v1", "Cookie", cookie)
	if resp.StatusCode != 200 || ts != he.diskFile(t, "v1/live/s/"+seg) {
		t.Fatalf("切片: %d %v len=%d", resp.StatusCode, resp.Header, len(ts))
	}
}

// TestHLSWithoutService 没接 HLS 服务时，/hls.m3u8 结尾的请求就是普通文件请求：找不到回 404，不下发 Cookie。
func TestHLSWithoutService(t *testing.T) {
	e := startEnv(t, "[http]\nrootPath=./www\n", false)
	resp, body := e.get(t, "/live/s/hls.m3u8?token=1")
	if resp.StatusCode != 404 || !strings.Contains(body, "404 Not Found") || resp.Header.Get("Set-Cookie") != "" {
		t.Fatalf("没接 HLS 服务: %d %v %q", resp.StatusCode, resp.Header, body)
	}
}

// TestHLSForeignCookie 带着别的用途的 Cookie（比如 on_http_access 签发的、作用目录相同）取 m3u8：
// 不会进入 HLS 播放流程，按普通文件处理，也就不会触发 on_play。
func TestHLSForeignCookie(t *testing.T) {
	access := &accessHook{reply: `{"code":0,"err":"","path":"","second":60}`}
	play := &accessHook{reply: `{"code":0,"msg":"success"}`}
	accessSrv, playSrv := httptest.NewServer(access), httptest.NewServer(play)
	t.Cleanup(accessSrv.Close)
	t.Cleanup(playSrv.Close)
	ini := hlsBaseINI + fmt.Sprintf("[hook]\nenable=1\non_http_access=%s/hook\non_play=%s/hook\nretry=0\ntimeoutSec=5\n", accessSrv.URL, playSrv.URL)
	he := startHLS(t, ini, true)
	if err := os.MkdirAll(filepath.Join(he.dir, "www/live/s"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(he.dir, "www/live/s/x.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	resp := he.resp(t, "/live/s/x.txt")
	cookie := cookieFrom(resp)
	if resp.StatusCode != 200 || cookie == "" {
		t.Fatalf("普通文件: %d %v", resp.StatusCode, resp.Header)
	}
	resp, body := he.get(t, "/live/s/hls.m3u8", "Cookie", cookie)
	if resp.StatusCode != 404 || !strings.Contains(body, "404 Not Found") || play.calls.Load() != 0 {
		t.Fatalf("别的 Cookie: %d %q on_play %d 次", resp.StatusCode, body, play.calls.Load())
	}
}
