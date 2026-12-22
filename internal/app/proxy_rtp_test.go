package app

import (
	"errors"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
	"github.com/gowvp/go-zlmediakit/internal/rtspserver"
)

// TestProxyOutputRTP 只有 direct 为 rtsp 才要求直通；没建立直通输出前写包要丢弃；SDP 没有轨道时返回错误且不建立输出。
func TestProxyOutputRTP(t *testing.T) {
	o := &proxyOutput{cfg: config.New()}
	if o.WantRTP() {
		t.Fatal("未开直通不应要求")
	}
	o.direct = media.SchemaRTSP
	if !o.WantRTP() {
		t.Fatal("直通应要求原始 RTP")
	}
	o.WriteRTP(rtp.NewPacket(media.TrackVideo, 90000, make([]byte, 12)), true)
	if err := o.SetSDP("v=0\r\n"); !errors.Is(err, rtspserver.ErrNoRawTrack) {
		t.Fatalf("err=%v", err)
	}
	if o.raw.Load() != nil {
		t.Fatal("失败时不应建立输出")
	}
}
