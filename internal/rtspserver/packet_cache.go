package rtspserver

import (
	"sync"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/ring"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

const (
	// rollbackMS 是时间戳回退超过多少毫秒就视为 seek 并立即刷出缓存，和官方 isFlushAble 一致。
	rollbackMS = 500
	// maxCachedPackets 是缓存包数上限：超过就刷出，避免时间戳异常的流撑爆内存，和官方一致。
	maxCachedPackets = 1024
	// defaultRTPClock 是包里没有记录时钟频率时的视频时钟，只用来把时间戳换算成毫秒。
	defaultRTPClock = 90000
)

// MergeConfig 是合并写用到的两项配置，每个包到来时重新取一次，所以热加载后立即对已在播的流生效。
type MergeConfig struct {
	// MergeWriteMS 对应 general.mergeWriteMS：为正时按这个时间窗合并，0 或负数时按时间戳是否变化合并。
	MergeWriteMS int
	// LowLatency 对应 rtsp.lowLatency：为真时每个包立即刷出，不做任何合并。
	LowLatency bool
}

// packetCache 是 RTP 包的合并写缓冲。官方版对 RTP 包总是按「同一帧（时间戳相同）」或「合并窗口」成组发出，
// 只有 rtsp.lowLatency 打开时才逐包发出；缓存里的最后一组要等下一组触发或关流时才发出，这是官方版对外可见的行为。
// 用互斥锁保护，因为 UDP 推流时音视频两路接收协程会同时写入。
type packetCache struct {
	mu    sync.Mutex
	cache []ring.Item[*rtp.Packet]
	// last 记录音频（下标 0）和视频（下标 1）上次触发刷出时的毫秒时间戳，两类各算各的。
	last [2]uint64
}

// stampMS 把 RTP 时间戳按时钟频率折算成毫秒，和官方 RtpPacket::getStampMS 一致。
func stampMS(p *rtp.Packet) uint64 {
	rate := uint64(p.SampleRate)
	if rate == 0 {
		rate = defaultRTPClock
	}
	return uint64(p.Stamp()) * 1000 / rate
}

// merge 返回当前的合并写配置；没有配置来源时按官方默认值（都关闭）处理。
func (srv *Server) merge() MergeConfig {
	if srv.cfg.Merge == nil {
		return MergeConfig{}
	}
	return srv.cfg.Merge()
}

// input 输入一个包，key 表示它是关键帧的第一个包。返回需要现在写入环的一批包，没有就返回 nil。
// 低延迟时当前包立即成批；否则先判断是否该刷出已有缓存，是就先交出旧缓存，再把新包放进新缓存。
func (c *packetCache) input(p *rtp.Packet, key bool, cfg MergeConfig) []ring.Item[*rtp.Packet] {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.inputLocked(p, key, cfg)
}

// inputLocked 是 input 的实现，调用者必须持有 c.mu。
func (c *packetCache) inputLocked(p *rtp.Packet, key bool, cfg MergeConfig) []ring.Item[*rtp.Packet] {
	isVideo := p.Type == media.TrackVideo
	var out []ring.Item[*rtp.Packet]
	if !cfg.LowLatency && c.flushable(isVideo, key && isVideo, stampMS(p), cfg.MergeWriteMS) {
		out = c.flushLocked()
	}
	c.cache = append(c.cache, ring.Item[*rtp.Packet]{Data: p, Key: key})
	if cfg.LowLatency {
		return c.flushLocked()
	}
	return out
}

// writeTo 把包经合并写缓冲写入环：刷出的批次在缓存锁内写入，保证并发推流时批次顺序和刷出顺序一致。
func (c *packetCache) writeTo(dst *ring.Ring[*rtp.Packet], p *rtp.Packet, key bool, cfg MergeConfig) {
	c.writeToGroup(dst, p, key, cfg, false)
}

// writeToGroup 纯音频把已刷出合并批次作为回放起点，不改变刷出时机。
func (c *packetCache) writeToGroup(dst *ring.Ring[*rtp.Packet], p *rtp.Packet, key bool, cfg MergeConfig, eachBatchKey bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	items := c.inputLocked(p, key, cfg)
	if len(items) > 0 {
		dst.WriteBatch(batchPackets(items), eachBatchKey || batchHasKey(items))
	}
}

// writeGroupTo 在单次加锁内把一组包顺序写入缓冲，防止音频协程在中间触发刷出。
// 典型场景：H264 的 SPS/PPS 和紧随其后的 IDR 需要在同一批次里进入环，
// 否则 SPS/PPS 会被音频刷出到独立 GOP，然后被 maxGop=1 淘汰。
func (c *packetCache) writeGroupTo(dst *ring.Ring[*rtp.Packet], group []RawPacket, cfg MergeConfig) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, pp := range group {
		items := c.inputLocked(pp.P, pp.Key, cfg)
		if len(items) > 0 {
			dst.WriteBatch(batchPackets(items), batchHasKey(items))
		}
	}
}

// flushTo 把缓存里还没发出的包写入环，关环之前调用，保证尾包不丢。
func (c *packetCache) flushTo(dst *ring.Ring[*rtp.Packet]) {
	c.mu.Lock()
	defer c.mu.Unlock()
	items := c.flushLocked()
	if len(items) > 0 {
		dst.WriteBatch(batchPackets(items), batchHasKey(items))
	}
}

// flushable 判断新包到来时是否该先刷出已有缓存：视频关键帧总是刷出，让关键帧成为一组的第一个包，GOP 缓存才有意义；
// 其余按「回退超过 500 ms、合并窗口超限（窗口不为正时是时间戳变化）、缓存已满」判断。
// 判定为真时记下该类型这次的时间戳。调用者必须持有 c.mu。
func (c *packetCache) flushable(isVideo, key bool, stamp uint64, mergeMS int) bool {
	idx := 0
	if isVideo {
		idx = 1
	}
	last := c.last[idx]
	var flush bool
	switch {
	case key:
		flush = true
	case stamp+rollbackMS < last, len(c.cache) >= maxCachedPackets:
		flush = true
	case mergeMS > 0:
		flush = stamp > last+uint64(mergeMS)
	default:
		flush = stamp != last
	}
	if flush {
		c.last[idx] = stamp
	}
	return flush
}

// flushLocked 取出并清空缓存；缓存为空时返回 nil。调用者必须持有 c.mu。
func (c *packetCache) flushLocked() []ring.Item[*rtp.Packet] {
	if len(c.cache) == 0 {
		return nil
	}
	out := c.cache
	c.cache = nil
	return out
}

// batchHasKey 检查批次中是否有任何一项标记为关键帧。
// pion 把 SPS/PPS/IDR 拆成独立包，SPS/PPS 的 key=false，IDR 的 key=true；
// 合并后的批次 key 应由 IDR 决定，而非固定取 items[0].Key。
func batchHasKey(items []ring.Item[*rtp.Packet]) bool {
	for _, it := range items {
		if it.Key {
			return true
		}
	}
	return false
}

// batchPackets 取出一批里的包，发送端不关心 Key 和 More。
func batchPackets(items []ring.Item[*rtp.Packet]) []*rtp.Packet {
	out := make([]*rtp.Packet, len(items))
	for i, it := range items {
		out[i] = it.Data
	}
	return out
}
