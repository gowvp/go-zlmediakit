package rtp

import (
	"bytes"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// TestG711CrossFrameSampleClock 验证跨帧剩余样本按真实采样时钟连续打包。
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

// TestG711RTPUint32Rollover 验证 RTP 时间戳自然回绕时仍保留正常采样间隔。
func TestG711RTPUint32Rollover(t *testing.T) {
	maker, e := NewMaker(MakerConfig{MTU: 1400, SampleRate: 8000})
	if e != nil {
		t.Fatal(e)
	}
	base := uint64(0xffffff60) / 8
	want := []uint32{0xffffff60, 0, 160, 320}
	for i, w := range want {
		pkt := maker.Make(media.TrackAudio, make([]byte, 160), false, base+uint64(i*20))
		if got := pkt.Stamp(); got != w {
			t.Fatalf("packet %d stamp=%x want=%x", i, got, w)
		}
	}
	// Encoder's normal 20ms quantization may produce a different initial
	// residue, but unsigned inter-packet distance must remain 160 ticks.
	enc := NewG711Encoder(maker, 8000, 1, 16)
	var prev uint32
	var count int
	for i := range 4 {
		for _, pkt := range enc.Input(media.Frame{Codec: media.CodecG711A, DTS: base + uint64(i*20), PTS: base + uint64(i*20), Data: make([]byte, 160)}) {
			stamp := pkt.Stamp()
			if count > 0 && stamp-prev != 160 {
				t.Fatalf("RTP rollover delta=%d", stamp-prev)
			}
			count++
			prev = stamp
		}
	}
	if count != 4 {
		t.Fatalf("packets=%d", count)
	}
}
