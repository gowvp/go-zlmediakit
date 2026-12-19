package rtpsender

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// TestMuxControllerStop 停止不存在或全部外发器的布尔结果与官方一致。
func TestMuxControllerStop(t *testing.T) {
	m := media.NewMuxer(media.MediaTuple{Vhost: media.DefaultVhost, App: "live", Stream: "t"}, media.ProtocolOption{MaxTrack: 2}, nil, media.MuxerConfig{}, media.MuxerEvents{})
	c := ForMuxer(m, "30000-35000")
	if c.StopSendRtp("1") {
		t.Fatal("不存在应 false")
	}
	if c.StopSendRtp("") {
		t.Fatal("没有发送器时清空应返回 false")
	}
}
