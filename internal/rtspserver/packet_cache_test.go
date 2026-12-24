package rtspserver

import (
	"encoding/binary"
	"sync"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/ring"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

// testPacket 造一个时钟频率为 1000 的包，这样 RTP 时间戳数值就是毫秒数，方便断言。
func testPacket(kind media.TrackType, stamp uint32) *rtp.Packet {
	data := make([]byte, 4+12)
	data[4] = 0x80
	binary.BigEndian.PutUint32(data[4+4:], stamp)
	return &rtp.Packet{Data: data, SampleRate: 1000, Type: kind}
}

// feed 依次输入若干 (类型,时间戳) 的包，返回每次输入交出的批次大小，没有刷出记为 0。
func feed(c *packetCache, cfg MergeConfig, specs ...[2]uint32) []int {
	var sizes []int
	for _, sp := range specs {
		kind := media.TrackType(sp[0])
		sizes = append(sizes, len(c.input(testPacket(kind, sp[1]), false, cfg)))
	}
	return sizes
}

// equalInts 比较两个整数切片是否逐项相同。
func equalInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestPacketCacheLowLatency 验证 rtsp.lowLatency 打开时每个包立即成批，并且不改变缓存状态。
func TestPacketCacheLowLatency(t *testing.T) {
	var c packetCache
	got := feed(&c, MergeConfig{LowLatency: true, MergeWriteMS: 100}, [2]uint32{1, 0}, [2]uint32{1, 0}, [2]uint32{1, 40})
	if !equalInts(got, []int{1, 1, 1}) || len(c.cache) != 0 {
		t.Fatalf("低延迟没有逐包刷出 %v", got)
	}
}

// TestPacketCacheSameStamp 验证 mergeWriteMS<=0 时按时间戳是否变化分组：同一帧的包一起发，下一帧的第一个包到来才发出上一帧。
func TestPacketCacheSameStamp(t *testing.T) {
	for _, ms := range []int{0, -1} {
		var c packetCache
		got := feed(&c, MergeConfig{MergeWriteMS: ms}, [2]uint32{1, 0}, [2]uint32{1, 0}, [2]uint32{1, 0}, [2]uint32{1, 40}, [2]uint32{1, 40}, [2]uint32{1, 80})
		if !equalInts(got, []int{0, 0, 0, 3, 0, 2}) {
			t.Fatalf("mergeWriteMS=%d 分组 %v", ms, got)
		}
		if tail := c.flushLocked(); len(tail) != 1 {
			t.Fatalf("尾包没有留在缓存里 %d", len(tail))
		}
	}
}

// TestPacketCacheMergeWindow 验证 mergeWriteMS>0：窗口内的包合并，时间戳等于阈值不刷出，超过阈值才刷出，且阈值从上次刷出点起算。
func TestPacketCacheMergeWindow(t *testing.T) {
	var c packetCache
	cfg := MergeConfig{MergeWriteMS: 100}
	got := feed(&c, cfg, [2]uint32{1, 0}, [2]uint32{1, 40}, [2]uint32{1, 80}, [2]uint32{1, 100}, [2]uint32{1, 101}, [2]uint32{1, 150}, [2]uint32{1, 201})
	// 101 超过阈值，刷出前四个；刷出点记为 101，所以 201 正好等于阈值，不刷出；再来 202 才刷出。
	if !equalInts(got, []int{0, 0, 0, 0, 4, 0, 0}) {
		t.Fatalf("窗口分组 %v", got)
	}
	if out := c.input(testPacket(media.TrackVideo, 202), false, cfg); len(out) != 3 {
		t.Fatalf("超过阈值后刷出 %d 个", len(out))
	}
}

// TestPacketCacheKeyFrame 验证视频关键帧的第一个包总是先刷出前面的包，让关键帧成为一批的第一个。
func TestPacketCacheKeyFrame(t *testing.T) {
	var c packetCache
	cfg := MergeConfig{MergeWriteMS: 1000}
	c.input(testPacket(media.TrackVideo, 0), false, cfg)
	c.input(testPacket(media.TrackAudio, 10), false, cfg)
	out := c.input(testPacket(media.TrackVideo, 20), true, cfg)
	if len(out) != 2 || out[0].Key {
		t.Fatalf("关键帧没有先刷出前面的包 %d", len(out))
	}
	next := c.input(testPacket(media.TrackVideo, 40), true, cfg)
	if len(next) != 1 || !next[0].Key {
		t.Fatalf("连续关键帧应各自成批 %d", len(next))
	}
	// 音频关键标记不触发刷出：只有视频关键帧才有 GOP 意义。
	if out := c.input(testPacket(media.TrackAudio, 50), true, cfg); len(out) != 0 {
		t.Fatalf("音频包不应因关键标记刷出 %d", len(out))
	}
}

// TestPacketCacheRollback 验证时间戳回退超过 500 ms 立即刷出，正好回退 500 ms 不算。
func TestPacketCacheRollback(t *testing.T) {
	for _, tc := range []struct {
		back  uint32
		flush bool
	}{{500, false}, {501, true}} {
		var c packetCache
		cfg := MergeConfig{MergeWriteMS: 10}
		c.input(testPacket(media.TrackVideo, 0), false, cfg)
		c.input(testPacket(media.TrackVideo, 100000), false, cfg) // 触发一次刷出，把 last 记成 100000
		out := c.input(testPacket(media.TrackVideo, 100000-tc.back), false, cfg)
		if (len(out) > 0) != tc.flush {
			t.Fatalf("回退 %d ms 刷出=%v，期望 %v", tc.back, len(out) > 0, tc.flush)
		}
	}
}

// TestPacketCacheBounded 验证同一时间戳的包攒到 1024 个就刷出，缓存有界。
func TestPacketCacheBounded(t *testing.T) {
	var c packetCache
	cfg := MergeConfig{}
	for i := range maxCachedPackets {
		if out := c.input(testPacket(media.TrackVideo, 0), false, cfg); len(out) != 0 {
			t.Fatalf("第 %d 个包就刷出了", i)
		}
	}
	if out := c.input(testPacket(media.TrackVideo, 0), false, cfg); len(out) != maxCachedPackets {
		t.Fatalf("缓存满后刷出 %d 个", len(out))
	}
}

// TestPacketCacheTrackIndependent 验证音频和视频各记各的时间戳，不会互相触发刷出。
func TestPacketCacheTrackIndependent(t *testing.T) {
	var c packetCache
	got := feed(&c, MergeConfig{}, [2]uint32{1, 0}, [2]uint32{0, 0}, [2]uint32{1, 0}, [2]uint32{0, 0})
	if !equalInts(got, []int{0, 0, 0, 0}) {
		t.Fatalf("音视频同时间戳被拆开 %v", got)
	}
}

// TestPacketCacheZeroClock 验证包里没有时钟频率时按 90 kHz 折算毫秒，不会除零。
func TestPacketCacheZeroClock(t *testing.T) {
	p := testPacket(media.TrackVideo, 90000)
	p.SampleRate = 0
	if got := stampMS(p); got != 1000 {
		t.Fatalf("折算结果 %d", got)
	}
}

// TestPacketCacheWriteBatch 验证刷出的批次作为一批写入环：除最后一条外 More 为真，关流前 flushTo 交出尾包。
func TestPacketCacheWriteBatch(t *testing.T) {
	var c packetCache
	r := ring.New[*rtp.Packet](ring.DefaultMaxSize, ring.DefaultMaxGop, nil)
	sub := r.Subscribe(ring.SubOptions{})
	defer sub.Close()
	for _, st := range []uint32{0, 0, 40} {
		c.writeTo(r, testPacket(media.TrackVideo, st), false, MergeConfig{})
	}
	first, second := <-sub.C(), <-sub.C()
	if !first.More || second.More || len(sub.C()) != 0 {
		t.Fatalf("批边界不对 %v %v", first.More, second.More)
	}
	c.flushTo(r)
	if tail := <-sub.C(); tail.More || tail.Data.Stamp() != 40 {
		t.Fatal("flushTo 没有交出尾包")
	}
}

// TestPacketCacheConcurrent 在 -race 下并发写入音视频，所有包最终都进环且批边界完整。
func TestPacketCacheConcurrent(t *testing.T) {
	var c packetCache
	r := ring.New[*rtp.Packet](ring.DefaultMaxSize, ring.DefaultMaxGop, nil)
	sub := r.Subscribe(ring.SubOptions{QueueSize: 4096})
	defer sub.Close()
	var wg sync.WaitGroup
	for _, kind := range []media.TrackType{media.TrackAudio, media.TrackVideo} {
		wg.Go(func() {
			for st := range uint32(200) {
				c.writeTo(r, testPacket(kind, st), false, MergeConfig{})
			}
		})
	}
	wg.Wait()
	c.flushTo(r)
	if n := len(sub.C()); n != 400 {
		t.Fatalf("进环 %d 个包", n)
	}
	for n := 0; n < 400; {
		batch, ok := collectBatch(<-sub.C(), sub.C())
		if !ok {
			t.Fatal("批没有收齐")
		}
		n += len(batch)
	}
}

// TestPacketCacheSmallRollback 核对默认和负值窗口，小幅回退也代表时间戳发生了变化。
func TestPacketCacheSmallRollback(t *testing.T) {
	for _, ms := range []int{-1, 0} {
		var c packetCache
		got := feed(&c, MergeConfig{MergeWriteMS: ms}, [2]uint32{1, 700}, [2]uint32{1, 699})
		if !equalInts(got, []int{0, 1}) {
			t.Fatalf("窗口 %d 小幅回退未刷出 %v", ms, got)
		}
	}
}

// TestPacketCacheLowLatencyTransition 低延迟切回窗口时仍按原刷出点累计，避免逐包模式覆盖旧状态。
func TestPacketCacheLowLatencyTransition(t *testing.T) {
	var c packetCache
	cfg := MergeConfig{MergeWriteMS: 100}
	c.input(testPacket(media.TrackVideo, 200), false, cfg)
	cfg.LowLatency = true
	if out := c.input(testPacket(media.TrackVideo, 350), false, cfg); len(out) != 2 {
		t.Fatal(out)
	}
	cfg.LowLatency = false
	got := feed(&c, cfg, [2]uint32{1, 370}, [2]uint32{1, 460}, [2]uint32{1, 471})
	if !equalInts(got, []int{0, 0, 2}) {
		t.Fatalf("切回窗口后分组 %v", got)
	}
}

// TestPacketCacheInterleaved 分开核对两条轨道的刷出点，同时保留混合队列里的输入顺序。
func TestPacketCacheInterleaved(t *testing.T) {
	var c packetCache
	cfg := MergeConfig{MergeWriteMS: 100}
	got := feed(&c, cfg, [2]uint32{1, 200}, [2]uint32{0, 240}, [2]uint32{1, 300}, [2]uint32{0, 330}, [2]uint32{1, 301})
	if !equalInts(got, []int{0, 1, 0, 0, 3}) {
		t.Fatalf("轨道间相互干扰 %v", got)
	}
}

// TestPacketCacheWriteToKeepsGopStart 经 writeTo 写入环后，GOP 缓存必须从最近一个关键帧批开始：
// 晚到的观众要从关键帧起播，所以批次的关键帧标记必须带进环里。
func TestPacketCacheWriteToKeepsGopStart(t *testing.T) {
	var c packetCache
	r := ring.New[*rtp.Packet](ring.DefaultMaxSize, ring.DefaultMaxGop, nil)
	cfg := MergeConfig{MergeWriteMS: 100}
	for _, sp := range []struct {
		stamp uint32
		key   bool
	}{{0, true}, {40, false}, {80, false}, {120, true}, {160, false}, {200, false}, {240, true}} {
		c.writeTo(r, testPacket(media.TrackVideo, sp.stamp), sp.key, cfg)
	}
	cached := r.Cached()
	var stamps []uint32
	for _, it := range cached {
		stamps = append(stamps, it.Data.Stamp())
	}
	if len(stamps) != 3 || stamps[0] != 120 || stamps[1] != 160 || stamps[2] != 200 || !cached[0].Key {
		t.Fatalf("GOP 缓存应从 120 开始且首条为关键帧，实际 %v 首条 Key=%v", stamps, len(cached) > 0 && cached[0].Key)
	}
}

// TestLiveSubscriberAcceptsMaximumBatch 确认合法单批1024包即使读者尚未获调度也不会被误判成慢端。
func TestLiveSubscriberAcceptsMaximumBatch(t *testing.T) {
	l := &live{packets: ring.New[*rtp.Packet](ring.DefaultMaxSize, ring.DefaultMaxGop, nil)}
	defer l.packets.Close()
	_, sub := l.SubscribePackets()
	defer sub.Close()
	pkts := make([]*rtp.Packet, maxCachedPackets)
	for i := range pkts {
		pkts[i] = testPacket(media.TrackVideo, uint32(i))
	}
	l.packets.WriteBatch(pkts, true)
	if sub.Err() != nil || len(sub.C()) != maxCachedPackets {
		t.Fatalf("合法批次未完整入队：%v %d", sub.Err(), len(sub.C()))
	}
	for i, p := range pkts {
		item := <-sub.C()
		if item.Data != p || item.Key != (i == 0) || item.More != (i+1 < len(pkts)) {
			t.Fatalf("批次语义改变：%d", i)
		}
	}
}
