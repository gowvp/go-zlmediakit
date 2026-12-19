package media

import "testing"

// TestMuteAudioTrack 静音音轨的参数固定为官方的 AudioSpecificConfig：AAC-LC、8000Hz、单声道、16 位，创建后立刻就绪。
func TestMuteAudioTrack(t *testing.T) {
	t.Parallel()
	m, err := NewMuteAudio()
	if err != nil {
		t.Fatal(err)
	}
	info := m.Track().Info()
	if !info.Ready || info.CodecID != CodecAAC || info.SampleRate != 8000 || info.Channels != 1 || info.SampleBit != 16 {
		t.Fatalf("静音音轨参数不对: %+v", info)
	}
	if info.Frames != 0 {
		t.Fatalf("还没补过帧，帧数应为 0，得到 %d", info.Frames)
	}
}

// TestMuteAudioFeed 每 128 毫秒补一帧：视频时间戳落在同一个 128 毫秒区间里不重复补，
// 跨过区间才补一帧，补出的帧时间戳是区间序号乘 128，并且计入音轨的帧数；视频时间戳跳得很远时也只补一帧。
func TestMuteAudioFeed(t *testing.T) {
	t.Parallel()
	m, err := NewMuteAudio()
	if err != nil {
		t.Fatal(err)
	}
	steps := []struct {
		videoDTS   uint64
		wantFrame  bool
		wantDTS    uint64
		wantFrames uint64
	}{
		{0, false, 0, 0},
		{127, false, 0, 0},
		{128, true, 128, 1},
		{200, false, 0, 1},
		{255, false, 0, 1},
		{256, true, 256, 2},
		{5000, true, 39 * 128, 3},
		{5000, false, 0, 3},
	}
	for _, s := range steps {
		out := m.Feed(s.videoDTS)
		if s.wantFrame != (len(out) > 0) {
			t.Fatalf("视频 dts=%d 补帧情况不对: 期望补帧=%v，得到 %d 帧", s.videoDTS, s.wantFrame, len(out))
		}
		if s.wantFrame && out[len(out)-1].DTS != s.wantDTS {
			t.Fatalf("视频 dts=%d 补出的帧时间戳 %d，期望 %d", s.videoDTS, out[len(out)-1].DTS, s.wantDTS)
		}
		if got := m.Track().Info().Frames; got != s.wantFrames {
			t.Fatalf("视频 dts=%d 之后音轨帧数 %d，期望 %d", s.videoDTS, got, s.wantFrames)
		}
	}
}
