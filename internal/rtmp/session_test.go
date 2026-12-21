package rtmp

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"strconv"
	"sync"
	"testing"
	"time"

	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
	"github.com/gowvp/go-zlmediakit/internal/netx"
)

// 本文件测试里用的固定时间。
const (
	// waitLimit 是等一个事件（连接结束、回调发生）的最长时间，到点还没发生就让用例失败。
	waitLimit = 5 * time.Second

	// statusWait 是等服务端回复 onStatus 的最长静默时间。
	statusWait = 3 * time.Second

	// pollStep 是轮询事件的间隔。
	pollStep = 5 * time.Millisecond

	// testHold 是测试里推流器声明的断线续推时长。
	testHold = 7 * time.Second
)

// recv 在 waitLimit 内从通道取一个值，超时让用例失败。
func recv[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(waitLimit):
		t.Fatal("等待事件超时")
	}
	var zero T
	return zero
}

// waitEnded 轮询会话登记表，直到服务端把所有连接都收尾完（会话处理函数已经返回）。
func waitEnded(t *testing.T, reg *netx.Registry) {
	t.Helper()
	deadline := time.Now().Add(waitLimit)
	for reg.Len() > 0 {
		if time.Now().After(deadline) {
			t.Fatalf("还有 %d 条连接没有结束", reg.Len())
		}
		time.Sleep(pollStep)
	}
}

// recPublisher 是记录型推流写入权：把收到的调用都送进通道，让测试按顺序检查。
type recPublisher struct {
	hold     time.Duration // ContinuePush 返回的时长
	metaErr  error         // SetMetaData 要返回的错误
	writeErr error         // WritePacket 要返回的错误
	metas    chan any
	packets  chan *Packet
	stops    chan time.Duration
}

// newRecPublisher 创建记录型推流写入权。
func newRecPublisher(hold time.Duration) *recPublisher {
	const queue = 64
	return &recPublisher{
		hold:    hold,
		metas:   make(chan any, queue),
		packets: make(chan *Packet, queue),
		stops:   make(chan time.Duration, queue),
	}
}

// SetMetaData 记录元数据，按配置返回错误。
func (p *recPublisher) SetMetaData(meta any) error {
	p.metas <- meta
	return p.metaErr
}

// WritePacket 记录写入的包，按配置返回错误。
func (p *recPublisher) WritePacket(pkt *Packet) error {
	p.packets <- pkt
	return p.writeErr
}

// ContinuePush 返回声明的续推时长。
func (p *recPublisher) ContinuePush() time.Duration { return p.hold }

// Stop 记录结束推流时的保留时长。
func (p *recPublisher) Stop(hold time.Duration) { p.stops <- hold }

// recHandler 是记录型 Handler：Publish 按调用顺序返回预先准备好的推流写入权，并把收到的流标识和对端信息交给测试检查。
type recHandler struct {
	mu    sync.Mutex
	pubs  []*recPublisher // 还没分发出去的写入权，按调用顺序取
	gate  chan struct{}   // 非空时 Publish 先等它被关闭，用来让两次 publish 同时挂起
	enter chan struct{}   // 每次进入 Publish 发一个信号
	infos chan MediaInfo
	peers chan Peer
}

// newRecHandler 创建记录型 Handler，pubs 是依次分发的写入权。
func newRecHandler(pubs ...*recPublisher) *recHandler {
	const queue = 16
	return &recHandler{pubs: pubs, enter: make(chan struct{}, queue), infos: make(chan MediaInfo, queue), peers: make(chan Peer, queue)}
}

// Publish 记录调用，等放行信号（如果有），再把下一个写入权交出去。
func (h *recHandler) Publish(_ context.Context, info MediaInfo, peer Peer) (Publisher, error) {
	h.infos <- info
	h.peers <- peer
	h.enter <- struct{}{}
	if h.gate != nil {
		<-h.gate
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	pub := h.pubs[0]
	h.pubs = h.pubs[1:]
	return pub, nil
}

// AuthPlay 一律放行。
func (h *recHandler) AuthPlay(context.Context, MediaInfo, Peer) error { return nil }

// FindSource 没有任何流。
func (h *recHandler) FindSource(context.Context, MediaInfo, Peer) (Source, error) {
	return nil, ErrStreamNotFound
}

// flowHandler 在 fakeRegistry 的基础上实现 FlowReporter，把流量统计送进通道。
type flowHandler struct {
	*fakeRegistry
	reports chan FlowReport
}

// FlowReport 记录一次流量统计。
func (h *flowHandler) FlowReport(r FlowReport) { h.reports <- r }

// startTracked 启动 RTMP 服务并返回端口和会话登记表，测试用登记表等连接真正结束。
func startTracked(t *testing.T, srv *Server) (int, *netx.Registry) {
	t.Helper()
	reg := netx.NewRegistry()
	return serveRTMP(t, srv, reg), reg
}

// dialRTMP 连到本机 RTMP 服务，测试结束自动关闭连接。
func dialRTMP(t *testing.T, port int) *w.Session {
	t.Helper()
	s, err := w.Dial("127.0.0.1:" + strconv.Itoa(port))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

// openPublisher 新开一条连接，完成握手、connect、createStream，再发 publish 并等第一条状态消息。
func openPublisher(t *testing.T, port int, stream string) *w.Session {
	t.Helper()
	s := openReady(t, port)
	s.SendCmd(w.MediaStream, w.PublishCmd(3, stream, "live"))
	s.Drain("publish", w.Quiet(statusWait), w.StopAfter(w.IsAnyStatus))
	return s
}

// openReady 新开一条连接，完成握手、connect 和 createStream。
func openReady(t *testing.T, port int) *w.Session {
	t.Helper()
	s := dialRTMP(t, port)
	s.Setup()
	s.SendCmd(0, w.CreateStreamCmd(2))
	s.Drain("createStream")
	return s
}

// sendMedia 在推流连接上发一个音视频包，csid 按类型固定。
func sendMedia(s *w.Session, typ byte, payload []byte) {
	csid := uint32(7)
	if typ == w.TypeAudio {
		csid = 6
	}
	s.Send(w.Msg{Type: typ, Stream: w.MediaStream, Payload: payload}, csid)
}

// pushStream 推元数据、两个序列头、一个关键帧和一帧音频，让流登记到媒体源并带上 GOP 缓存。
func pushStream(s *w.Session) {
	const dataCSID = 4
	s.Send(w.Msg{Type: w.TypeData, Stream: w.MediaStream, Payload: w.SetDataFrame(w.Metadata())}, dataCSID)
	sendMedia(s, w.TypeVideo, w.H264Config())
	sendMedia(s, w.TypeAudio, w.AACConfig())
	sendMedia(s, w.TypeVideo, w.H264Key())
	sendMedia(s, w.TypeAudio, w.AACFrame())
}

// statusDescription 从会话收到的消息里找出状态码为 code 的 onStatus，返回它的 description；找不到返回空串。
func statusDescription(s *w.Session, code string) string {
	for _, ph := range s.Result()["phases"].([]map[string]any) {
		msgs, _ := ph["messages"].([]any)
		for _, m := range msgs {
			amf, _ := m.(map[string]any)["amf"].([]any)
			if len(amf) < 4 || amf[0] != "onStatus" {
				continue
			}
			if obj, _ := amf[3].(map[string]any); obj["code"] == code {
				desc, _ := obj["description"].(string)
				return desc
			}
		}
	}
	return ""
}

// TestPublishTwiceOnOneConnection 同一条连接上第二次 publish：回复 BadName（Already publishing.）并断开连接。
// 官方版这里会因为断言失败让整个进程崩溃（实测），Go 版不照抄崩溃，已登记在 docs/deviations.md。
func TestPublishTwiceOnOneConnection(t *testing.T) {
	t.Parallel()
	port, reg := startTracked(t, NewServer(DefaultConfig(), newFakeRegistry(time.Second)))
	s := openPublisher(t, port, "twice")
	if !s.Saw("NetStream.Publish.Start") {
		t.Fatal("第一次 publish 应该成功")
	}
	s.SendCmd(w.MediaStream, w.PublishCmd(4, "twice_2", "live"))
	s.Drain("second_publish", w.UntilClosed(), w.MaxWait(statusWait))
	if s.Err() != nil || !s.Saw("NetStream.Publish.BadName") || !s.Closed() {
		t.Fatalf("第二次 publish 应该收到 BadName 并断开: err=%v closed=%v", s.Err(), s.Closed())
	}
	if got := statusDescription(s, "NetStream.Publish.BadName"); got != "Already publishing." {
		t.Errorf("description = %q", got)
	}
	waitEnded(t, reg)
}

// TestPublishTwiceWhilePending 第一次 publish 的鉴权还没结束时又来了第二次：两份推流权都要还回去，连接被断开。
func TestPublishTwiceWhilePending(t *testing.T) {
	t.Parallel()
	first, second := newRecPublisher(0), newRecPublisher(0)
	h := newRecHandler(first, second)
	h.gate = make(chan struct{})
	port, reg := startTracked(t, NewServer(DefaultConfig(), h))
	s := openReady(t, port)
	s.SendCmd(w.MediaStream, w.PublishCmd(3, "pending", "live"))
	s.SendCmd(w.MediaStream, w.PublishCmd(4, "pending", "live"))
	recv(t, h.enter)
	recv(t, h.enter)
	close(h.gate)
	s.Drain("result", w.UntilClosed(), w.MaxWait(statusWait))
	waitEnded(t, reg)
	for i, p := range []*recPublisher{first, second} {
		if got := recv(t, p.stops); got != 0 {
			t.Errorf("第 %d 份推流权应该立即注销，实际保留 %v", i+1, got)
		}
		if len(p.stops) != 0 {
			t.Errorf("第 %d 份推流权被注销了多次", i+1)
		}
	}
	if !s.Saw("NetStream.Publish.BadName") || !s.Closed() {
		t.Errorf("重复 publish 应该收到 BadName 并断开: closed=%v", s.Closed())
	}
}

// TestPublisherEnds 推流连接以不同方式结束时，推流写入权收到的保留时长：异常断开保留流等续推，主动结束一律不保留。
func TestPublisherEnds(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		end  func(t *testing.T, s *w.Session, h *recHandler)
		want time.Duration
	}{
		{"客户端直接断开", func(_ *testing.T, s *w.Session, _ *recHandler) { s.Close() }, testHold},
		{"客户端发 deleteStream", func(_ *testing.T, s *w.Session, _ *recHandler) {
			s.SendCmd(w.MediaStream, w.DeleteStreamCmd(5, w.MediaStream))
		}, 0},
		{"媒体源所有者关闭连接", func(t *testing.T, _ *w.Session, h *recHandler) {
			recv(t, h.peers).Close()
		}, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pub := newRecPublisher(testHold)
			h := newRecHandler(pub)
			port, reg := startTracked(t, NewServer(DefaultConfig(), h))
			s := openPublisher(t, port, "ends")
			if !s.Saw("NetStream.Publish.Start") {
				t.Fatal("publish 应该成功")
			}
			tc.end(t, s, h)
			if got := recv(t, pub.stops); got != tc.want {
				t.Errorf("保留时长 = %v，期望 %v", got, tc.want)
			}
			waitEnded(t, reg)
			if len(pub.stops) != 0 {
				t.Error("推流写入权只应该被注销一次")
			}
		})
	}
}

// TestPeerCloseIsSafeAfterEnd 会话结束之后再调用 Peer.Close 不会 panic，也不影响别的连接。
func TestPeerCloseIsSafeAfterEnd(t *testing.T) {
	t.Parallel()
	h := newRecHandler(newRecPublisher(0))
	port, reg := startTracked(t, NewServer(DefaultConfig(), h))
	s := openPublisher(t, port, "late_close")
	peer := recv(t, h.peers)
	if peer.ID == "" || peer.Remote == nil || peer.Local == nil || peer.Close == nil {
		t.Fatalf("Peer 信息不完整: %+v", peer)
	}
	s.Close()
	waitEnded(t, reg)
	peer.Close()
	peer.Close()
}

// TestPublishedMediaDefaultMetadata 推流器没发元数据时，第一个音视频包到来之前先用默认元数据设置媒体源。
func TestPublishedMediaDefaultMetadata(t *testing.T) {
	t.Parallel()
	pub := newRecPublisher(0)
	port := startRTMP(t, NewServer(DefaultConfig(), newRecHandler(pub)))
	s := openPublisher(t, port, "default_meta")
	sendMedia(s, w.TypeVideo, w.H264Config())
	if got := recv(t, pub.metas); !reflect.DeepEqual(got, defaultMetadata()) {
		t.Errorf("元数据 = %#v，期望默认元数据 %#v", got, defaultMetadata())
	}
	if pkt := recv(t, pub.packets); !bytes.Equal(pkt.Payload, w.H264Config()) || pkt.Type != TypeVideo {
		t.Errorf("第一个包不对: %+v", pkt)
	}
}

// TestPublishedMediaHoldsConfigFrames 推流成功之前收到的配置帧每种类型只留第一个（非配置帧直接丢弃），
// 推流成功后第一个包到来时按后收到的先写的顺序补写。
func TestPublishedMediaHoldsConfigFrames(t *testing.T) {
	t.Parallel()
	pub := newRecPublisher(0)
	port := startRTMP(t, NewServer(DefaultConfig(), newRecHandler(pub)))
	s := openReady(t, port)
	otherAAC := append(w.AACConfig()[:2:2], 0x11, 0x90)
	sendMedia(s, w.TypeAudio, w.AACConfig())
	sendMedia(s, w.TypeVideo, w.H264Config())
	sendMedia(s, w.TypeAudio, otherAAC)
	sendMedia(s, w.TypeVideo, w.H264Inter())
	s.SendCmd(w.MediaStream, w.PublishCmd(3, "hold_cfg", "live"))
	s.Drain("publish", w.Quiet(statusWait), w.StopAfter(w.IsAnyStatus))
	sendMedia(s, w.TypeVideo, w.H264Key())
	want := [][]byte{w.H264Config(), w.AACConfig(), w.H264Key()}
	for i, payload := range want {
		if pkt := recv(t, pub.packets); !bytes.Equal(pkt.Payload, payload) {
			t.Errorf("第 %d 个写入的包不对: % x", i+1, pkt.Payload[:min(len(pkt.Payload), 8)])
		}
	}
}

// TestPublishedMediaRejectedMetadata 媒体源拒绝元数据（返回错误）时，服务端断开推流连接并归还推流权。
func TestPublishedMediaRejectedMetadata(t *testing.T) {
	t.Parallel()
	pub := newRecPublisher(0)
	pub.metaErr = errors.New("元数据不合法")
	port, reg := startTracked(t, NewServer(DefaultConfig(), newRecHandler(pub)))
	s := openPublisher(t, port, "bad_meta")
	sendMedia(s, w.TypeVideo, w.H264Config())
	s.Drain("end", w.UntilClosed(), w.MaxWait(statusWait))
	if !s.Closed() || recv(t, pub.stops) != 0 {
		t.Errorf("元数据被拒绝时应该断开连接并注销推流: closed=%v", s.Closed())
	}
	waitEnded(t, reg)
}

// TestPublishedMediaRejectedPacket 媒体源拒绝音视频包（返回错误）时，服务端断开推流连接并归还推流权。
func TestPublishedMediaRejectedPacket(t *testing.T) {
	t.Parallel()
	pub := newRecPublisher(0)
	pub.writeErr = errors.New("包不合法")
	port, reg := startTracked(t, NewServer(DefaultConfig(), newRecHandler(pub)))
	s := openPublisher(t, port, "bad_packet")
	sendMedia(s, w.TypeVideo, w.H264Config())
	s.Drain("end", w.UntilClosed(), w.MaxWait(statusWait))
	if !s.Closed() || recv(t, pub.stops) != 0 {
		t.Errorf("包被拒绝时应该断开连接并注销推流: closed=%v", s.Closed())
	}
	waitEnded(t, reg)
}

// TestPlayerCannotSendMedia 播放连接发来音视频包是非法的，服务端断开它。
func TestPlayerCannotSendMedia(t *testing.T) {
	t.Parallel()
	port, reg := startTracked(t, NewServer(DefaultConfig(), newFakeRegistry(time.Second)))
	pusher := openPublisher(t, port, "no_media_from_player")
	pushStream(pusher)
	pusher.Drain("settle", w.Quiet(300*time.Millisecond))
	player := openReady(t, port)
	player.SendCmd(w.MediaStream, w.PlayCmd(4, "no_media_from_player"))
	player.Drain("play", w.Quiet(statusWait), w.StopAfter(w.IsStatus("NetStream.Play.Start")))
	if !player.Saw("NetStream.Play.Start") {
		t.Fatal("播放应该成功")
	}
	sendMedia(player, w.TypeAudio, w.AACFrame())
	player.Drain("end", w.UntilClosed(), w.MaxWait(statusWait))
	if !player.Closed() {
		t.Error("播放连接发来音视频包应该被断开")
	}
	pusher.Close()
	waitEnded(t, reg)
}

// flowCase 是一条流量统计用例：阈值（KB）、连接怎么用、期望是否上报以及上报时是否算播放器。
type flowCase struct {
	name       string
	thresholdK int
	publish    bool
	raw        bool // 只建立 TCP 连接，什么都不发
	wantReport bool
	wantPlayer bool
}

// flowCases 返回流量统计的用例清单。
func flowCases() []flowCase {
	return []flowCase{
		{"握手收发相加超过五千字节", 5, false, false, true, true},
		{"推流连接达到阈值", 1, true, false, true, false},
		{"没达到阈值不上报", 100, false, false, false, false},
		{"阈值为零时没发数据也上报", 0, false, true, true, true},
		{"负阈值转成大额无符号字节数", -3, false, false, false, false},
		{"阈值乘 1024 后溢出为零", 1 << 22, false, true, true, true},
	}
}

// runFlowCase 按用例启动服务、制造一条连接并让它结束，返回收到的上报（不期望上报时为 nil）。
// 期望上报时直接等上报事件：只建立 TCP 连接就关闭的情况下，服务端可能还没把连接登记进会话登记表，
// 靠登记表判断连接是否结束会提前返回；不期望上报时，连接收尾（登记表清空）后再确认确实没有上报。
func runFlowCase(t *testing.T, tc flowCase) *FlowReport {
	t.Helper()
	cfg := DefaultConfig()
	cfg.FlowThresholdKB = tc.thresholdK
	h := &flowHandler{fakeRegistry: newFakeRegistry(time.Second), reports: make(chan FlowReport, 4)}
	port, reg := startTracked(t, NewServer(cfg, h))
	switch {
	case tc.raw:
		dialRTMP(t, port).Close()
	case tc.publish:
		openPublisher(t, port, "flow_pub").Close()
	default:
		s := dialRTMP(t, port)
		s.Setup()
		s.Close()
	}
	if tc.wantReport {
		r := recv(t, h.reports)
		return &r
	}
	waitEnded(t, reg)
	if len(h.reports) == 0 {
		return nil
	}
	r := <-h.reports
	return &r
}

// TestFlowReportThreshold 连接结束时收发的总量达到 general.flowThreshold 才上报流量统计；阈值换算成 32 位字节数为零时每条连接都上报。
func TestFlowReportThreshold(t *testing.T) {
	t.Parallel()
	for _, tc := range flowCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := runFlowCase(t, tc)
			if r == nil {
				return // 期望上报时 runFlowCase 拿不到上报会直接让用例失败，走到这里说明本来就不该上报
			}
			if !tc.wantReport {
				t.Fatalf("不应该上报: %+v", *r)
			}
			if r.IsPlayer != tc.wantPlayer || r.Peer.ID == "" || r.Duration%time.Second != 0 {
				t.Errorf("上报内容不对: %+v", *r)
			}
			if tc.publish && r.Info.Stream != "flow_pub" {
				t.Errorf("推流连接上报的流 = %q", r.Info.Stream)
			}
			if !tc.raw && r.Bytes < handshakeBlock*4 {
				t.Errorf("总字节数 %d 比双向握手还少", r.Bytes)
			}
		})
	}
}

// TestSecureServerOptions RTMPS 的会话类型、协议名和发送超时：发送超时等于 rtmp.keepAliveSecond。
func TestSecureServerOptions(t *testing.T) {
	t.Parallel()
	plain := DefaultConfig()
	if opts := NewServer(plain, newFakeRegistry(time.Second)).TCPOptions(); opts.Kind != SessionKind ||
		opts.SendTimeout != time.Duration(defaultKeepAliveSeconds)*time.Second {
		t.Errorf("RTMP 的服务选项不对: %+v", opts)
	}
	secure := DefaultConfig()
	secure.Secure, secure.KeepAliveSeconds = true, 7
	h := newRecHandler(newRecPublisher(0))
	srv := NewServer(secure, h)
	if opts := srv.TCPOptions(); opts.Kind != SecureSessionKind || opts.SendTimeout != 7*time.Second {
		t.Errorf("RTMPS 的服务选项不对: %+v", opts)
	}
	port := startRTMP(t, srv)
	openPublisher(t, port, "secure")
	if info := recv(t, h.infos); info.Protocol != "rtmps" || info.Schema != "rtmp" {
		t.Errorf("RTMPS 连接的流标识: protocol=%q schema=%q", info.Protocol, info.Schema)
	}
}

// TestSessionStateHelpers 会话内部的小工具：关闭只有第一次生效，没有错误时不触发关闭，有错误时按主动关闭结束，空错误转成空文字。
func TestSessionStateHelpers(t *testing.T) {
	s := &session{}
	s.fail(nil)
	if s.closing {
		t.Fatal("没有错误时不应该关闭")
	}
	first := errors.New("first")
	s.shutdown(endTimeout, first)
	s.shutdown(endPeer, errors.New("second"))
	if !s.closing || s.endKind != endTimeout || !errors.Is(s.endErr, first) {
		t.Errorf("只应该记录第一次关闭: kind=%v err=%v", s.endKind, s.endErr)
	}
	if errText(nil) != "" || errText(first) != "first" {
		t.Error("errText 不对")
	}
	failed := &session{}
	failed.fail(first)
	if !failed.closing || failed.endKind != endShutdown || !errors.Is(failed.endErr, first) {
		t.Errorf("出错时应该按主动关闭结束: kind=%v err=%v", failed.endKind, failed.endErr)
	}
}

// TestManagerUnsignedMillis 用已建立四秒的会话核对冷启动时限，避免靠调度和长时间等待判断溢出。
func TestManagerUnsignedMillis(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		seconds int
		expired bool
	}{
		{-1, false}, {0, true}, {1, true}, {15, false},
		{4294967, false}, {4294968, true},
	} {
		cfg := DefaultConfig()
		cfg.HandshakeSeconds = tc.seconds
		s := session{srv: NewServer(cfg, nil), created: time.Now().Add(-4 * time.Second)}
		s.onManager()
		if s.closing != tc.expired {
			t.Errorf("握手时限 %d 秒，关闭=%t，期望 %t", tc.seconds, s.closing, tc.expired)
		}
	}
}
