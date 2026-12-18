package rtmpmedia

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// TestWithTitle 补 title 且保留对象键。
func TestWithTitle(t *testing.T) {
	t.Parallel()
	meta, err := withTitle(rtmp.Object{"duration": 0.0})
	if err != nil {
		t.Fatal(err)
	}
	obj := meta.(rtmp.Object)
	if obj["title"] == nil || obj["duration"] == nil {
		t.Fatal("应保留 duration 并补上 title")
	}
}

// TestCodecAMFEnhanced H265、Opus 在 enhanced 下用 FourCC 数值。
func TestCodecAMFEnhanced(t *testing.T) {
	t.Parallel()
	h265 := codecAMFValue(media.CodecH265, true).(float64)
	if uint32(h265) != fourccHEVC {
		t.Fatalf("enhanced H265 videocodecid = %v", h265)
	}
	opus := codecAMFValue(media.CodecOpus, true).(float64)
	if uint32(opus) != fourccOpus {
		t.Fatalf("enhanced Opus audiocodecid = %v", opus)
	}
}

// TestLoadMetaH264AAC 标准元数据可识别两路轨道。
func TestLoadMetaH264AAC(t *testing.T) {
	t.Parallel()
	d := NewDemuxer(Config{}, nopSink{}, nil)
	ok := d.LoadMetaData(rtmp.Object{
		"videocodecid": float64(7), "audiocodecid": float64(10),
		"audiosamplerate": float64(44100), "audiosamplesize": float64(16), "stereo": false,
	})
	if !ok || len(d.Tracks()) != 2 {
		t.Fatalf("应识别音视频轨道，got ok=%v tracks=%d", ok, len(d.Tracks()))
	}
}

// nopSink 是空的 FrameSink，只用于元数据测试。
type nopSink struct{}

// OnTrack 空实现，满足 FrameSink。
func (nopSink) OnTrack(media.Track) {}

// OnFrame 空实现，满足 FrameSink。
func (nopSink) OnFrame(media.Frame) error { return nil }

// OnTracksDone 空实现，满足 FrameSink。
func (nopSink) OnTracksDone() {}
