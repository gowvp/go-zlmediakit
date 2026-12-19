package media

import (
	"os"
	"testing"
)

// TestExtendedAudioTracks 校验 L16 沿用会话参数、MP2 从第一帧学习真实音频参数。
func TestExtendedAudioTracks(t *testing.T) {
	for _, id := range []CodecID{CodecL16, CodecMP2A} {
		tr, err := NewFactory().NewTrack(id, TrackParams{SampleRate: 8000, Channels: 1}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !tr.Ready() {
			t.Fatal("音频轨应立即就绪")
		}
		data, err := os.ReadFile("../../testdata/media/ext-mp2.audio")
		if err != nil {
			t.Fatal(err)
		}
		if id == CodecL16 {
			data = []byte{0, 1}
		}
		frames, err := tr.Input(Frame{Codec: id, Data: data})
		if err != nil || len(frames) != 1 {
			t.Fatalf("音频输出 %d, %v", len(frames), err)
		}
		info := tr.Info()
		rate, ch := 8000, 1
		if id == CodecMP2A {
			rate, ch = 48000, 2
		}
		if info.SampleRate != rate || info.Channels != ch || info.SampleBit != 16 || info.Frames != 1 {
			t.Fatalf("轨道参数错误 %+v", info)
		}
	}
}

// TestJPEGTrackReady 先读尺寸再用两帧间隔计算帧率，就绪后的下一帧才会转发。
func TestJPEGTrackReady(t *testing.T) {
	tr, err := NewFactory().NewTrack(CodecJPEG, TrackParams{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile("../../testdata/media/ext-jpeg.jpg")
	if err != nil {
		t.Fatal(err)
	}
	for i := range 4 {
		frames, err := tr.Input(Frame{Codec: CodecJPEG, Data: data, DTS: uint64(i * 40)})
		if err != nil || tr.Ready() != (i >= 2) || len(frames) != i/3 {
			t.Fatalf("第 %d 帧状态不符，%v", i, err)
		}
	}
	info := tr.Info()
	if info.Width != 96 || info.Height != 64 || info.FPS != 25 || info.KeyFrames != 1 {
		t.Fatalf("JPEG 轨道 %+v", info)
	}
}
