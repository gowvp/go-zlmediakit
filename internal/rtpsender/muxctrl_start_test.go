package rtpsender

import (
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// TestMuxControllerStartSendRtp 让真实对端断开，验证回调到达前已经摘除列表并且保留官方错误文字。
func TestMuxControllerStartSendRtp(t *testing.T) {
	stopped := make(chan string, 1)
	m := media.NewMuxer(media.MediaTuple{Vhost: media.DefaultVhost, App: "live", Stream: "rtp"}, media.ProtocolOption{MaxTrack: 2}, nil, media.MuxerConfig{}, media.MuxerEvents{
		OnSendRtpStopped: func(_ media.MediaTuple, ssrc, msg string, code int) {
			if code != 1 || msg != "end of file" {
				t.Errorf("断开通知 code=%d msg=%q", code, msg)
			}
			stopped <- ssrc
		},
	})
	t.Cleanup(m.Close)
	c := ForMuxer(m, "30000-35000")
	peer := startLocalSender(t, c, "700", false)
	if err := peer.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case id := <-stopped:
		if id != "700" || len(c.List()) != 0 {
			t.Fatalf("断开通知 ssrc=%s 列表=%v", id, c.List())
		}
	case <-time.After(controllerTimeout):
		t.Fatal("没有收到异常停止通知")
	}
}
