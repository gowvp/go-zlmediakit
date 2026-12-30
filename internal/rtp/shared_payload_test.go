package rtp

import (
	"bytes"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
	pionrtp "github.com/pion/rtp"
)

// TestSharedPacketWire 核对共享负载模式、原始网络报文模式的头部与负载一致，含16位序号和32位时钟回绕。
func TestSharedPacketWire(t *testing.T) {
	cfg := MakerConfig{MTU: 1400, Seq: 65535, SampleRate: 90000, PayloadType: 105, SSRC: 0x998877}
	old, err := NewMaker(cfg)
	if err != nil {
		t.Fatal(err)
	}
	shared, err := NewMaker(cfg)
	if err != nil {
		t.Fatal(err)
	}
	parts := [][]byte{{1, 3, 5}, {2, 4, 6}}
	stamp := uint64(1<<32)/90 + 10
	got := shared.sharedVideoPackets(parts, stamp, true)
	for i, p := range got {
		want := old.Make(media.TrackVideo, parts[i], i == 1, stamp)
		if !bytes.Equal(p.RTP(), want.RTP()) || p.WireSize() != want.WireSize() {
			t.Fatalf("wire %d mismatch", i)
		}
		var a, b pionrtp.Packet
		if err := p.ToPion(&a); err != nil {
			t.Fatal(err)
		}
		if err := want.ToPion(&b); err != nil {
			t.Fatal(err)
		}
		if a.SequenceNumber != b.SequenceNumber || a.Timestamp != b.Timestamp || a.SSRC != b.SSRC || a.PayloadType != b.PayloadType || a.Marker != b.Marker || !bytes.Equal(a.Payload, b.Payload) {
			t.Fatalf("pion header %d mismatch", i)
		}
		if &a.Payload[0] != &parts[i][0] {
			t.Fatal("shared payload unexpectedly copied")
		}
	}
}
