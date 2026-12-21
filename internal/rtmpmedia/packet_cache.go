package rtmpmedia

import (
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

const (
	// rollbackMS 是时间戳回退超过多少毫秒就视为 seek 并立即刷出缓存，和官方一致。
	rollbackMS = 500
	// maxCachedPackets 是缓存包数上限：超过就刷出，避免时间戳异常的流撑爆内存，和官方一致。
	maxCachedPackets = 1024
)

// rtmpPacketCache 是入环前的合并写缓冲。general.mergeWriteMS 为正时，把时间窗内的包攒成一批再一起写入播放环，
// 播放端因此成批收到数据；没有定时器，缓存里的尾包要等下一次触发、关流或调用 flush 才会发出，这是官方版对外可见的行为。
// 状态只属于一路流，由调用方持有 Stream.mu 串行访问，因此不加锁。
type rtmpPacketCache struct {
	cache  []*rtmp.Packet
	keyPos bool
	// last 记录音频（下标 0）和视频（下标 1）上次触发刷出时的时间戳，两类各算各的。
	last [2]uint64
}

// inputPacket 输入一个包。mergeMS<=0 时逐包即时刷出；为正时先判断是否该刷出已有缓存，
// 是就先交出旧缓存，再把新包放进新缓存。返回的 flushKey 表示这一批里含视频关键帧。
func (c *rtmpPacketCache) inputPacket(pkt *rtmp.Packet, mergeMS int) (flush []*rtmp.Packet, flushKey bool) {
	isVideo := pkt.Type == rtmp.TypeVideo
	key := isVideo && pkt.IsVideoKeyFrame()
	immediate := mergeMS <= 0
	if !immediate && c.flushable(isVideo, key, uint64(pkt.Timestamp), mergeMS) {
		flush, flushKey = c.flush()
	}
	c.cache = append(c.cache, pkt)
	if key {
		c.keyPos = true
	}
	if immediate {
		return c.flush()
	}
	return flush, flushKey
}

// flushable 判断新包到来时是否该先刷出已有缓存：视频关键帧总是刷出，这样关键帧总是一批的第一个包，GOP 缓存才有意义；
// 其余按「回退超过 500 ms、超过合并窗口、缓存已满」判断。判定为真时记下该类型这次的时间戳。
func (c *rtmpPacketCache) flushable(isVideo, key bool, stamp uint64, mergeMS int) bool {
	idx := 0
	if isVideo {
		idx = 1
	}
	last := c.last[idx]
	flush := key || stamp+rollbackMS < last || stamp > last+uint64(mergeMS) || len(c.cache) >= maxCachedPackets
	if flush {
		c.last[idx] = stamp
	}
	return flush
}

// flush 取出并清空缓存。缓存为空时什么也不返回；关流前调用它，确保尾包不会丢。
func (c *rtmpPacketCache) flush() (flush []*rtmp.Packet, flushKey bool) {
	if len(c.cache) == 0 {
		return nil, false
	}
	flush, flushKey = c.cache, c.keyPos
	c.cache, c.keyPos = nil, false
	return flush, flushKey
}

// clear 丢弃尚未刷出的包，和官方 clearCache 一样用在清理旧 GOP 的时候，避免旧包混进新一轮播放。
func (c *rtmpPacketCache) clear() {
	c.cache, c.keyPos = nil, false
}
