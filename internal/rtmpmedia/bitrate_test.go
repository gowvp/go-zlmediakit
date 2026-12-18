package rtmpmedia

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// TestMetaBitRate 元数据里的码率（kbit/s）换成轨道码率（bit/s，乘 1024）；缺失、非数字、负数按没声明处理，超大值按上限算。
func TestMetaBitRate(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		in   any
		want int
	}{
		{"缺失", nil, 0},
		{"字符串", "800", 0},
		{"负数", -5.0, 0},
		{"零", 0.0, 0},
		{"正常", 800.0, 800 << 10},
		{"带小数取整", 800.9, 800 << 10},
		{"超大值按上限", 1e12, maxMetaBitRateKbps << 10},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := metaBitRate(c.in); got != c.want {
				t.Fatalf("metaBitRate(%v) = %d，期望 %d", c.in, got, c.want)
			}
		})
	}
}

// TestAddTrackToMeta_bitRate 轨道有码率就写 videodatarate、audiodatarate（右移 10 位），没有就不写这两个字段。
func TestAddTrackToMeta_bitRate(t *testing.T) {
	t.Parallel()
	v, err := media.NewG711Track(media.CodecG711A, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := media.NewH264Track(nil, nil, nil)
	meta := map[string]any{}
	addTrackToMeta(meta, h, false)
	addTrackToMeta(meta, v, false)
	if _, ok := meta["videodatarate"]; ok {
		t.Fatalf("没有码率时不应写 videodatarate: %v", meta)
	}
	if _, ok := meta["audiodatarate"]; ok {
		t.Fatalf("没有码率时不应写 audiodatarate: %v", meta)
	}
	h.SetBitRate(800<<10 + 17)
	v.SetBitRate(64 << 10)
	addTrackToMeta(meta, h, false)
	addTrackToMeta(meta, v, false)
	if meta["videodatarate"] != 800.0 || meta["audiodatarate"] != 64.0 {
		t.Fatalf("码率字段不对: videodatarate=%v audiodatarate=%v", meta["videodatarate"], meta["audiodatarate"])
	}
}

// TestDemuxer_bitRateFromMeta 元数据里声明的 videodatarate、audiodatarate 带到轨道上，供后面重建元数据和录制使用。
func TestDemuxer_bitRateFromMeta(t *testing.T) {
	t.Parallel()
	sink := &collectSink{}
	d := NewDemuxer(Config{}, sink, nil)
	ok := d.LoadMetaData(rtmp.Object{
		"videocodecid": 7.0, "videodatarate": 800.0,
		"audiocodecid": 10.0, "audiodatarate": 128.0, "audiosamplerate": 44100.0, "audiosamplesize": 16.0,
	})
	if !ok || len(sink.tracks) != 2 {
		t.Fatalf("应建出两路轨道，ok=%v tracks=%d", ok, len(sink.tracks))
	}
	want := map[media.TrackType]int{media.TrackVideo: 800 << 10, media.TrackAudio: 128 << 10}
	for _, tr := range sink.tracks {
		bt, isBR := tr.(media.BitRateTrack)
		if !isBR || bt.BitRate() != want[tr.Codec().TrackType()] {
			t.Fatalf("%s 轨道码率不对: %v", tr.Codec().Name(), tr)
		}
	}
}
