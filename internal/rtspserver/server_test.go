package rtspserver

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/netx"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
	"github.com/gowvp/go-zlmediakit/internal/rtsp"
)

const (
	// testSDP 只声明一条视频轨道，方便逐字节验证 RTP 转发。
	testSDP = "v=0\r\ns=Live\r\nt=0 0\r\nm=video 0 RTP/AVP 96\r\na=rtpmap:96 H264/90000\r\na=control:trackID=0\r\n"
	// testWait 限制读包和等注销的时长。
	testWait = 3 * time.Second
)

// startServer 运行真实 TCP 会话，让并发检查覆盖监听、注册、订阅和断开。
// 这类用例只关心转发内容和生命周期，所以打开 rtsp.lowLatency，让每个包立即发出，不被合并写缓冲留住。
func startServer(t *testing.T, groups *Multicast) (string, *media.Registry) {
	t.Helper()
	return startServerMerge(t, groups, func() MergeConfig { return MergeConfig{LowLatency: true} })
}

// startServerMerge 和 startServer 相同，但由调用方决定合并写配置；传 nil 表示官方默认值。
func startServerMerge(t *testing.T, groups *Multicast, merge func() MergeConfig) (string, *media.Registry) {
	t.Helper()
	reg := media.NewRegistry(nil)
	reg.Traffic.Enable()
	srv := NewServer(ServerConfig{Multicast: groups, Media: reg, MaxRTPSize: 10, Transport: -1, Merge: merge})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tcp := netx.NewTCPServer(netx.NewRegistry(), srv.TCPOptions(), srv.Serve)
	done := make(chan error, 1)
	go func() { done <- tcp.Serve(ln) }()
	t.Cleanup(func() {
		_ = ln.Close() // 尽力清理：测试可能在接受连接前退出
		if err := tcp.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			t.Error(err)
		}
		if err := <-done; err != nil && !errors.Is(err, net.ErrClosed) {
			t.Error(err)
		}
	})
	return ln.Addr().String(), reg
}

// 允许超长：同一条发布连接依次覆盖重复发布、双读者和断流回收。
// TestLivePacketAndCleanup 在两名读者和重复推流者同时存在时检查包内容及断流回收。
func TestLivePacketAndCleanup(t *testing.T) {
	addr, reg := startServer(t, nil)
	url := "rtsp://" + addr + "/live/test"
	pub, err := rtspwire.NewPublisher(addr, url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = pub.Close() // 尽力清理：异常退出关闭推流端
	}()
	if !pub.Announce(testSDP) || pub.SetupAll(testSDP) != 1 || !pub.Record() {
		t.Fatal(pub.Steps)
	}
	duplicate, err := rtspwire.NewPublisher(addr, url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = duplicate.Close() // 尽力清理：关闭被拒绝的连接
	}()
	if duplicate.Announce(testSDP) || duplicate.Steps[0].Status != 406 {
		t.Fatal(duplicate.Steps)
	}
	a, b := subscribe(t, addr, url), subscribe(t, addr, url)
	beforeTraffic := reg.Traffic.Snapshot().Data[0]
	data := []byte{0x80, 0xe0, 0, 1, 0, 0, 0, 7, 1, 2, 3, 4, 0x65, 1, 2}
	if err := pub.SendInterleaved(0, data); err != nil {
		t.Fatal(err)
	}
	for _, p := range []*rtspwire.Player{a, b} {
		for _, pt := range []byte{rtp.RTCPTypeSR, rtp.RTCPTypeSDES} {
			frame, err := p.ReadFrame(testWait)
			if err != nil || frame.Channel != 1 || len(frame.Data) < 8 || frame.Data[1] != pt || !bytes.Equal(frame.Data[4:8], data[8:12]) {
				t.Fatalf("RTCP 类型 %d，收到 %+v，错误 %v", pt, frame, err)
			}
		}
		f, err := p.ReadFrame(testWait)
		if err != nil || f.Channel != 0 || !bytes.Equal(f.Data, data) {
			t.Fatalf("RTP %x %v", f.Data, err)
		}
	}
	afterTraffic := reg.Traffic.Snapshot().Data[0]
	if afterTraffic.InboundBytes-beforeTraffic.InboundBytes != uint64(len(data)+4) || afterTraffic.OutboundBytes-beforeTraffic.OutboundBytes < uint64(2*(len(data)+4)) {
		t.Fatalf("directional RTSP traffic before=%+v after=%+v", beforeTraffic, afterTraffic)
	}
	if err := pub.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ReadFrame(testWait); !errors.Is(err, io.EOF) {
		t.Fatalf("流结束后仍有媒体或本端先关闭 %v", err)
	}
	if reg.Find(media.SchemaRTSP, "", "live", "test") != nil {
		t.Fatal("发布者已断开，流仍在注册表中")
	}
}

// subscribe 独立完成播放握手，两个读者互不复用会话。
func subscribe(t *testing.T, addr, url string) *rtspwire.Player {
	t.Helper()
	p, err := rtspwire.NewPlayer(addr, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = p.Close() // 尽力清理：释放读者连接
	})
	sdp, base, err := p.Describe()
	if err != nil || sdp == "" {
		t.Fatalf("DESCRIBE %v %q", err, sdp)
	}
	if _, err := p.Setup(base+"trackID=0", 0); err != nil {
		t.Fatal(err)
	}
	if err := p.Play(url); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestRtspServer_OptionsSecure 确认 TLS 会话在管理接口使用正确的分类。
func TestRtspServer_OptionsSecure(t *testing.T) {
	if opt := NewServer(ServerConfig{Secure: true}).TCPOptions(); opt.Kind != SecureSessionKind {
		t.Fatal(opt.Kind)
	}
}

// rtpBytes 造一个带序号和时间戳的最小 H264 RTP 包（单个 IDR 之外的 NAL，不触发关键帧）。
func rtpBytes(seq uint16, stamp uint32) []byte {
	data := []byte{0x80, 0x60, 0, 0, 0, 0, 0, 0, 1, 2, 3, 4, 0x41, 1, 2}
	binary.BigEndian.PutUint16(data[2:], seq)
	binary.BigEndian.PutUint32(data[4:], stamp)
	return data
}

// TestMergedPlayback 用默认配置（mergeWriteMS=0、rtsp.lowLatency=0）走真实推流和播放：
// 同一时间戳的包要等下一个时间戳的包到来才一起发出，推流结束时交出最后一组，和官方版合并写的出包时机一致。
func TestMergedPlayback(t *testing.T) {
	addr, reg := startServerMerge(t, nil, nil)
	url := "rtsp://" + addr + "/live/merge"
	pub, err := rtspwire.NewPublisher(addr, url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = pub.Close() // 尽力清理：结束推流
	}()
	if !pub.Announce(testSDP) || pub.SetupAll(testSDP) != 1 || !pub.Record() {
		t.Fatal(pub.Steps)
	}
	if reg.Find(media.SchemaRTSP, "__defaultVhost__", "live", "merge") == nil {
		t.Fatal("推流未登记")
	}
	player := subscribe(t, addr, url)
	verifyMergedPlayback(t, pub, player)
}

// verifyMergedPlayback 对同一条订阅连接检查提前发送、批内顺序和断流尾包。
func verifyMergedPlayback(t *testing.T, pub *rtspwire.Publisher, player *rtspwire.Player) {
	for seq, stamp := range []uint32{9000, 9000} {
		if err := pub.SendInterleaved(0, rtpBytes(uint16(seq), stamp)); err != nil {
			t.Fatal(err)
		}
	}
	if f, err := player.ReadFrame(300 * time.Millisecond); err == nil {
		t.Fatalf("同一时间戳的包被提前发出 %x", f.Data)
	}
	if err := pub.SendInterleaved(0, rtpBytes(2, 18000)); err != nil {
		t.Fatal(err)
	}
	for _, want := range []uint16{0, 1} {
		f := readMedia(t, player)
		if binary.BigEndian.Uint16(f.Data[2:]) != want {
			t.Fatalf("发出顺序不对，期望序号 %d 实际 %x", want, f.Data)
		}
	}
	if f, err := player.ReadFrame(300 * time.Millisecond); err == nil {
		t.Fatalf("最后一组被提前发出 %x", f.Data)
	}
	if err := pub.Close(); err != nil {
		t.Fatal(err)
	}
	if f := readMedia(t, player); binary.BigEndian.Uint16(f.Data[2:]) != 2 {
		t.Fatalf("推流结束时没有交出最后一组 %x", f.Data)
	}
}

// readMedia 读到下一个 RTP 媒体帧（通道 0），跳过 RTCP 报告。
func readMedia(t *testing.T, p *rtspwire.Player) rtspwire.RTPFrame {
	t.Helper()
	for {
		f, err := p.ReadFrame(testWait)
		if err != nil {
			t.Fatal(err)
		}
		if f.Channel == 0 {
			return f
		}
	}
}

// batchSink 只统计实际连接写入次数和原始字节，避免把 TCP 拆包结果误当成系统调用次数。
type batchSink struct {
	net.Conn
	writes int
	data   []byte
}

// SetWriteDeadline 接受 netx 设置的截止时间，内存接收端不会阻塞。
func (b *batchSink) SetWriteDeadline(time.Time) error { return nil }

// Write 保存一次交织写，检查发送端是否只调用一次连接写入。
func (b *batchSink) Write(p []byte) (int, error) {
	b.writes++
	b.data = append(b.data, p...)
	return len(p), nil
}

// TestBatchWrites 验证同批的三条 RTP 只写一次，交织头和载荷仍按原顺序保留。
func TestBatchWrites(t *testing.T) {
	dst := &batchSink{}
	tr := &transport{desc: rtsp.ParseSDP(testSDP).AvailableTracks()[0], ready: true}
	s := &session{conn: &netx.Conn{Conn: dst}, tracks: []*transport{tr}}
	var packets []*rtp.Packet
	var want []byte
	for seq := range 3 {
		raw := rtpBytes(uint16(seq), 9000)
		b := append([]byte{'$', 0, 0, byte(len(raw))}, raw...)
		packets = append(packets, &rtp.Packet{Type: media.TrackVideo, Data: b})
		want = append(want, b...)
	}
	if err := s.sendBatch(packets); err != nil {
		t.Fatal(err)
	}
	if dst.writes != 1 || !bytes.Equal(want, dst.data) {
		t.Fatalf("写入次数 %d，内容 %x", dst.writes, dst.data)
	}
	t.Logf("RTP 包数 %d，TCP Write %d 次，交织字节 %d", len(packets), dst.writes, len(dst.data))
}

// TestBatchGatherTCP 验证裸 TCP 聚集写时首包前的 RTCP SR/CNAME、媒体顺序、流量和共享负载均不变。
// 允许超长：真实TCP聚集写的建立、发送、读取及清理需同一场景。
func TestBatchGatherTCP(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tr := &transport{desc: rtsp.ParseSDP(testSDP).AvailableTracks()[0], ready: true}
	tr.reports.send = rtp.NewSendContext(nil)
	var packets []*rtp.Packet
	var want [][]byte
	for seq := range 3 {
		raw := rtpBytes(uint16(seq), 9000)
		b := append([]byte{'$', 0, 0, byte(len(raw))}, raw...)
		want = append(want, bytes.Clone(b))
		packets = append(packets, &rtp.Packet{Type: media.TrackVideo, Data: b})
	}
	type outcome struct {
		total uint64
		err   error
	}
	sent := make(chan outcome, 1)
	tcp := netx.NewTCPServer(netx.NewRegistry(), netx.TCPOptions{}, func(c *netx.Conn) {
		s := &session{conn: c, tracks: []*transport{tr}}
		err := s.sendBatch(packets)
		sent <- outcome{s.total.Load(), err}
	})
	done := make(chan error, 1)
	go func() { done <- tcp.Serve(ln) }()
	t.Cleanup(func() {
		_ = ln.Close()  // 尽力清理：关闭测试连接，可能已经关闭
		_ = tcp.Close() // 尽力清理：关闭测试连接，可能已经关闭
		<-done
	})
	c, err := net.DialTimeout("tcp", ln.Addr().String(), testWait)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.SetReadDeadline(time.Now().Add(testWait)); err != nil {
		t.Fatal(err)
	}
	var total uint64
	for i, channel := range []byte{1, 1, 0, 0, 0} {
		var header [4]byte
		if _, err := io.ReadFull(c, header[:]); err != nil {
			t.Fatal(err)
		}
		if header[0] != '$' || header[1] != channel {
			t.Fatalf("交织顺序 %d: %x", i, header)
		}
		payload := make([]byte, int(binary.BigEndian.Uint16(header[2:])))
		if _, err := io.ReadFull(c, payload); err != nil {
			t.Fatal(err)
		}
		total += uint64(4 + len(payload))
		switch i {
		case 0, 1:
			if len(payload) < 2 || payload[1] != []byte{200, 202}[i] {
				t.Fatalf("RTCP顺序 %d: %x", i, payload)
			}
		default:
			if !bytes.Equal(append(header[:], payload...), want[i-2]) {
				t.Fatalf("RTP内容改变: %d", i)
			}
		}
	}
	result := <-sent
	if result.err != nil || result.total != total {
		t.Fatalf("写入结果 %+v; expected bytes %d", result, total)
	}
	for i, p := range packets {
		if !bytes.Equal(p.Data, want[i]) {
			t.Fatalf("共享负载被修改: %d", i)
		}
	}
}
