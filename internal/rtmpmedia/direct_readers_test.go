package rtmpmedia

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// TestStream_DirectReadersIncludesRawRTSP 覆盖：directReaders 必须将直通原始 RTSP 输出上的观众算进总人数，
// 避免只有直通 RTSP 观众时误触发无人观看或在 auto_close=1 时被误关流。
func TestStream_DirectReadersIncludesRawRTSP(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	s := newStream(NewRegistry(cfg), "live/direct_readers", cfg)
	tuple := media.MediaTuple{Vhost: "__defaultVhost__", App: "live", Stream: "direct_readers"}
	s.mediaSrc = media.NewSource(media.SchemaRTMP, tuple, false, nil)

	rawSrc := media.NewSource(media.SchemaRTSP, tuple, false, nil)
	s.setRawRTSP(rawSrc, func() {})

	if got := s.directReaders(); got != 0 {
		t.Fatalf("初始直通读者应为 0，实际 %d", got)
	}

	rawSrc.AddReader()
	if got := s.directReaders(); got != 1 {
		t.Fatalf("添加直通读者后 directReaders 应为 1，实际 %d", got)
	}
}

// TestPublisher_DetachProxyRTSP 覆盖：直通开启且 resetWhenRePlay=0 时上游断开，
// DetachProxy 必须调用 closeRaw 并注销直通 RTSP 源，断开旧观众并避免泄露。
func TestPublisher_DetachProxyRTSP(t *testing.T) {
	t.Parallel()
	mr := media.NewRegistry(nil)
	cfg := testConfig()
	reg := NewServiceRegistry(func() Config { return cfg }, Services{Media: mr})
	pub, err := reg.PublishProxy(media.MediaTuple{Vhost: "__defaultVhost__", App: "live", Stream: "detach_rtsp"}, "", media.ProtocolOption{}, func() {})
	if err != nil {
		t.Fatal(err)
	}
	pub.replay.waiting = true
	s := pub.stream

	closed := false
	rawSrc := media.NewSource(media.SchemaRTSP, s.mediaSrc.Tuple(), false, nil)
	if err := mr.Register(rawSrc); err != nil {
		t.Fatal(err)
	}
	s.setRawRTSP(rawSrc, func() { closed = true })

	if !pub.DetachProxy(media.SchemaRTSP) {
		t.Fatal("DetachProxy 应返回 true")
	}
	if !closed {
		t.Fatal("DetachProxy 应当调用 closeRaw 关闭直通源")
	}
	if mr.Find("rtsp", "__defaultVhost__", "live", "detach_rtsp") != nil {
		t.Fatal("DetachProxy 应当注销已登记的直通 RTSP 源")
	}
}
