package rtp

import (
	"bytes"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"testing"
)

func TestG711CrossFrameSampleClock(t *testing.T) {
	maker, e := NewMaker(MakerConfig{MTU: 1400, SampleRate: 8000})
	if e != nil {
		t.Fatal(e)
	}
	enc := NewG711Encoder(maker, 8000, 1, 16)
	var src, out []byte
	count := 0
	for i := range 5 {
		p := bytes.Repeat([]byte{byte(i)}, 1024)
		src = append(src, p...)
		for _, pkt := range enc.Input(media.Frame{Codec: media.CodecG711A, PTS: uint64(i * 128), DTS: uint64(i * 128), Data: p}) {
			if pkt.Stamp() != uint32(count*160) {
				t.Fatalf("packet %d timestamp=%d", count, pkt.Stamp())
			}
			out = append(out, pkt.Payload()...)
			count++
		}
	}
	if count != 32 || len(out) != 5120 || !bytes.Equal(src, out) {
		t.Fatalf("sample loss/order count=%d bytes=%d", count, len(out))
	}
}
