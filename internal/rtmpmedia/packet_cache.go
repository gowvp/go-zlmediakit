package rtmpmedia

import (
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// rtmpPacketCache 在 general.mergeWriteMS<=0 时逐包刷出，与官方 PacketCache::inputPacket 的即时刷写一致。
type rtmpPacketCache struct{}

// inputPacket 每输入一包就立刻返回仅含该包的一批及其 key_pos。
func (c *rtmpPacketCache) inputPacket(pkt *rtmp.Packet) (flush []*rtmp.Packet, flushKey bool) {
	key := pkt.Type == rtmp.TypeVideo && pkt.IsVideoKeyFrame()
	return []*rtmp.Packet{pkt}, key
}
