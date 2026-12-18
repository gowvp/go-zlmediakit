package media

import (
	"errors"
	"testing"
)

// newTestPublisher 创建带假时钟的 Publisher，并返回记录器。
func newTestPublisher(t *testing.T, cfg SinkConfig) (*Publisher, *sinkRec) {
	t.Helper()
	clk := newFakeClock()
	rec := &sinkRec{clk: clk}
	return NewPublisher(NewSink(cfg, rec.handler(), clk.now), nil, clk.now), rec
}

// TestPublisherVideoAudio 声明 H264 与 G711A 后输入真实码流，两路轨道都就绪，帧全部发出。
func TestPublisherVideoAudio(t *testing.T) {
	p, rec := newTestPublisher(t, testSinkConfig())
	if ok, err := p.InitVideo(PublisherVideo{Codec: CodecH264}); !ok || err != nil {
		t.Fatalf("InitVideo = %v %v", ok, err)
	}
	if ok, err := p.InitAudio(PublisherAudio{Codec: CodecG711A, SampleRate: 8000, Channels: 1, SampleBit: 16}); !ok || err != nil {
		t.Fatalf("InitAudio = %v %v", ok, err)
	}
	for _, f := range h264Config(t) {
		if _, err := p.InputH264(f.Data, f.DTS+1, 0); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := p.InputAudio(make([]byte, 160), 5); err != nil {
		t.Fatal(err)
	}
	if len(rec.all) != 1 || len(rec.all[0]) != 2 {
		t.Fatalf("all=%v", rec.all)
	}
}

// TestPublisherInitErrors 未知编码返回错误；InputAudio 没有 InitAudio 返回 ErrBadAudioCodec；重复视频轨被拒绝。
func TestPublisherInitErrors(t *testing.T) {
	p, rec := newTestPublisher(t, testSinkConfig())
	if _, err := p.InitVideo(PublisherVideo{Codec: CodecID(250)}); err == nil {
		t.Error("未知视频编码应报错")
	}
	if _, err := p.InitAudio(PublisherAudio{Codec: CodecID(250)}); err == nil {
		t.Error("未知音频编码应报错")
	}
	if _, err := p.InputAudio([]byte{1}, 1); !errors.Is(err, ErrBadAudioCodec) {
		t.Errorf("err = %v", err)
	}
	if ok, err := p.InitVideo(PublisherVideo{Codec: CodecH264}); !ok || err != nil {
		t.Fatal("首个视频轨应被接受")
	}
	if ok, err := p.InitVideo(PublisherVideo{Codec: CodecH265}); ok || err != nil {
		t.Error("重复视频轨应被拒绝")
	}
	if len(rec.frames) != 0 {
		t.Errorf("没有输入帧，却发出了 %d 帧", len(rec.frames))
	}
}

// TestPublisherAutoStamp dts 为 0 时用经过的时间，pts 为 0 时等于 dts。
func TestPublisherAutoStamp(t *testing.T) {
	p, rec := newTestPublisher(t, testSinkConfig())
	if _, err := p.InitVideo(PublisherVideo{Codec: CodecH264}); err != nil {
		t.Fatal(err)
	}
	if err := p.AddTrackCompleted(); err != nil {
		t.Fatal(err)
	}
	fr := h264Config(t)
	rec.clk.advance(250 * 1e6)
	for _, f := range fr {
		if _, err := p.InputH264(f.Data, 0, 0); err != nil {
			t.Fatal(err)
		}
	}
	if len(rec.frames) == 0 {
		t.Fatal("没有帧发出")
	}
	for _, f := range rec.frames {
		if f.Codec != CodecH264 {
			continue // 静音 AAC 帧的时间戳由序号决定
		}
		if f.DTS < 250 || f.PTS != f.DTS {
			t.Errorf("dts=%d pts=%d", f.DTS, f.PTS)
		}
	}
}

// TestPublisherAAC 带 ADTS 头与不带头两种输入。
func TestPublisherAAC(t *testing.T) {
	p, rec := newTestPublisher(t, testSinkConfig())
	if ok, err := p.InitAudio(PublisherAudio{Codec: CodecAAC}); !ok || err != nil {
		t.Fatalf("InitAudio = %v %v", ok, err)
	}
	if err := p.AddTrackCompleted(); err != nil {
		t.Fatal(err)
	}
	if _, err := p.InputAAC(muteADTS[adtsHeaderLen:], 10, muteADTS[:adtsHeaderLen]); err != nil {
		t.Fatal(err)
	}
	if _, err := p.InputAAC(muteADTS, 0, nil); err != nil {
		t.Fatal(err)
	}
	if len(rec.frames) != 2 || rec.frames[0].Prefix != adtsHeaderLen {
		t.Fatalf("frames=%d", len(rec.frames))
	}
}

// TestPublisherH265 H265 入口使用 H265 编码。
func TestPublisherH265(t *testing.T) {
	p, rec := newTestPublisher(t, testSinkConfig())
	if ok, err := p.InitVideo(PublisherVideo{Codec: CodecH265}); !ok || err != nil {
		t.Fatalf("InitVideo = %v %v", ok, err)
	}
	if _, err := p.InputH265([]byte{0, 0, 1, 0x40, 1}, 1, 1); err != nil {
		t.Fatal(err)
	}
	if len(rec.frames) != 0 {
		t.Errorf("参数集不全，不应发出帧，实际 %d", len(rec.frames))
	}
}

// TestAnnexBPrefix 起始码长度识别。
func TestAnnexBPrefix(t *testing.T) {
	cases := []struct {
		in   []byte
		want int
	}{{[]byte{0, 0, 0, 1, 9}, 4}, {[]byte{0, 0, 1, 9}, 3}, {[]byte{1, 2, 3, 4}, 0}, {nil, 0}, {[]byte{0, 0}, 0}}
	for _, c := range cases {
		if got := annexBPrefix(c.in); got != c.want {
			t.Errorf("%v = %d, want %d", c.in, got, c.want)
		}
	}
}

// TestSinkMuteTrackInfo 静音补出的 AAC 轨道参数与官方版一致：8000Hz、单声道、16 位、已就绪（金样 TestMedia_videoOnlyTracks）。
func TestSinkMuteTrackInfo(t *testing.T) {
	cfg := testSinkConfig()
	s, rec := newTestSink(t, cfg, CodecH264)
	feedAll(t, s, h264Config(t)[:3])
	rec.clk.advance(cfg.WaitAddTrack + 1)
	feedAll(t, s, h264Config(t)[3:4])
	var got *TrackInfo
	for _, tr := range s.Tracks(true) {
		if tr.Codec() == CodecAAC {
			i := tr.Info()
			got = &i
		}
	}
	if got == nil || got.SampleRate != 8000 || got.Channels != 1 || got.SampleBit != 16 || !got.Ready {
		t.Fatalf("静音轨参数 = %+v", got)
	}
}
