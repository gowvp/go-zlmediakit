package proxy

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// playFunc 用函数控制首包和断线的先后顺序，避免通过固定延迟猜测调度。
type playFunc func(context.Context, MediaSink) error

// Run 按测试安排的顺序投递数据，模拟不同协议共用的拉流契约。
func (f playFunc) Run(c context.Context, s MediaSink) error { return f(c, s) }

type testOutput struct {
	src     *media.Source
	packets atomic.Int32
	closed  atomic.Int32
	err     error
}

// SetMetaData 复用写包错误，验证两个入口都能回传媒体层拒绝。
func (o *testOutput) SetMetaData(any) error { return o.err }

// WritePacket 记录实际转发次数，用于区分暂停和正常播放。
func (o *testOutput) WritePacket(uint8, uint32, []byte) error { o.packets.Add(1); return o.err }

// Close 统计释放次数，确保拉流端主动关闭时不会重复回收。
func (o *testOutput) Close() error { o.closed.Add(1); return nil }

// Source 只在收到数据后公开媒体源，模拟真实媒体层的登记时机。
func (o *testOutput) Source() *media.Source {
	if o.packets.Load() > 0 {
		return o.src
	}
	return nil
}

// testOptions 为每个例子分配独立名称，隔离并发场景。
func testOptions() Options {
	return Options{MediaTuple: media.MediaTuple{Vhost: "v", App: "a", Stream: "s"}, URL: "rtsp://localhost/live/x", Timeout: time.Second}
}

// TestManagerCancel 检查握手期间的重复、查询和删除无需等网络返回。
func TestManagerCancel(t *testing.T) {
	started := make(chan struct{})
	out := &testOutput{}
	m := NewManager(func(Options, func()) (Puller, Output, error) {
		return playFunc(func(ctx context.Context, s MediaSink) error { close(started); <-ctx.Done(); return ctx.Err() }), out, nil
	})
	defer m.Close()
	opt := testOptions()
	result := make(chan error, 1)
	go func() { _, err := m.AddStreamProxy(opt, false); result <- err }()
	<-started
	if _, err := m.AddStreamProxy(opt, true); !errors.Is(err, ErrStreamExists) {
		t.Fatal(err)
	}
	if l, err := m.ListStreamProxy(""); err != nil || len(l) != 1 {
		t.Fatal(l, err)
	}
	if !m.DelStreamProxy(opt.ShortURL()) || m.DelStreamProxy(opt.ShortURL()) {
		t.Fatal("删除状态错误")
	}
	if err := <-result; err == nil || out.closed.Load() != 1 {
		t.Fatal(err, out.closed.Load())
	}
}

// TestManagerFailure 连接失败、未登记即断流、超时及写入失败都不能留下成功代理。
func TestManagerFailure(t *testing.T) {
	opt := testOptions()
	opt.Timeout = 20 * time.Millisecond
	for _, play := range []playFunc{
		func(context.Context, MediaSink) error { return io.EOF },
		func(ctx context.Context, s MediaSink) error { <-ctx.Done(); return ctx.Err() },
		func(ctx context.Context, s MediaSink) error { return s.WritePacket(9, 0, nil) },
		func(ctx context.Context, s MediaSink) error { return s.SetMetaData(nil) },
	} {
		out := &testOutput{err: errors.New("写入失败")}
		m := NewManager(func(Options, func()) (Puller, Output, error) { return play, out, nil })
		if _, err := m.AddStreamProxy(opt, false); err == nil {
			t.Fatal("错误的首次成功")
		}
		if _, ok := m.GetProxyInfo(opt.ShortURL()); ok || out.closed.Load() != 1 {
			t.Fatal("失败代理未释放")
		}
		m.Close()
	}
}

// TestManagerRetry 验证断线后销毁旧输出，再次连接使用新的媒体源。
func TestManagerRetry(t *testing.T) {
	opt := testOptions()
	opt.RetryCount = 1
	calls := make(chan *testOutput, 2)
	disconnect := make(chan struct{}, 1)
	m := NewManager(func(Options, func()) (Puller, Output, error) {
		out := &testOutput{src: media.NewSource(media.SchemaRTMP, opt.MediaTuple, true, nil)}
		return playFunc(func(ctx context.Context, s MediaSink) error {
			if err := s.WritePacket(9, 100, []byte{1}); err != nil {
				return err
			}
			calls <- out
			select {
			case <-ctx.Done():
			case <-disconnect:
			}
			return s.Close()
		}), out, nil
	})
	defer m.Close()
	key, err := m.AddStreamProxy(opt, false)
	if err != nil {
		t.Fatal(err)
	}
	first := <-calls
	disconnect <- struct{}{}
	select {
	case second := <-calls:
		if first.closed.Load() != 1 || second == first {
			t.Fatal("旧流未回收")
		}
	case <-time.After(4 * time.Second):
		t.Fatal("没有恢复")
	}
	info, ok := m.GetProxyInfo(key)
	if !ok || info["rePullCount"] != 1 || info["status"] != 0 {
		t.Fatal(info)
	}
}

// testSeek 用通道记录实际发送的位置，防止仅凭控制接口的返回值判成功。
type testSeek struct {
	playFunc
	pos    chan uint32
	paused atomic.Bool
	speed  atomic.Int32
}

// SeekTo 将定位请求送到模拟上游，验证位置单位和透传值。
func (s *testSeek) SeekTo(pos uint32) error { s.pos <- pos; return nil }

// Pause 记录上游的状态，确保命令确实发往拉流器。
func (s *testSeek) Pause(paused bool) error { s.paused.Store(paused); return nil }

// SetSpeed 记录整倍速，测试只使用整数以便并发核对次数。
func (s *testSeek) SetSpeed(speed float64) error { s.speed.Add(int32(speed)); return nil }

// TestManagerControls 并发控制上游，确认不支持暂停的直播源继续输出原始数据。
func TestManagerControls(t *testing.T) {
	opt := testOptions()
	out := &testOutput{src: media.NewSource(media.SchemaRTMP, opt.MediaTuple, true, nil)}
	s := &testSeek{pos: make(chan uint32, 1)}
	p := &stream{opt: opt, src: out.src, puller: s}
	m := NewManager(nil)
	key := opt.ShortURL()
	m.entries[key] = p
	sink := &proxySink{Output: out, p: p, ready: true}
	if err := m.Control(key, new(true), nil, nil); err != nil || !s.paused.Load() {
		t.Fatal("暂停失败", err)
	}
	if err := sink.WritePacket(9, 50, nil); err != nil || out.packets.Load() != 1 {
		t.Fatal("丢弃了上游数据", err)
	}
	if err := m.Control(key, new(false), nil, nil); err != nil || s.paused.Load() {
		t.Fatal("恢复失败", err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := m.Control(key, nil, nil, new(2.0)); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if s.speed.Load() != 16 {
		t.Fatal("上游未收到全部倍速命令")
	}
	if err := m.Control(key, nil, new(uint32(10)), nil); err != nil || <-s.pos != 10 {
		t.Fatal("跳转失败", err)
	}
	if err := m.Control("missing", nil, nil, new(1.0)); !errors.Is(err, ErrProxyNotFound) {
		t.Fatal(err)
	}
}

// TestManagerForce 检查保留失败、列表过滤以及删除与控制的并发边界。
func TestManagerForce(t *testing.T) {
	m := NewManager(func(Options, func()) (Puller, Output, error) { return nil, nil, io.EOF })
	defer m.Close()
	opt := testOptions()
	opt.RetryCount = -1
	key, err := m.AddStreamProxy(opt, true)
	if err != nil {
		t.Fatal(err)
	}
	if l, err := m.ListStreamProxy(key); err != nil || len(l) != 1 || l[0]["status_str"] != "play failed: end of file" {
		t.Fatal(l, err)
	}
	if _, err := m.ListStreamProxy("absent"); err == nil {
		t.Fatal("列表过滤没有报错")
	}
	done := make(chan error, 1)
	go func() { done <- m.Control(key, nil, new(uint32(5)), nil) }()
	if !m.DelStreamProxy(key) {
		t.Fatal("删除失败")
	}
	if err := <-done; err != nil && !errors.Is(err, ErrProxyNotFound) {
		t.Fatal(err)
	}
}

// TestManagerTraffic 用确定的收包长度检查统计起点，并发读取不能重置已有计数。
func TestManagerTraffic(t *testing.T) {
	p := &stream{opt: testOptions()}
	key := p.opt.ShortURL()
	m := &Manager{entries: map[string]*stream{key: p}}
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	conn := TrackPull(&proxySink{p: p}, a)
	done := make(chan error, 1)
	go func() { _, err := b.Write(make([]byte, 64)); done <- err }()
	if _, err := io.ReadFull(conn, make([]byte, 16)); err != nil {
		t.Fatal(err)
	}
	if first, ok := m.GetProxyInfo(key); !ok || first["totalBytes"] != uint64(0) {
		t.Fatal(first)
	}
	var group sync.WaitGroup
	for range 8 {
		group.Go(func() {
			if list, err := m.ListStreamProxy(key); err != nil || len(list) != 1 {
				t.Error(list, err)
			}
		})
	}
	if _, err := io.ReadFull(conn, make([]byte, 48)); err != nil {
		t.Fatal(err)
	}
	group.Wait()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if list, err := m.ListStreamProxy(key); err != nil || len(list) != 1 || list[0]["totalBytes"] != uint64(48) {
		t.Fatal(list, err)
	}
}

// TestManagerUDPPlay 让 ACK 先于媒体到达，验证协商阶段可以查询但不会登记媒体，后续包能接管统计。
func TestManagerUDPPlay(t *testing.T) {
	opt := testOptions()
	opt.RTPType = 1
	out := &testOutput{src: media.NewSource(media.SchemaRTMP, opt.MediaTuple, true, nil)}
	out.src.AddReader()
	defer out.src.RemoveReader()
	send := make(chan struct{})
	written := make(chan error, 1)
	m := NewManager(func(Options, func()) (Puller, Output, error) {
		return udpAfterPlay(send, written), out, nil
	})
	defer m.Close()
	key, err := m.AddStreamProxy(opt, false)
	if err != nil {
		t.Fatal(err)
	}
	info, ok := m.GetProxyInfo(key)
	if !ok || info["status_str"] != "playing" || len(info["tracks"].([]any)) != 1 || out.Source() != nil {
		t.Fatal(info)
	}
	close(send)
	if err := <-written; err != nil {
		t.Fatal(err)
	}
	info, ok = m.GetProxyInfo(key)
	if !ok || info["totalReaderCount"] != 1 || out.Source() == nil {
		t.Fatalf("没有切到媒体源的实际统计 %v", info)
	}
	deleteUDPProxy(t, m, key, out)
}

// deleteUDPProxy 两个调用者同时释放同一条连接，只有一个能真正注销。
func deleteUDPProxy(t *testing.T, m *Manager, key string, out *testOutput) {
	t.Helper()
	removed := make(chan bool, 2)
	for range 2 {
		go func() { removed <- m.DelStreamProxy(key) }()
	}
	if <-removed == <-removed || out.closed.Load() != 1 {
		t.Fatal("并发删除状态错误")
	}
	if _, ok := m.GetProxyInfo(key); ok {
		t.Fatal("删除后仍能查到代理")
	}
}

// udpAfterPlay 通过事件让测试控制第一帧的到达时机，避免假设某个延迟一定能隔开 PLAY 和首包。
func udpAfterPlay(send <-chan struct{}, written chan<- error) playFunc {
	return playFunc(func(ctx context.Context, sink MediaSink) error {
		play, ok := sink.(udpPlayWaiter)
		if !ok {
			return errors.New("不支持协商播放")
		}
		if err := play.AwaitUDPPlay()([]media.TrackInfo{{CodecName: "H264", Ready: true}}); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-send:
			written <- sink.WritePacket(9, 0, nil)
		}
		<-ctx.Done()
		return ctx.Err()
	})
}

// udpPlayWaiter 只让显式 UDP 拉流使用 PLAY 通知，其余拉流器仍通过输出登记通知。
type udpPlayWaiter interface {
	AwaitUDPPlay() func([]media.TrackInfo) error
}

// TestManagerUDPRejected 先送媒体后拒绝 PLAY，不能把抢先收到的数据当成握手成功。
func TestManagerUDPRejected(t *testing.T) {
	opt := testOptions()
	opt.RTPType = 1
	out := &testOutput{src: media.NewSource(media.SchemaRTMP, opt.MediaTuple, true, nil)}
	rejected := errors.New("rtsp play failed:455 Method Not Valid In This State")
	m := NewManager(func(Options, func()) (Puller, Output, error) {
		return playFunc(func(ctx context.Context, sink MediaSink) error {
			waiter, ok := sink.(udpPlayWaiter)
			if !ok {
				return errors.New("不支持协商播放")
			}
			waiter.AwaitUDPPlay()
			if err := sink.WritePacket(9, 0, nil); err != nil {
				return err
			}
			return rejected
		}), out, nil
	})
	defer m.Close()
	if key, err := m.AddStreamProxy(opt, false); key != "" || !errors.Is(err, rejected) {
		t.Fatal(key, err)
	}
	if _, ok := m.GetProxyInfo(opt.ShortURL()); ok || out.closed.Load() != 1 {
		t.Fatal("拒绝播放后有残留")
	}
}
