package rtpserver

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/mpegts"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
	"github.com/gowvp/go-zlmediakit/internal/rtpserver/rtptest"
)

// testTuple 是测试用的流标识。
var testTuple = media.MediaTuple{Vhost: media.DefaultVhost, App: "rtp", Stream: "live"}

// fakeClock 是可以手动拨动的时钟，超时类测试靠它加速时间。
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

// now 返回当前假时间。
func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

// advance 拨快假时间。
func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// feed 把一批 RTP 包依次输入进程，返回遇到的第一个错误。
func feed(p *Process, udp bool, pkts [][]byte) error {
	for _, pk := range pkts {
		if err := p.InputRTP(udp, testSock, pk); err != nil {
			return err
		}
	}
	return nil
}

// schemasOf 返回注册表里这路流已经登记的协议名，排序后便于比较。
func schemasOf(env *Env) []string {
	var out []string
	for _, s := range env.Registry.List("", media.DefaultVhost, "rtp", "live") {
		out = append(out, s.Schema())
	}
	slices.Sort(out)
	return out
}

// TestProcessPublishAndRegister 正常路径：首包触发 on_publish，放行后轨道就绪，按开启的协议登记流，来源是 RTP 推流。
func TestProcessPublishAndRegister(t *testing.T) {
	h := &fakeHooks{}
	env := newTestEnv(t, h, nil)
	p := newProcess(env, testTuple, TrackAll)
	defer p.Close()
	if err := feed(p, true, psPackets(t, 0x1234, 30)); err != nil {
		t.Fatal(err)
	}
	want := []string{"fmp4", "hls", "rtmp", "rtsp", "ts"}
	eventually(t, "流登记", func() bool { return slices.Equal(schemasOf(env), want) })
	h.mu.Lock()
	n := len(h.publishes)
	info := h.publishes[0]
	h.mu.Unlock()
	if n != 1 || info.Schema != "rtp" || info.Stream != "live" || info.Protocol != "" {
		t.Fatalf("on_publish 应只发一次，schema=rtp，protocol 为空：%d %+v", n, info)
	}
	src := env.Registry.Find("rtmp", media.DefaultVhost, "rtp", "live")
	if src.OriginType() != media.OriginRTPPush || src.OriginURL() != "rtp://__defaultVhost__/rtp/live" {
		t.Fatalf("来源信息不对：%v %q", src.OriginType(), src.OriginURL())
	}
	if sock := src.OriginSock(); sock == nil || sock.PeerIP != "10.0.0.2" || sock.Identifier != "live" {
		t.Fatalf("来源连接信息不对：%+v", sock)
	}
	tracks := src.Tracks(true)
	if len(tracks) != 2 || tracks[0].Codec() != media.CodecAAC || tracks[1].Codec() != media.CodecH264 {
		t.Fatalf("应有静音 AAC 加 H264，补的静音音频最后加入所以排在前面（protocol.add_mute_audio 默认开）：%v", tracks)
	}
}

// TestProcessAuthRejected 鉴权拒绝：之后每个包都返回拒绝原因，流不登记；重复输入结果不变。
func TestProcessAuthRejected(t *testing.T) {
	env := newTestEnv(t, &fakeHooks{rejectWith: "not allowed"}, nil)
	p := newProcess(env, testTuple, TrackAll)
	defer p.Close()
	pkts := psPackets(t, 1, 5)
	if err := p.InputRTP(true, testSock, pkts[0]); err != nil { // 第一个包触发鉴权，是否报错取决于鉴权协程的速度，不作断言
		t.Logf("第一个包返回：%v", err)
	}
	eventually(t, "拒绝生效", func() bool { return p.InputRTP(true, testSock, pkts[1]) != nil })
	for range 3 {
		if err := p.InputRTP(true, testSock, pkts[2]); err == nil || err.Error() != "not allowed" {
			t.Fatalf("应返回拒绝原因：%v", err)
		}
	}
	if len(schemasOf(env)) != 0 {
		t.Fatal("被拒绝的流不应登记")
	}
}

// TestProcessSlowAuthCachesFrames 鉴权没返回前帧先缓存，放行后补发，流照常登记。
func TestProcessSlowAuthCachesFrames(t *testing.T) {
	h := &fakeHooks{delay: make(chan struct{})}
	env := newTestEnv(t, h, nil)
	p := newProcess(env, testTuple, TrackAll)
	defer p.Close()
	if err := feed(p, false, psPackets(t, 7, 30)); err != nil {
		t.Fatal(err)
	}
	if len(schemasOf(env)) != 0 {
		t.Fatal("鉴权未返回前不能登记")
	}
	close(h.delay)
	eventually(t, "补发后登记", func() bool { return len(schemasOf(env)) == 5 })
}

// TestProcessCacheTooLong 鉴权超过 10 秒还没回来，之后的帧被丢弃而不是无限缓存。
func TestProcessCacheTooLong(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1700000000, 0)}
	h := &fakeHooks{delay: make(chan struct{})}
	env := newTestEnv(t, h, nil)
	env.Clock = clk.now
	p := newProcess(env, testTuple, TrackAll)
	defer p.Close()
	defer close(h.delay)
	pkts := psPackets(t, 7, 30)
	if err := feed(p, true, pkts[:3]); err != nil {
		t.Fatal(err)
	}
	clk.advance(maxCachedFrame + time.Second)
	p.mu.Lock()
	before := len(p.cached)
	p.mu.Unlock()
	if ok := p.InputFrame(media.Frame{Codec: media.CodecH264, Data: []byte{0, 0, 0, 1, 0x65, 1}, Prefix: 4}); ok {
		t.Fatal("超过 10 秒的帧应被丢弃")
	}
	p.mu.Lock()
	after := len(p.cached)
	p.mu.Unlock()
	if before != after {
		t.Fatal("丢弃的帧不能进缓存")
	}
}

// TestProcessTimeoutAndPause 超过 rtp_proxy.timeoutSec 没有帧就通知移除；暂停后不超时，恢复后重新计时。
func TestProcessTimeoutAndPause(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1700000000, 0)}
	env := newTestEnv(t, nil, nil)
	env.Clock = clk.now
	p := newProcess(env, testTuple, TrackAll)
	defer p.Close()
	var detached atomic.Value
	p.SetOnDetach(func(err error) { detached.Store(err) })
	p.PauseTimeout(true, 0)
	clk.advance(60 * time.Second)
	if !p.alive() || detached.Load() != nil {
		t.Fatal("暂停期间不应超时")
	}
	p.PauseTimeout(false, 0)
	clk.advance(16 * time.Second)
	eventually(t, "超时通知", func() bool {
		err, _ := detached.Load().(error)
		return errors.Is(err, ErrTimeout)
	})
}

// TestProcessPauseExpires 暂停最多持续指定秒数，之后恢复检测。
func TestProcessPauseExpires(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1700000000, 0)}
	env := newTestEnv(t, nil, nil)
	env.Clock = clk.now
	p := newProcess(env, testTuple, TrackAll)
	defer p.Close()
	p.PauseTimeout(true, 30)
	clk.advance(29 * time.Second)
	if !p.alive() {
		t.Fatal("暂停期内应算活着")
	}
	clk.advance(2 * time.Second)
	if p.alive() {
		t.Fatal("暂停期过后超过 15 秒没有帧应判超时")
	}
}

// TestProcessNotRTP 不是 RTP 的数据丢弃并返回 errNotRTP，不影响后续。
func TestProcessNotRTP(t *testing.T) {
	env := newTestEnv(t, nil, nil)
	p := newProcess(env, testTuple, TrackAll)
	defer p.Close()
	for _, bad := range [][]byte{nil, {0x80}, {0x40, 96, 0, 0}, {0x80, 72, 0, 0}} {
		if err := p.InputRTP(true, testSock, bad); !errors.Is(err, errNotRTP) {
			t.Fatalf("%v 应判为非 RTP：%v", bad, err)
		}
	}
}

// TestProcessBadRTP 报文本身非法（比头部还短）时返回 ErrBadRTP。
func TestProcessBadRTP(t *testing.T) {
	env := newTestEnv(t, nil, nil)
	p := newProcess(env, testTuple, TrackAll)
	defer p.Close()
	if err := p.InputRTP(true, testSock, []byte{0x80, 96, 0, 1, 0, 0}); !errors.Is(err, rtp.ErrBadRTP) {
		t.Fatalf("应返回 ErrBadRTP：%v", err)
	}
}

// TestProcessDirectPayloadIgnored 直接承载编码的负载类型（h264_pt 等）当前不接收，不产生轨道也不报错。
func TestProcessDirectPayloadIgnored(t *testing.T) {
	env := newTestEnv(t, nil, nil)
	p := newProcess(env, testTuple, TrackAll)
	defer p.Close()
	pk, err := rtptest.PSRTP(h264Units(t)[:3], rtptest.Options{SSRC: 1, PT: 98})
	if err != nil {
		t.Fatal(err)
	}
	if err := feed(p, true, pk); err != nil {
		t.Fatal(err)
	}
	if len(schemasOf(env)) != 0 {
		t.Fatal("不应登记流")
	}
}

// TestProcessTSPayload TS 负载（pt 33，按 188 字节对齐）：判定为 TS，解出 H264 视频后登记流。
// 允许超长：同一真实TS封装和RTP输入用于验证多协议登记、音轨顺序及PS冷回放互斥。
func TestProcessTSPayload(t *testing.T) {
	var ts []byte
	w, err := mpegts.NewH264Writer(writerFunc(func(b []byte) { ts = append(ts, b...) }))
	if err != nil {
		t.Fatal(err)
	}
	for i, u := range h264Units(t)[:30] {
		var nals [][]byte
		for _, n := range splitAnnexB(u) {
			nals = append(nals, n)
		}
		if err := w.WriteH264(int64(90000+i*6000), int64(90000+i*6000), nals); err != nil {
			t.Fatal(err)
		}
	}
	env := newTestEnv(t, nil, nil)
	p := newProcess(env, testTuple, TrackAll)
	defer p.Close()
	const per = 7 * 188
	seq := uint16(1)
	for off := 0; off+188 <= len(ts); off += per {
		end := min(off+per, len(ts))
		stamp := uint32(off/per) * 3600
		pk := make([]byte, 12, 12+per)
		pk[0], pk[1] = 0x80, ptMPEGTS|0x80
		pk[2], pk[3] = byte(seq>>8), byte(seq)
		pk[4], pk[5], pk[6], pk[7] = byte(stamp>>24), byte(stamp>>16), byte(stamp>>8), byte(stamp)
		pk[11] = 9
		pk = append(pk, ts[off:end]...)
		seq++
		if err := p.InputRTP(true, testSock, pk); err != nil {
			t.Fatal(err)
		}
	}
	eventually(t, "TS 流登记", func() bool { return len(schemasOf(env)) == 5 })
	if o := (&origin{p: p}); o.SupportsPSColdReplay() || o.CanReplayPSHistory() {
		t.Fatal("TS 来源不得使用 PS 冷回放")
	}
	if tr := env.Registry.Find("rtmp", media.DefaultVhost, "rtp", "live").Tracks(true); len(tr) != 2 || tr[0].Codec() != media.CodecAAC || tr[1].Codec() != media.CodecH264 {
		t.Fatalf("TS 路径应有静音音频加 H264，补的静音音频排在前面：%v", tr)
	}
}

// writerFunc 把函数适配成 io.Writer。
type writerFunc func([]byte)

// Write 实现 io.Writer。
func (f writerFunc) Write(b []byte) (int, error) { f(b); return len(b), nil }

// splitAnnexB 把一个接入单元拆成不带起始码的 NAL。
func splitAnnexB(u []byte) [][]byte {
	var out [][]byte
	start := -1
	for i := 0; i+2 < len(u); i++ {
		if u[i] == 0 && u[i+1] == 0 && u[i+2] == 1 {
			if start >= 0 {
				out = append(out, trimZeros(u[start:i]))
			}
			start = i + 3
			i += 2
		}
	}
	return append(out, trimZeros(u[start:]))
}

// trimZeros 去掉 NAL 末尾属于下一个四字节起始码的 0。
func trimZeros(b []byte) []byte {
	for len(b) > 1 && b[len(b)-1] == 0 {
		b = b[:len(b)-1]
	}
	return b
}

// TestProcessDumpFiles rtp_proxy.dumpDir 非空时写出 .rtp、.video、.mpeg 三个文件。
func TestProcessDumpFiles(t *testing.T) {
	dir := t.TempDir()
	env := newTestEnv(t, nil, map[string]string{"rtp_proxy.dumpDir": dir})
	p := newProcess(env, testTuple, TrackAll)
	if err := feed(p, true, psPackets(t, 3, 30)); err != nil {
		t.Fatal(err)
	}
	eventually(t, "登记", func() bool { return len(schemasOf(env)) == 5 })
	p.Close()
	for _, ext := range []string{".rtp", ".video", ".mpeg"} {
		st, err := os.Stat(filepath.Join(dir, "live"+ext))
		if err != nil || st.Size() == 0 {
			t.Fatalf("%s 文件应存在且非空：%v", ext, err)
		}
	}
}

// TestProcessCloseUnregistersAndReports 关闭时注销流；流量达到阈值时发流量统计，只发一次。
func TestProcessCloseUnregistersAndReports(t *testing.T) {
	h := &fakeHooks{flowOver: true}
	env := newTestEnv(t, h, nil)
	p := newProcess(env, testTuple, TrackAll)
	if err := feed(p, true, psPackets(t, 3, 30)); err != nil {
		t.Fatal(err)
	}
	eventually(t, "登记", func() bool { return len(schemasOf(env)) == 5 })
	p.Close()
	p.Close()
	if len(schemasOf(env)) != 0 {
		t.Fatal("关闭后应注销")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.flows) != 1 || h.flows[0] == 0 {
		t.Fatalf("应上报一次流量：%v", h.flows)
	}
}

// TestProcessRTCP 收到 RTP 后能生成 RR；丢包率在没有统计区间时是 -1。
func TestProcessRTCP(t *testing.T) {
	env := newTestEnv(t, nil, nil)
	p := newProcess(env, testTuple, TrackAll)
	defer p.Close()
	// 官方的期望包数公式在没有任何包时也等于 1（收到 0 个），所以第一次是 100%；统计区间用完后再问才是 -1。
	if first, second := p.LossRate(), p.LossRate(); first != 100 || second != -1 {
		t.Fatalf("丢包率应依次为 100 和 -1：%v %v", first, second)
	}
	pkts := psPackets(t, 9, 3)
	if err := feed(p, true, pkts); err != nil {
		t.Fatal(err)
	}
	rr := p.RTCPReceiverReport(10, 9)
	if len(rr) < 8 || rr[1] != 201 {
		t.Fatalf("应生成 RR 包（类型 201）：%v", rr)
	}
	p.OnRTCP(rr) // 自己生成的包也要能被解析，不 panic
	if p.SockInfo() == nil || p.SockInfo().PeerIP != "10.0.0.2" {
		t.Fatal("应记录对端地址")
	}
}

// TestProcessNoneReaderClose 无人观看且 Hook 要求关闭时，通知上层移除。
func TestProcessNoneReaderClose(t *testing.T) {
	h := &fakeHooks{closeOnNone: true}
	env := newTestEnv(t, h, map[string]string{"general.streamNoneReaderDelayMS": "50"})
	p := newProcess(env, testTuple, TrackAll)
	defer p.Close()
	var got atomic.Value
	p.SetOnDetach(func(err error) { got.Store(err) })
	if err := feed(p, true, psPackets(t, 3, 30)); err != nil {
		t.Fatal(err)
	}
	eventually(t, "登记", func() bool { return len(schemasOf(env)) == 5 })
	if src := env.Registry.Find("rtmp", media.DefaultVhost, "rtp", "live"); src != nil {
		if sock := src.OriginSock(); sock == nil {
			t.Fatal("来源应有连接信息")
		}
	}
	p.mu.Lock()
	m := p.muxer
	p.mu.Unlock()
	m.OnReaderChanged(nil, 0)
	eventually(t, "无人观看关闭", func() bool { err, _ := got.Load().(error); return errors.Is(err, ErrShutdown) })
}
