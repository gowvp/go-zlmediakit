package rtpsender

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

// TestESSinkG711 能注册 G711 轨道。
func TestESSinkG711(t *testing.T) {
	var n int
	sink, err := newESSink(Args{SSRC: "9", PayloadType: 8, OnlyAudio: true, AudioMTU: 600}, func(pkts []*rtp.Packet) { n += len(pkts) })
	if err != nil {
		t.Fatal(err)
	}
	f := media.NewFactory()
	tr, err := f.NewTrack(media.CodecG711A, media.TrackParams{SampleRate: 8000, Channels: 1, SampleBit: 16}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sink.AddTrack(tr)
	sink.InputFrame(media.Frame{Codec: media.CodecG711A, DTS: 0, Data: make([]byte, 160)})
	if n == 0 {
		t.Fatal("应出包")
	}
}
