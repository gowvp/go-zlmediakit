package rtmpmedia

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// TestStreamLossRate 没有绑定拉流端统计时是 -1；绑定后返回统计值；传 nil 解除绑定后又回到 -1。
func TestStreamLossRate(t *testing.T) {
	t.Parallel()
	reg := NewRegistry(testConfig())
	pub, err := reg.PublishProxy(testInfo("loss").MediaTuple, "rtsp://upstream/live", media.ProtocolOption{}, func() {})
	if err != nil {
		t.Fatal(err)
	}
	s := pub.stream
	if got := s.LossRate(media.TrackVideo); got != -1 {
		t.Fatalf("没有统计应为 -1，实际 %v", got)
	}
	pub.SetLossRate(func(typ media.TrackType) float32 { return float32(typ) + 0.5 })
	if got := s.LossRate(media.TrackVideo); got != 0.5 {
		t.Fatalf("实际 %v", got)
	}
	pub.SetLossRate(nil)
	if got := s.LossRate(media.TrackVideo); got != -1 {
		t.Fatalf("解除绑定后应为 -1，实际 %v", got)
	}
}

// TestStreamRegistLoss 只有绑定了拉流端统计的代理，注册通知才带 loss，取值就是当前累计值；解除绑定后不再带。
func TestStreamRegistLoss(t *testing.T) {
	t.Parallel()
	reg := NewRegistry(testConfig())
	pub, err := reg.PublishProxy(testInfo("regist").MediaTuple, "rtsp://upstream/live", media.ProtocolOption{}, func() {})
	if err != nil {
		t.Fatal(err)
	}
	s := pub.stream
	if s.RegistLoss() {
		t.Fatal("没有统计时注册通知不应带 loss")
	}
	pub.SetLossRate(func(typ media.TrackType) float32 { return float32(typ) + 0.25 })
	if !s.RegistLoss() || s.RegistLossRate(media.TrackAudio, media.SchemaRTSP) != 1.25 {
		t.Fatalf("绑定后应带 loss 且等于累计值，实际 %v", s.RegistLossRate(media.TrackAudio, media.SchemaRTSP))
	}
	pub.SetLossRate(nil)
	if s.RegistLoss() {
		t.Fatal("解除绑定后不应再带 loss")
	}
}
