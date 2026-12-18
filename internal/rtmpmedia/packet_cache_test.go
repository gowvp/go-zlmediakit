package rtmpmedia

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// TestRtmpPacketCacheImmediate 验证 mergeWriteMS=0 时每包独立刷出且关键帧带 key_pos。
func TestRtmpPacketCacheImmediate(t *testing.T) {
	var c rtmpPacketCache
	f, k := c.inputPacket(&rtmp.Packet{Type: rtmp.TypeVideo, Timestamp: 0, Payload: []byte{0x17, 0x01}})
	if len(f) != 1 || !k {
		t.Fatalf("关键帧应单包 flush 且 key_pos=true")
	}
	f, k = c.inputPacket(&rtmp.Packet{Type: rtmp.TypeAudio, Timestamp: 23, Payload: []byte{0xaf, 0x01}})
	if len(f) != 1 || k {
		t.Fatalf("音频应单包 flush 且 key_pos=false")
	}
}
