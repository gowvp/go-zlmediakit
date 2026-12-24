package rtmpmedia

import (
	"sync/atomic"
	"testing"
	"time"

	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
	"github.com/gowvp/go-zlmediakit/internal/ring"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// 测试用的载荷：首字节 0x17 是 AVC 关键帧，0x27 是 AVC 非关键帧，0xaf 是 AAC 音频。
var (
	keyPayload   = []byte{0x17, 0x01}
	interPayload = []byte{0x27, 0x01}
	audioPayload = []byte{0xaf, 0x01}
)

// vpkt 构造一个视频包，key 决定是否是关键帧。
func vpkt(stamp uint32, key bool) *rtmp.Packet {
	p := interPayload
	if key {
		p = keyPayload
	}
	return &rtmp.Packet{Type: rtmp.TypeVideo, Timestamp: stamp, Payload: p}
}

// apkt 构造一个音频包。
func apkt(stamp uint32) *rtmp.Packet {
	return &rtmp.Packet{Type: rtmp.TypeAudio, Timestamp: stamp, Payload: audioPayload}
}

// feedFlush 输入一个包并返回这次刷出的包；顺带确认没有刷出任何包时也不会带 key_pos。
func feedFlush(t *testing.T, c *rtmpPacketCache, pkt *rtmp.Packet, mergeMS int) []*rtmp.Packet {
	t.Helper()
	f, k := c.inputPacket(pkt, mergeMS)
	if f == nil && k {
		t.Fatal("没有刷出包时不应带 key_pos")
	}
	return f
}

// TestRtmpPacketCache_immediate 验证 mergeWriteMS=0 时每包独立刷出且关键帧带 key_pos。
func TestRtmpPacketCache_immediate(t *testing.T) {
	var c rtmpPacketCache
	f, k := c.inputPacket(vpkt(0, true), 0)
	if len(f) != 1 || !k {
		t.Fatalf("关键帧应单包 flush 且 key_pos=true")
	}
	f, k = c.inputPacket(apkt(23), 0)
	if len(f) != 1 || k {
		t.Fatalf("音频应单包 flush 且 key_pos=false")
	}
}

// TestRtmpPacketCache_negative 负数和 0 一样按关闭合并写处理。
func TestRtmpPacketCache_negative(t *testing.T) {
	var c rtmpPacketCache
	if f := feedFlush(t, &c, vpkt(10, false), -5); len(f) != 1 {
		t.Fatalf("负数应即时刷出，得到 %d 包", len(f))
	}
}

// TestRtmpPacketCache_window 时间戳增量超过窗口才刷出旧缓存，等于窗口不刷；刷出的是触发前的缓存，新包留在新缓存里。
func TestRtmpPacketCache_window(t *testing.T) {
	var c rtmpPacketCache
	if f := feedFlush(t, &c, vpkt(0, true), 100); f != nil {
		t.Fatal("首个关键帧到来时缓存为空，不应有输出")
	}
	for _, s := range []uint32{20, 40, 60, 80, 100} {
		if f := feedFlush(t, &c, vpkt(s, false), 100); f != nil {
			t.Fatalf("时间戳 %d 不超过窗口，不应刷出", s)
		}
	}
	f, k := c.inputPacket(vpkt(101, false), 100)
	if len(f) != 6 || !k {
		t.Fatalf("超过窗口应刷出 6 包且带 key_pos，得到 %d 包 key=%v", len(f), k)
	}
	if f := feedFlush(t, &c, vpkt(150, false), 100); f != nil {
		t.Fatal("新窗口以 101 为起点，150 不应刷出")
	}
}

// TestRtmpPacketCache_key 视频关键帧一律先刷出旧缓存，新缓存以关键帧开头。
func TestRtmpPacketCache_key(t *testing.T) {
	var c rtmpPacketCache
	c.inputPacket(vpkt(0, false), 1000)
	c.inputPacket(apkt(5), 1000)
	f, k := c.inputPacket(vpkt(10, true), 1000)
	if len(f) != 2 || k {
		t.Fatalf("关键帧应刷出之前的 2 包且不带 key_pos，得到 %d 包 key=%v", len(f), k)
	}
	f, k = c.flush()
	if len(f) != 1 || !k || f[0].Timestamp != 10 {
		t.Fatalf("缓存应只剩关键帧并带 key_pos，得到 %d 包 key=%v", len(f), k)
	}
}

// TestRtmpPacketCache_rollback 时间戳比上次刷出时回退超过 500 ms 视为 seek，立即刷出；不超过则不刷。
func TestRtmpPacketCache_rollback(t *testing.T) {
	var c rtmpPacketCache
	c.inputPacket(vpkt(10000, true), 100000)
	if f := feedFlush(t, &c, vpkt(9501, false), 100000); f != nil {
		t.Fatal("回退不超过 500 ms 不应刷出")
	}
	if f := feedFlush(t, &c, vpkt(9499, false), 100000); len(f) != 2 {
		t.Fatalf("回退超过 500 ms 应刷出 2 包，得到 %d", len(f))
	}
}

// TestRtmpPacketCache_rollbackBoundary 回退恰好 500 ms 不算 seek，不刷出；差 501 ms 才刷出。
func TestRtmpPacketCache_rollbackBoundary(t *testing.T) {
	var c rtmpPacketCache
	c.inputPacket(vpkt(10000, true), 100000)
	if f := feedFlush(t, &c, vpkt(9500, false), 100000); f != nil {
		t.Fatal("回退恰好 500 ms 不应刷出")
	}
	if f := feedFlush(t, &c, vpkt(9499, false), 100000); len(f) != 2 {
		t.Fatalf("回退 501 ms 应刷出 2 包，得到 %d", len(f))
	}
}

// TestRtmpPacketCache_limit 缓存达到 1024 包就刷出，防止异常时间戳撑爆内存。
func TestRtmpPacketCache_limit(t *testing.T) {
	var c rtmpPacketCache
	for range 1024 {
		if f := feedFlush(t, &c, apkt(0), 100); f != nil {
			t.Fatal("未满 1024 包不应刷出")
		}
	}
	if f := feedFlush(t, &c, apkt(0), 100); len(f) != 1024 {
		t.Fatalf("第 1025 包到来时应刷出 1024 包，得到 %d", len(f))
	}
}

// TestRtmpPacketCache_streams 音频和视频各自记录上次刷出的时间戳，互不影响。
func TestRtmpPacketCache_streams(t *testing.T) {
	var c rtmpPacketCache
	c.inputPacket(vpkt(0, true), 100)
	c.inputPacket(apkt(0), 100)
	if f := feedFlush(t, &c, apkt(90), 100); f != nil {
		t.Fatal("音频 90 未超过窗口")
	}
	if f := feedFlush(t, &c, vpkt(150, false), 100); len(f) != 3 {
		t.Fatalf("视频 150 超过窗口应刷出此前 3 包，得到 %d", len(f))
	}
	if f := feedFlush(t, &c, apkt(120), 100); len(f) != 1 {
		t.Fatalf("音频上次刷出时间戳仍是 0，120 超过窗口应刷出，得到 %d", len(f))
	}
}

// TestRtmpPacketCache_wrap 时间戳按 32 位回绕后属于大幅回退，立即刷出。
func TestRtmpPacketCache_wrap(t *testing.T) {
	var c rtmpPacketCache
	c.inputPacket(apkt(0xfffffff0), 100)
	if f := feedFlush(t, &c, apkt(5), 100); len(f) != 1 {
		t.Fatalf("回绕应刷出，得到 %d", len(f))
	}
}

// TestRtmpPacketCache_reload 运行中把合并窗口从 0 改成正数、再改回 0，下一个包立即按新值生效。
func TestRtmpPacketCache_reload(t *testing.T) {
	var c rtmpPacketCache
	if f := feedFlush(t, &c, apkt(0), 0); len(f) != 1 {
		t.Fatal("0 应即时刷出")
	}
	if f := feedFlush(t, &c, apkt(10), 400); f != nil {
		t.Fatal("改成 400 后应开始缓存")
	}
	if f := feedFlush(t, &c, apkt(20), 0); len(f) != 2 {
		t.Fatalf("改回 0 应把缓存连同新包一起刷出，得到 %d", len(f))
	}
}

// TestRtmpPacketCache_closeFlush 取出缓存里还没刷出的尾包，并且重复取出不会得到重复的包。
func TestRtmpPacketCache_closeFlush(t *testing.T) {
	var c rtmpPacketCache
	c.inputPacket(vpkt(0, true), 400)
	c.inputPacket(apkt(10), 400)
	f, k := c.flush()
	if len(f) != 2 || !k {
		t.Fatalf("应取出 2 个尾包且带 key_pos，得到 %d key=%v", len(f), k)
	}
	if f, k = c.flush(); f != nil || k {
		t.Fatal("再次取出应为空")
	}
}

// TestRtmpPacketCache_clear 清空缓存时丢弃尚未刷出的包，之后重新开始计数。
func TestRtmpPacketCache_clear(t *testing.T) {
	var c rtmpPacketCache
	c.inputPacket(vpkt(0, true), 400)
	c.inputPacket(apkt(10), 400)
	c.clear()
	if f, k := c.flush(); f != nil || k {
		t.Fatal("清空后不应再有缓存")
	}
}

// mergeRegistry 创建一个合并窗口固定为 ms 的登记表，直通模式。
func mergeRegistry(ms *atomic.Int32) *Registry {
	return NewServiceRegistry(func() Config {
		return Config{DirectProxy: true, ContinuePushMS: 1000, MergeWriteMS: int(ms.Load())}
	}, Services{})
}

// publishMerge 发布一路带元数据的流并写入配置包与关键帧，返回发布者和订阅者。
func publishMerge(t *testing.T, reg *Registry, name string) (rtmp.Publisher, *ring.Subscriber[*rtmp.Packet]) {
	t.Helper()
	info := rtmp.MediaInfo{Vhost: "__defaultVhost__", App: "live", Stream: name}
	pub, err := reg.Publish(t.Context(), info, rtmp.Peer{})
	if err != nil {
		t.Fatal(err)
	}
	if err := pub.SetMetaData(wireMeta()); err != nil {
		t.Fatal(err)
	}
	for _, p := range []*rtmp.Packet{
		{Type: rtmp.TypeVideo, Payload: w.H264Config()},
		{Type: rtmp.TypeAudio, Payload: w.AACConfig()},
		{Type: rtmp.TypeVideo, Payload: w.H264Key()},
	} {
		if err := pub.WritePacket(p); err != nil {
			t.Fatal(err)
		}
	}
	src, err := reg.FindSource(t.Context(), info, rtmp.Peer{})
	if err != nil {
		t.Fatalf("开了合并写，第一个包入缓冲后流就应该能被找到: %v", err)
	}
	return pub, src.Subscribe()
}

// TestStreamMergeWrite_batchAndFlushTail 开启合并写后，窗口内的包留在缓冲里，触发时成批写入，
// 流停止时缓冲里的尾包也要写出，不能丢。
func TestStreamMergeWrite_batchAndFlushTail(t *testing.T) {
	t.Parallel()
	var ms atomic.Int32
	ms.Store(400)
	reg := mergeRegistry(&ms)
	pub, sub := publishMerge(t, reg, "tail")
	select {
	case item := <-sub.C():
		t.Fatalf("窗口内的包不应提前到达订阅者: %+v", item.Data.Timestamp)
	default:
	}
	for _, p := range []*rtmp.Packet{
		{Type: rtmp.TypeAudio, Timestamp: 10, Payload: w.AACFrame()},
		{Type: rtmp.TypeVideo, Timestamp: 40, Payload: w.H264Inter()},
	} {
		if err := pub.WritePacket(p); err != nil {
			t.Fatal(err)
		}
	}
	pub.Stop(0)
	var got []uint32
	for item := range sub.C() {
		got = append(got, item.Data.Timestamp)
	}
	if len(got) != 3 || got[0] != 0 || got[1] != 10 || got[2] != 40 {
		t.Fatalf("停止流时应写出全部 3 个缓冲包，得到时间戳 %v", got)
	}
}

// TestStreamMergeWrite_reload 运行中把窗口改成 0，下一个包到来时缓冲连同它一起立即写出。
func TestStreamMergeWrite_reload(t *testing.T) {
	t.Parallel()
	var ms atomic.Int32
	ms.Store(400)
	reg := mergeRegistry(&ms)
	pub, sub := publishMerge(t, reg, "reload")
	ms.Store(0)
	if err := pub.WritePacket(&rtmp.Packet{Type: rtmp.TypeAudio, Timestamp: 10, Payload: w.AACFrame()}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []uint32{0, 10} {
		select {
		case item := <-sub.C():
			if item.Data.Timestamp != want {
				t.Fatalf("期望时间戳 %d，得到 %d", want, item.Data.Timestamp)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("窗口改为 0 后包 %d 应立即写出", want)
		}
	}
	pub.Stop(0)
}

// TestStreamMergeWrite_slowViewer 限制一名观众的队列并停止读取，验证一次批量发送不会拖住其他观众。
func TestStreamMergeWrite_slowViewer(t *testing.T) {
	var ms atomic.Int32
	ms.Store(400)
	pub, fast := publishMerge(t, mergeRegistry(&ms), "slow")
	defer pub.Stop(0)
	slow := pub.(*Publisher).stream.proxyRing.Subscribe(ring.SubOptions{QueueSize: 1})
	defer slow.Close()
	for _, stamp := range []uint32{40, 80, 440} {
		if err := pub.WritePacket(&rtmp.Packet{Type: rtmp.TypeVideo, Timestamp: stamp, Payload: w.H264Inter()}); err != nil {
			t.Fatal(err)
		}
	}
	if slow.Err() != ring.ErrSlowSubscriber {
		t.Fatalf("慢端未按预期单独断开: %v", slow.Err())
	}
	for _, want := range []uint32{0, 40, 80} {
		select {
		case got, ok := <-fast.C():
			if !ok || got.Data.Timestamp != want {
				t.Fatalf("正常观众未收到 %d: %+v", want, got)
			}
		default:
			t.Fatalf("正常观众缺帧 %d", want)
		}
	}
}

// TestStreamMergeWrite_batchCapacity 在同一个 GOP 里混合批量与逐包写入，精确验证容量单位和清空边界。
func TestStreamMergeWrite_batchCapacity(t *testing.T) {
	s := &Stream{haveVideo: true, proxyRing: ring.New[*rtmp.Packet](ring.MinSize, 1, nil)}
	defer s.proxyRing.Close()
	s.writeBatchToRingLocked([]*rtmp.Packet{vpkt(0, true), apkt(20), vpkt(40, false)}, true)
	for i := 1; i < ring.MinSize; i++ {
		s.proxyRing.Write(apkt(uint32(i*40+20)), false)
	}
	s.writeBatchToRingLocked(nil, true)
	sub := s.Subscribe()
	defer sub.Close()
	if got := sub.ReplayLen(); got != ring.MinSize+2 {
		t.Fatalf("写满 %d 批应回放 %d 包，实际 %d", ring.MinSize, ring.MinSize+2, got)
	}
	for i := range sub.ReplayLen() {
		item := <-sub.C()
		if item.Key != (i == 0) {
			t.Fatalf("第 %d 包关键标记错误", i)
		}
	}
	s.writeBatchToRingLocked([]*rtmp.Packet{apkt(2000), vpkt(2020, false)}, false)
	if len(s.proxyRing.Cached()) != 0 {
		t.Fatal("超过容量后必须清空唯一 GOP")
	}
	for _, want := range []uint32{2000, 2020} {
		select {
		case it, ok := <-sub.C():
			if !ok || it.Data.Timestamp != want {
				t.Fatalf("清缓存后已有观众未收到 %d", want)
			}
		default:
			t.Fatalf("已有观众缺少实时包 %d", want)
		}
	}
	s.writeBatchToRingLocked([]*rtmp.Packet{vpkt(2040, true), apkt(2060)}, true)
	if got := s.proxyRing.Cached(); len(got) != 2 || got[0].Data.Timestamp != 2040 {
		t.Fatalf("下一个关键帧应重新开始缓存：%v", got)
	}
}

// TestStreamMergeWrite_popBatchCount 验证多 GOP 淘汰只扣掉被移除的批数，避免误按包数释放容量。
func TestStreamMergeWrite_popBatchCount(t *testing.T) {
	s := &Stream{haveVideo: true, proxyRing: ring.New[*rtmp.Packet](ring.MinSize, 2, nil)}
	defer s.proxyRing.Close()
	s.writeBatchToRingLocked([]*rtmp.Packet{vpkt(0, true), apkt(10), apkt(20)}, true)
	s.writeBatchToRingLocked([]*rtmp.Packet{vpkt(30, true), apkt(40)}, true)
	for i := 1; i < ring.MinSize; i++ {
		s.proxyRing.Write(apkt(uint32(40+i*10)), false)
	}
	if got := s.proxyRing.Cached(); len(got) != ring.MinSize+1 || got[0].Data.Timestamp != 30 {
		t.Fatalf("应只淘汰首个 GOP，实际剩余 %d 包", len(got))
	}
	s.proxyRing.Write(apkt(500), false)
	if got := s.proxyRing.Cached(); len(got) != 0 {
		t.Fatalf("超出容量后仍有 %d 包", len(got))
	}
}

// TestStreamSubscriberAcceptsMaximumBatch 验证最大合并写批次可整体入队，不必等读者被调度。
func TestStreamSubscriberAcceptsMaximumBatch(t *testing.T) {
	var ms atomic.Int32
	ms.Store(300)
	pub, sub := publishMerge(t, mergeRegistry(&ms), "queue-max")
	defer pub.Stop(0)
	defer sub.Close()
	// 重新订阅时先取走历史包，便于独立验证实时队列。
	for len(sub.C()) > 0 {
		<-sub.C()
	}
	s := pub.(*Publisher).stream
	batch := make([]*rtmp.Packet, maxCachedPackets)
	for i := range batch {
		batch[i] = &rtmp.Packet{Type: rtmp.TypeVideo, Timestamp: uint32(i), Payload: w.H264Inter()}
	}
	s.proxyRing.WriteBatch(batch, true)
	if len(sub.C()) != maxCachedPackets {
		t.Fatalf("合法批次只入队%d", len(sub.C()))
	}
	for i, p := range batch {
		item, ok := <-sub.C()
		if !ok || item.Data != p || item.More != (i+1 < len(batch)) {
			t.Fatalf("RTMP批次语义改变：%d", i)
		}
	}
}
