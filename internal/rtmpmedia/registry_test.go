package rtmpmedia

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

const (
	// testWait 是等一个异步结果的最长时间：超过说明逻辑出了问题，不是机器慢。
	testWait = 10 * time.Second

	// testPoll 是轮询条件的间隔。
	testPoll = 5 * time.Millisecond

	// testNegativeWait 是确认「这段时间里没有发生某件事」要观察的时长。
	testNegativeWait = 150 * time.Millisecond

	// testVhost 是测试里推流地址用的虚拟主机，和关闭虚拟主机时的默认值一致。
	testVhost = "__defaultVhost__"
)

// waitUntil 轮询 cond 直到为真，超过 testWait 还不为真就让测试失败；不用固定休眠等结果。
func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(testWait)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("等待超时：%s", what)
		}
		time.Sleep(testPoll) // 轮询间隔，不是等结果：条件由 cond 判断，上面有总超时
	}
}

// testInfo 返回推流地址 rtmp://默认虚拟主机/live/<stream> 对应的媒体信息。
func testInfo(stream string) rtmp.MediaInfo {
	return rtmp.MediaInfo{Vhost: testVhost, App: "live", Stream: stream}
}

// testPeer 返回一个有两端地址的连接信息；Close 被调用的次数记在 closed 里（可以为 nil）。
func testPeer(closed *atomic.Int32) rtmp.Peer {
	return rtmp.Peer{
		ID:     "7-23",
		Remote: &net.TCPAddr{IP: net.IPv4(10, 0, 0, 2), Port: 50000},
		Local:  &net.TCPAddr{IP: net.IPv4(10, 0, 0, 1), Port: 1935},
		Close: func() {
			if closed != nil {
				closed.Add(1)
			}
		},
	}
}

// testPackets 是一组能让流登记并识别出 H.264 加 AAC 两条轨道的包。
func testPackets() []*rtmp.Packet {
	return []*rtmp.Packet{
		{Type: w.TypeVideo, Payload: w.H264Config()},
		{Type: w.TypeAudio, Payload: w.AACConfig()},
		{Type: w.TypeVideo, Payload: w.H264Key()},
		{Type: w.TypeAudio, Payload: w.AACFrame()},
		{Type: w.TypeVideo, Payload: w.H264Inter()},
	}
}

// feed 写入元数据和一组媒体包，让流完成登记（元数据和第一个媒体包都到了）。
func feed(t *testing.T, pub rtmp.Publisher) {
	t.Helper()
	if err := pub.SetMetaData(wireMeta()); err != nil {
		t.Fatal(err)
	}
	for _, p := range testPackets() {
		if err := pub.WritePacket(p); err != nil {
			t.Fatal(err)
		}
	}
}

// testConfig 返回测试用的登记表配置：直通模式，续推保留 1 秒，等流 2 秒。
func testConfig() Config {
	return Config{DirectProxy: true, ContinuePushMS: 1000, MaxStreamWait: 2 * time.Second}
}

// newMediaRegistry 创建登记表和全局媒体源表，两者连在一起。
func newMediaRegistry(cfg Config) (*Registry, *media.Registry) {
	mr := media.NewRegistry(nil)
	return NewServiceRegistry(func() Config { return cfg }, Services{Media: mr}), mr
}

// TestRegistry_conflictOnlyAfterRegister 同名推流只有在流登记（元数据和媒体包到齐）之后才算冲突：
// 登记前两个推流者都拿到写入权；登记后第三个被拒；原推流者断开后保留期内新连接可以接管；流注销后新连接得到全新的流。
func TestRegistry_conflictOnlyAfterRegister(t *testing.T) {
	t.Parallel()
	reg := NewRegistry(testConfig())
	info := testInfo("conflict")
	a, err := reg.Publish(t.Context(), info, rtmp.Peer{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Publish(t.Context(), info, rtmp.Peer{}); err != nil {
		t.Fatalf("流还没登记时第二个推流者应该能拿到写入权: %v", err)
	}
	feed(t, a)
	if _, err := reg.Publish(t.Context(), info, rtmp.Peer{}); !errors.Is(err, rtmp.ErrAlreadyPublishing) {
		t.Fatalf("流登记后同名推流应被拒绝，得到 %v", err)
	}
	a.Stop(time.Hour)
	b, err := reg.Publish(t.Context(), info, rtmp.Peer{})
	if err != nil {
		t.Fatalf("保留期内应能接管: %v", err)
	}
	if b.(*Publisher).stream != a.(*Publisher).stream {
		t.Fatal("接管应沿用同一路流")
	}
	b.Stop(0)
	c, err := reg.Publish(t.Context(), info, rtmp.Peer{})
	if err != nil {
		t.Fatal(err)
	}
	if c.(*Publisher).stream == a.(*Publisher).stream {
		t.Fatal("流注销后应创建新的流")
	}
}

// TestRegistry_continuePushExpires 续推保留时间到了、没人接管，流被注销：播放找不到，全局媒体源表里也没有；
// 没登记过的流断开时不需要保留。
func TestRegistry_continuePushExpires(t *testing.T) {
	t.Parallel()
	reg, mr := newMediaRegistry(testConfig())
	pub, err := reg.Publish(t.Context(), testInfo("expire"), rtmp.Peer{})
	if err != nil {
		t.Fatal(err)
	}
	feed(t, pub)
	if mr.Find(media.SchemaRTMP, testVhost, "live", "expire") == nil {
		t.Fatal("流登记后全局媒体源表里应该有它")
	}
	pub.Stop(50 * time.Millisecond)
	waitUntil(t, "保留期过后流被注销", func() bool { return reg.lookup(streamKey(testInfo("expire"))) == nil })
	waitUntil(t, "保留期过后全局媒体源表里没有这路流", func() bool {
		return mr.Find(media.SchemaRTMP, testVhost, "live", "expire") == nil
	})

	fresh, err := reg.Publish(t.Context(), testInfo("never"), rtmp.Peer{})
	if err != nil {
		t.Fatal(err)
	}
	fresh.Stop(time.Hour)
	if reg.lookup(streamKey(testInfo("never"))) != nil {
		t.Fatal("没登记过的流不会出现在登记表里")
	}
}

// TestRegistry_findSource 播放找流：已登记立即返回；还没有就等到它出现；等不到按 maxStreamWaitMS 超时返回「没有这路流」；
// 连接结束（ctx 取消）时返回取消原因。
// 允许超长：需要集中测试直接返回、等待唤醒、超时返回与ctx取消等四种场景。
func TestRegistry_findSource(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	reg := NewRegistry(cfg)
	info := testInfo("find")

	found := make(chan error, 1)
	go func() {
		_, err := reg.FindSource(t.Context(), info, rtmp.Peer{})
		found <- err
	}()
	select {
	case err := <-found:
		t.Fatalf("流还没出现，FindSource 不该返回: %v", err)
	case <-time.After(testNegativeWait):
	}
	pub, err := reg.Publish(t.Context(), info, rtmp.Peer{})
	if err != nil {
		t.Fatal(err)
	}
	feed(t, pub)
	select {
	case err := <-found:
		if err != nil {
			t.Fatalf("流出现后应找到: %v", err)
		}
	case <-time.After(testWait):
		t.Fatal("流登记后等待中的播放连接没有被唤醒")
	}
	if src, err := reg.FindSource(t.Context(), info, rtmp.Peer{}); err != nil || src == nil {
		t.Fatalf("已登记的流应立即找到: %v", err)
	}

	short := NewRegistry(Config{DirectProxy: true, MaxStreamWait: 30 * time.Millisecond})
	if _, err := short.FindSource(t.Context(), testInfo("none"), rtmp.Peer{}); !errors.Is(err, rtmp.ErrStreamNotFound) {
		t.Fatalf("等不到应返回没有这路流，得到 %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := reg.FindSource(ctx, testInfo("none"), rtmp.Peer{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("连接结束应返回取消原因，得到 %v", err)
	}
}

// TestRegistry_notFoundEvent 找不到流时广播「流不存在」事件，带上流标识和播放端地址；订阅者调用 Reject 后立即放弃等待。
func TestRegistry_notFoundEvent(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	cfg.MaxStreamWait = time.Hour
	reg, mr := newMediaRegistry(cfg)
	var got atomic.Pointer[media.NotFoundEvent]
	mr.NotFound.Subscribe(func(e media.NotFoundEvent) {
		got.Store(&e)
		e.Reject()
	})
	ctx, cancel := context.WithTimeout(t.Context(), testWait)
	defer cancel()
	_, err := reg.FindSource(ctx, testInfo("missing"), testPeer(nil))
	if !errors.Is(err, rtmp.ErrStreamNotFound) {
		t.Fatalf("Reject 后应立刻返回没有这路流，得到 %v", err)
	}
	e := got.Load()
	if e == nil || e.Info.Stream != "missing" || e.Sock == nil || e.Sock.PeerIP != "10.0.0.2" || e.Sock.PeerPort != 50000 {
		t.Fatalf("事件内容不对: %+v", e)
	}
}

// TestRegistry_mediaRegistration 流登记后出现在全局媒体源表里：来源是 RTMP 推流、带推流连接的地址，
// 轨道音频在前视频在后、都已就绪，HLS 录制状态为真；关闭这一路流会断开推流连接并立刻从两张表里消失，重复关闭没有副作用。
// 允许超长：需要集中验证媒体注册、OriginSock、音视频轨序、HLS状态、流量累计与Close关闭。
func TestRegistry_mediaRegistration(t *testing.T) {
	t.Parallel()
	reg, mr := newMediaRegistry(testConfig())
	var closed atomic.Int32
	pub, err := reg.Publish(t.Context(), testInfo("registered"), testPeer(&closed))
	if err != nil {
		t.Fatal(err)
	}
	if mr.Find(media.SchemaRTMP, testVhost, "live", "registered") != nil {
		t.Fatal("还没有数据时不该登记")
	}
	feed(t, pub)
	src := mr.Find(media.SchemaRTMP, testVhost, "live", "registered")
	if src == nil {
		t.Fatal("登记后应能在全局媒体源表里找到")
	}
	if src.OriginType() != media.OriginRTMPPush {
		t.Errorf("来源类型 %v", src.OriginType())
	}
	want := media.SockInfo{PeerIP: "10.0.0.2", PeerPort: 50000, LocalIP: "10.0.0.1", LocalPort: 1935, Identifier: "7-23"}
	if sock := src.OriginSock(); sock == nil || *sock != want {
		t.Errorf("来源连接 %+v，期望 %+v", sock, want)
	}
	tracks := src.Tracks(true)
	if len(tracks) != 2 || tracks[0].Codec() != media.CodecAAC || tracks[1].Codec() != media.CodecH264 {
		t.Fatalf("轨道应是 AAC 在前、H264 在后: %v", tracks)
	}
	if !src.IsRecording(media.RecordHLS) || src.IsRecording(media.RecordMP4) {
		t.Error("默认选项下 HLS 录制为真、MP4 为假")
	}
	if err := pub.WritePacket(&rtmp.Packet{Type: w.TypeVideo, Payload: w.H264Inter()}); err != nil {
		t.Fatal(err)
	}
	if src.TotalBytes(media.TrackVideo) == 0 {
		t.Error("登记之后写入的视频包应该被计入流量统计")
	}

	if !src.Close(true) || closed.Load() != 1 {
		t.Fatalf("关闭应断开推流连接一次，实际 %d 次", closed.Load())
	}
	if mr.Find(media.SchemaRTMP, testVhost, "live", "registered") != nil {
		t.Fatal("关闭后全局媒体源表里不该还有这路流")
	}
	if reg.lookup(streamKey(testInfo("registered"))) != nil {
		t.Fatal("关闭后登记表里不该还有这路流")
	}
	pub.Stop(0)
	if _, err := reg.Publish(t.Context(), testInfo("registered"), rtmp.Peer{}); err != nil {
		t.Fatalf("关闭后同名流可以重新推: %v", err)
	}
}

// TestRegistry_muteAudioTrack 只有视频的流：推流选项里 enable_audio 和 add_mute_audio 都开着（默认）时补一路静音 AAC，
// 音频在前，并随视频时间每 128 毫秒走一帧；任何一个关掉就不补。
// 允许超长：需要集中表驱动验证 add_mute_audio 为 true 和 false 两种分支。
func TestRegistry_muteAudioTrack(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ enableAudio, addMute bool }{{true, true}, {true, false}, {false, true}} {
		mute := c.enableAudio && c.addMute
		t.Run(fmt.Sprintf("enable_audio=%v,add_mute_audio=%v", c.enableAudio, c.addMute), func(t *testing.T) {
			t.Parallel()
			cfg := testConfig()
			reg, mr := newMediaRegistry(cfg)
			pub, err := reg.Publish(t.Context(), testInfo("video_only"), rtmp.Peer{})
			if err != nil {
				t.Fatal(err)
			}
			opt := &pub.(*Publisher).stream.option
			opt.EnableAudio, opt.AddMuteAudio = c.enableAudio, c.addMute
			meta := rtmp.Object{"width": 64.0, "height": 48.0, "videocodecid": 7.0, "framerate": 25.0}
			if err := pub.SetMetaData(meta); err != nil {
				t.Fatal(err)
			}
			for _, p := range testPackets() {
				if p.Type == w.TypeAudio {
					continue
				}
				if err := pub.WritePacket(p); err != nil {
					t.Fatal(err)
				}
			}
			src := mr.Find(media.SchemaRTMP, testVhost, "live", "video_only")
			if src == nil {
				t.Fatal("没找到流")
			}
			tracks := src.Tracks(false)
			if !mute {
				if len(tracks) != 1 || tracks[0].Codec() != media.CodecH264 {
					t.Fatalf("不补静音时只有视频轨道: %v", tracks)
				}
				return
			}
			if len(tracks) != 2 || tracks[0].Codec() != media.CodecAAC || tracks[1].Codec() != media.CodecH264 {
				t.Fatalf("应补静音 AAC 在前: %v", tracks)
			}
			if again := src.Tracks(false); again[0] != tracks[0] {
				t.Error("静音轨道整个流只建一次")
			}
			for i := range 12 {
				p := &rtmp.Packet{Type: w.TypeVideo, Timestamp: uint32(40 * (i + 1)), Payload: w.H264Inter()}
				if err := pub.WritePacket(p); err != nil {
					t.Fatal(err)
				}
			}
			if got := tracks[0].Info().Frames; got != 3 {
				t.Errorf("视频走到 480 毫秒，静音音轨每 128 毫秒补一帧，应补 3 帧，得到 %d", got)
			}
		})
	}
}

// TestRegistry_otherProtocolSource 全局媒体源表里已有同名的 rtmp 流：不是 RTMP 推流产生的（比如别的协议推上来转成的）
// 就不能被 RTMP 推流接管，回复 Already publishing；来源是 RTMP 推流的（刚注销、还没撤掉的旧流）不算冲突。
func TestRegistry_otherProtocolSource(t *testing.T) {
	t.Parallel()
	reg, mr := newMediaRegistry(testConfig())
	other := media.NewSource(media.SchemaRTMP, media.MediaTuple{Vhost: testVhost, App: "live", Stream: "foreign"}, false, nil)
	other.SetOrigin(fakeOrigin{typ: media.OriginRTSPPush})
	if err := mr.Register(other); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Publish(t.Context(), testInfo("foreign"), rtmp.Peer{}); !errors.Is(err, rtmp.ErrAlreadyPublishing) {
		t.Fatalf("别的协议产生的同名流应拒绝推流，得到 %v", err)
	}

	stale := media.NewSource(media.SchemaRTMP, media.MediaTuple{Vhost: testVhost, App: "live", Stream: "stale"}, false, nil)
	stale.SetOrigin(fakeOrigin{typ: media.OriginRTMPPush})
	if err := mr.Register(stale); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Publish(t.Context(), testInfo("stale"), rtmp.Peer{}); err != nil {
		t.Fatalf("来源是 RTMP 推流的旧流不算冲突: %v", err)
	}
}

// fakeOrigin 是测试里用的最小来源，只有类型有意义。
type fakeOrigin struct{ typ media.OriginType }

// Type 返回模拟来源类型。
func (o fakeOrigin) Type() media.OriginType { return o.typ }

// URL 返回模拟来源地址。
func (fakeOrigin) URL() string { return "" }

// Sock 返回模拟连接信息。
func (fakeOrigin) Sock() *media.SockInfo { return nil }

// Close 模拟关闭来源。
func (fakeOrigin) Close() bool { return true }

// TestRegistry_concurrent 多路流同时推流、播放、注销（-race 下跑）：没有数据竞争，全部结束后两张表都是空的。
// 推流者等播放者订阅完才结束，保证播放者一定能找到流。
// 允许超长：集中并发启动8路推流与播放并断言全生命周期无数据竞争。
func TestRegistry_concurrent(t *testing.T) {
	t.Parallel()
	reg, mr := newMediaRegistry(testConfig())
	var wg sync.WaitGroup
	for i := range 8 {
		name := fmt.Sprintf("c%d", i)
		playerDone := make(chan struct{})
		wg.Add(2)
		go func() {
			defer wg.Done()
			pub, err := reg.Publish(t.Context(), testInfo(name), testPeer(nil))
			if err != nil {
				t.Error(err)
				return
			}
			if err := pub.SetMetaData(wireMeta()); err != nil {
				t.Error(err)
			}
			for _, p := range testPackets() {
				if err := pub.WritePacket(p); err != nil {
					t.Error(err)
				}
			}
			<-playerDone
			pub.Stop(0)
		}()
		go func() {
			defer wg.Done()
			defer close(playerDone)
			src, err := reg.FindSource(t.Context(), testInfo(name), testPeer(nil))
			if err != nil {
				t.Error(err)
				return
			}
			src.Subscribe().Close()
		}()
	}
	wg.Wait()
	if left := mr.List("", "", "", ""); len(left) != 0 {
		t.Fatalf("全部注销后全局媒体源表里还剩 %d 路流", len(left))
	}
}

// TestRegistry_closeWhileWriting 推流者还在写包时从管理接口关闭这一路流（-race 下跑）：没有数据竞争，
// 关闭之后迟到的元数据和媒体包不会把流又登记回去。
// 允许超长：集中模拟边写包边从管理端强制关闭流的竞态保护。
func TestRegistry_closeWhileWriting(t *testing.T) {
	t.Parallel()
	reg, mr := newMediaRegistry(testConfig())
	stop := make(chan struct{})
	var closed atomic.Int32
	peer := testPeer(&closed)
	closeConn := peer.Close
	peer.Close = func() { closeConn(); close(stop) }
	pub, err := reg.Publish(t.Context(), testInfo("closing"), peer)
	if err != nil {
		t.Fatal(err)
	}
	feed(t, pub)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			if err := pub.WritePacket(&rtmp.Packet{Type: w.TypeVideo, Payload: w.H264Inter()}); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	src := mr.Find(media.SchemaRTMP, testVhost, "live", "closing")
	if src == nil || !src.Close(true) {
		t.Fatal("应能关闭已登记的流")
	}
	<-done
	if err := pub.SetMetaData(wireMeta()); err != nil {
		t.Fatalf("关闭后迟到的元数据应被无害地忽略: %v", err)
	}
	if err := pub.WritePacket(&rtmp.Packet{Type: w.TypeVideo, Payload: w.H264Inter()}); err != nil {
		t.Fatalf("关闭后迟到的媒体包应被无害地忽略: %v", err)
	}
	if reg.lookup(streamKey(testInfo("closing"))) != nil {
		t.Fatal("关闭后迟到的元数据不该把流重新登记回去")
	}
	if mr.Find(media.SchemaRTMP, testVhost, "live", "closing") != nil {
		t.Fatal("关闭后迟到的包不该让流重新出现在全局媒体源表里")
	}
}

// hookSink 是测试用的 Hook 接收端：按路径记下每次请求体，并按 reply 回复。
type hookSink struct {
	srv   *httptest.Server
	mu    sync.Mutex
	calls []hookCall
	reply func(path string) (status int, body string)
}

// hookCall 是接收端记下的一次请求。
type hookCall struct {
	path string
	body map[string]any
}

// newHookSink 启动接收端；reply 为空时一律回 {"code":0}。
func newHookSink(t *testing.T, reply func(path string) (int, string)) *hookSink {
	t.Helper()
	s := &hookSink{reply: reply}
	s.srv = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		body := decodeBody(t, r)
		s.mu.Lock()
		s.calls = append(s.calls, hookCall{path: r.URL.Path, body: body})
		s.mu.Unlock()
		status, text := http.StatusOK, `{"code":0}`
		if s.reply != nil {
			status, text = s.reply(r.URL.Path)
		}
		rw.WriteHeader(status)
		if _, err := rw.Write([]byte(text)); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(s.srv.Close)
	return s
}

// decodeBody 把 Hook 请求体解成对象；解不开时让测试失败并返回空对象。
func decodeBody(t *testing.T, r *http.Request) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		t.Errorf("Hook 请求体不是 JSON 对象: %v", err)
	}
	return body
}

// callsTo 返回发到某个路径的所有请求。
func (s *hookSink) callsTo(path string) []hookCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []hookCall
	for _, c := range s.calls {
		if c.path == path {
			out = append(out, c)
		}
	}
	return out
}

// hookClient 创建指向接收端的 Hook 客户端：推流鉴权、播放鉴权、流量上报都打开，不重试。
func hookClient(t *testing.T, sink *hookSink, extra map[string]string) *hook.Client {
	t.Helper()
	overrides := map[string]string{
		"hook.enable":         "1",
		"hook.on_publish":     sink.srv.URL + "/on_publish",
		"hook.on_play":        sink.srv.URL + "/on_play",
		"hook.on_flow_report": sink.srv.URL + "/on_flow_report",
		"hook.retry":          "0",
	}
	for k, v := range extra {
		overrides[k] = v
	}
	cfg := config.New()
	if _, err := cfg.Update(overrides, nil, filepath.Join(t.TempDir(), "config.ini")); err != nil {
		t.Fatal(err)
	}
	return hook.New(cfg, nil)
}

// hookRegistry 创建接了 Hook 的登记表。
func hookRegistry(hc *hook.Client) *Registry {
	return NewServiceRegistry(func() Config { return testConfig() }, Services{Hooks: hc})
}

// TestRegistry_publishAuth 推流鉴权：放行时 Hook 请求体里有流标识、推流来源和连接地址，Hook 应答里的选项（continue_push_ms）
// 覆盖配置值并体现在这次连接的续推时长上；拒绝时错误文字原样返回、不创建流。
func TestRegistry_publishAuth(t *testing.T) {
	t.Parallel()
	sink := newHookSink(t, func(string) (int, string) { return 200, `{"code":0,"continue_push_ms":123}` })
	reg := hookRegistry(hookClient(t, sink, nil))
	pub, err := reg.Publish(t.Context(), testInfo("auth"), testPeer(nil))
	if err != nil {
		t.Fatal(err)
	}
	if got := pub.ContinuePush(); got != 123*time.Millisecond {
		t.Errorf("续推时长 %v，应取 Hook 应答里的 123ms", got)
	}
	calls := sink.callsTo("/on_publish")
	if len(calls) != 1 {
		t.Fatalf("on_publish 请求 %d 次", len(calls))
	}
	b := calls[0].body
	if b["app"] != "live" || b["stream"] != "auth" || b["ip"] != "10.0.0.2" || b["id"] != "7-23" || b["originTypeStr"] != "rtmp_push" || b["originType"] != float64(1) {
		t.Errorf("请求体不对: %v", b)
	}

	deny := newHookSink(t, func(string) (int, string) { return 200, `{"code":-1,"msg":"no way"}` })
	reg = hookRegistry(hookClient(t, deny, nil))
	_, err = reg.Publish(t.Context(), testInfo("denied"), testPeer(nil))
	if err == nil || err.Error() != `[auth failed]: code:-1 msg:"no way"` {
		t.Fatalf("拒绝的错误文字不对: %v", err)
	}
	if reg.lookup(streamKey(testInfo("denied"))) != nil {
		t.Fatal("鉴权失败不该留下流")
	}
}

// TestRegistry_publishAuthBadReply 推流鉴权的应答异常：状态码不是 200、体不是 JSON、code 不是整数都按失败返回；
// 应答体是数组这类 JSON 时官方版一直没有结果，这里挂到连接结束（ctx 取消）并返回取消原因。
// 允许超长：集中表驱动验证HTTP 500、非JSON、非整数code及数组应答等畸形响应。
func TestRegistry_publishAuthBadReply(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"状态码 500", 500, `{"code":0}`, "[bad http status code]:500"},
		{"体不是 JSON", 200, `not json`, "[parse json failed]:"},
		{"code 是字符串", 200, `{"code":"0"}`, "[json code]:code not int:"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			sink := newHookSink(t, func(string) (int, string) { return c.status, c.body })
			reg := hookRegistry(hookClient(t, sink, nil))
			_, err := reg.Publish(t.Context(), testInfo("bad"), testPeer(nil))
			if err == nil || !strings.HasPrefix(err.Error(), c.want) {
				t.Fatalf("错误 %v，期望前缀 %q", err, c.want)
			}
		})
	}
	t.Run("应答体是数组", func(t *testing.T) {
		t.Parallel()
		sink := newHookSink(t, func(string) (int, string) { return 200, `[]` })
		reg := hookRegistry(hookClient(t, sink, nil))
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			_, err := reg.Publish(ctx, testInfo("array"), testPeer(nil))
			done <- err
		}()
		waitUntil(t, "Hook 收到请求", func() bool { return len(sink.callsTo("/on_publish")) == 1 })
		select {
		case err := <-done:
			t.Fatalf("应一直挂起，却返回了 %v", err)
		case <-time.After(testNegativeWait):
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("取消后应返回取消原因，得到 %v", err)
		}
	})
}

// TestRegistry_publishAuthTimeout 推流鉴权的 Hook 超过 hook.timeoutSec 没有应答：按网络错误返回，不创建流。
func TestRegistry_publishAuthTimeout(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	t.Cleanup(func() { close(release); slow.Close() })
	cfg := config.New()
	over := map[string]string{"hook.enable": "1", "hook.on_publish": slow.URL, "hook.retry": "0", "hook.timeoutSec": "0.2"}
	if _, err := cfg.Update(over, nil, filepath.Join(t.TempDir(), "config.ini")); err != nil {
		t.Fatal(err)
	}
	reg := hookRegistry(hook.New(cfg, nil))
	_, err := reg.Publish(t.Context(), testInfo("slow"), testPeer(nil))
	if err == nil || !strings.HasPrefix(err.Error(), "[network err]:") {
		t.Fatalf("超时应按网络错误返回: %v", err)
	}
}

// TestRegistry_playAuth 播放鉴权：放行返回空，拒绝时错误文字原样返回；请求体里有流标识和播放端地址。
func TestRegistry_playAuth(t *testing.T) {
	t.Parallel()
	allow := newHookSink(t, nil)
	reg := hookRegistry(hookClient(t, allow, nil))
	if err := reg.AuthPlay(t.Context(), testInfo("p"), testPeer(nil)); err != nil {
		t.Fatal(err)
	}
	calls := allow.callsTo("/on_play")
	if len(calls) != 1 || calls[0].body["stream"] != "p" || calls[0].body["ip"] != "10.0.0.2" || calls[0].body["port"] != float64(50000) {
		t.Fatalf("on_play 请求不对: %v", calls)
	}
	deny := newHookSink(t, func(string) (int, string) { return 200, `{"code":-2,"msg":"nope"}` })
	reg = hookRegistry(hookClient(t, deny, nil))
	err := reg.AuthPlay(t.Context(), testInfo("p"), testPeer(nil))
	if err == nil || err.Error() != `[auth failed]: code:-2 msg:"nope"` {
		t.Fatalf("拒绝的错误文字不对: %v", err)
	}
	if err := NewRegistry(testConfig()).AuthPlay(t.Context(), testInfo("p"), testPeer(nil)); err != nil {
		t.Fatalf("没接 Hook 时应放行: %v", err)
	}
}

// TestRegistry_flowReport 连接结束的流量统计在后台发 on_flow_report：带总字节数、持续秒数、是否播放端和连接地址；
// 没接 Hook 时什么也不做；应答挂起时不会阻塞调用方。
func TestRegistry_flowReport(t *testing.T) {
	t.Parallel()
	sink := newHookSink(t, nil)
	reg := hookRegistry(hookClient(t, sink, nil))
	reg.FlowReport(rtmp.FlowReport{Info: testInfo("flow"), Peer: testPeer(nil), Bytes: 2048, Duration: 3 * time.Second, IsPlayer: true})
	waitUntil(t, "收到 on_flow_report", func() bool { return len(sink.callsTo("/on_flow_report")) == 1 })
	b := sink.callsTo("/on_flow_report")[0].body
	if b["totalBytes"] != float64(2048) || b["duration"] != float64(3) || b["player"] != true || b["stream"] != "flow" || b["ip"] != "10.0.0.2" {
		t.Errorf("请求体不对: %v", b)
	}
	NewRegistry(testConfig()).FlowReport(rtmp.FlowReport{Info: testInfo("flow")})

	hang := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-hang }))
	t.Cleanup(func() { close(hang); slow.Close() })
	hc := hookClient(t, sink, map[string]string{"hook.on_flow_report": slow.URL})
	returned := make(chan struct{})
	go func() {
		hookRegistry(hc).FlowReport(rtmp.FlowReport{Info: testInfo("flow"), Peer: testPeer(nil)})
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(testWait):
		t.Fatal("流量上报不该阻塞调用方")
	}
}

// TestRegistry_readers 容许重复退订，只有最后一人离开后才能非强制关流。
func TestRegistry_readers(t *testing.T) {
	reg, mr := newMediaRegistry(testConfig())
	pub := publishN(t, reg, "readers", 1)[0]
	feed(t, pub)
	stream := pub.(*Publisher).stream
	src := mr.List("", "", "", "")[0]
	check := func(want int) {
		t.Helper()
		if src.ReaderCount() != want || src.TotalReaderCount() != want {
			t.Fatalf("观众数 %d/%d，期望 %d", src.ReaderCount(), src.TotalReaderCount(), want)
		}
		if want > 0 && src.Close(false) {
			t.Fatal("有观众时不应非强制关流")
		}
	}
	check(0)
	a := stream.Subscribe()
	check(1)
	b := stream.Subscribe()
	check(2)
	a.Close()
	a.Close()
	check(1)
	b.Close()
	check(0)
	if !src.Close(false) || len(mr.List("", "", "", "")) != 0 {
		t.Fatal("观众都离开后应能关流")
	}
}

// pushDirectPackets 依次喂配置和三对音视频包，让测试能分辨就绪后是否还在解包。
func pushDirectPackets(t *testing.T, s *Stream, conf, key []byte) {
	t.Helper()
	for _, p := range []*rtmp.Packet{
		{Type: w.TypeVideo, Payload: conf}, {Type: w.TypeAudio, Payload: w.AACConfig()},
		{Type: w.TypeVideo, Payload: key}, {Type: w.TypeAudio, Payload: w.AACFrame()},
		{Type: w.TypeVideo, Payload: key}, {Type: w.TypeAudio, Payload: w.AACFrame()},
		{Type: w.TypeVideo, Payload: key}, {Type: w.TypeAudio, Payload: w.AACFrame()},
	} {
		if err := s.WritePacket(p); err != nil {
			t.Fatal(err)
		}
	}
}

// TestDirectProxyFrameCounts 用纯直通的真实配置验证首帧和缓存回放都记入统计，之后停止解包。
// 对照上游 av1_rtmp_metadata.py 的 AV1 与 HEVC，时间分隔符在前时 AV1 不把这帧记成关键帧。
func TestDirectProxyFrameCounts(t *testing.T) {
	cfg := ConfigFrom(config.New().Snapshot())
	const seq = "\x0a\x0c\x00\x00\x00\x62\xea\x7f\xec\xfb\x95\xf2\x00\x80"
	for _, tc := range []struct {
		name      string
		id        float64
		conf, key []byte
		keyCount  uint64
	}{
		{"av1-a", 0x61763031, []byte("\x90av01\x81\x0c\x0c\x00" + seq), []byte("\x91av01\x12\x00" + seq), 0},
		{"av1-b", 0x61763031, []byte("\x90av01\x81\x0c\x0c\x00" + seq), []byte("\x91av01" + seq), 2},
		{"hevc", 0x68766331, w.H265ConfigEnhanced(), w.H265Enhanced(true, 0, w.H265IDR()), 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg := NewServiceRegistry(func() Config { return cfg }, Services{Media: media.NewRegistry(nil)})
			s := newStream(reg, tc.name, cfg)
			s.option = media.ProtocolOption{EnableAudio: true, EnableRTMP: true}
			if err := s.SetMetaData(rtmp.Object{"videocodecid": tc.id, "framerate": 60.0, "audiocodecid": 10.0}); err != nil {
				t.Fatal(err)
			}
			pushDirectPackets(t, s, tc.conf, tc.key)
			tracks := s.Tracks(true)
			if len(tracks) != 2 {
				t.Fatalf("期望两条轨道，得到 %d", len(tracks))
			}
			a, v := tracks[0].Info(), tracks[1].Info()
			if a.Frames != 2 || v.Frames != 2 || v.KeyFrames != tc.keyCount {
				t.Fatalf("首帧统计不符 %+v %+v", a, v)
			}
		})
	}
}

// TestRegistry_readerDisconnect 并发退订和关环只应各扣一次人数，关环后再次退出也不应变负。
func TestRegistry_readerDisconnect(t *testing.T) {
	reg, mr := newMediaRegistry(testConfig())
	pub := publishN(t, reg, "disconnect", 1)[0]
	feed(t, pub)
	stream := pub.(*Publisher).stream
	src := mr.List("", "", "", "")[0]
	first, second := stream.Subscribe(), stream.Subscribe()
	var wg sync.WaitGroup
	wg.Go(first.Close)
	wg.Go(func() { pub.Stop(0) })
	wg.Wait()
	if src.ReaderCount() != 0 || src.TotalReaderCount() != 0 {
		t.Fatalf("关环后仍有 %d 个观众", src.ReaderCount())
	}
	second.Close()
	if src.ReaderCount() != 0 {
		t.Fatal("重复退出改变了人数")
	}
}

// TestDirectConcurrentAPI 模拟 API 查轨道时推流端还在补齐 AV1 视频和音频，首帧就绪前后的轨道查询都应安全。
func TestDirectConcurrentAPI(t *testing.T) {
	cfg := ConfigFrom(config.New().Snapshot())
	reg := NewServiceRegistry(func() Config { return cfg }, Services{Media: media.NewRegistry(nil)})
	s := newStream(reg, "concurrent", cfg)
	s.option = media.ProtocolOption{EnableAudio: true, EnableRTMP: true}
	if err := s.SetMetaData(rtmp.Object{"videocodecid": "av01", "framerate": 60.0, "audiocodecid": 10.0}); err != nil {
		t.Fatal(err)
	}
	const seq = "\x0a\x0c\x00\x00\x00\x62\xea\x7f\xec\xfb\x95\xf2\x00\x80"
	src := media.NewSource(media.SchemaRTMP, testInfo("concurrent").MediaTuple, false, nil)
	src.SetOrigin(s)
	var wg sync.WaitGroup
	wg.Go(func() {
		for range 64 {
			src.JSON(true)
			s.Tracks(true)
		}
	})
	pushDirectPackets(t, s, []byte("\x90av01\x81\x0c\x0c\x00"+seq), []byte("\x91av01"+seq))
	wg.Wait()
	if len(src.Tracks(true)) != 2 {
		t.Fatal("首帧结束后应能查到两条已就绪轨道")
	}
}
