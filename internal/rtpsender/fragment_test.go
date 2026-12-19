package rtpsender

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// TestFragmentEncoderMarkers 大包分片时只有最后一包带 marker。
func TestFragmentEncoderMarkers(t *testing.T) {
	enc, err := newFragmentEncoder("9", 96, 100, 90000)
	if err != nil {
		t.Fatal(err)
	}
	payload := make([]byte, 200)
	pkts := enc.encode(media.TrackVideo, payload, true, 100)
	if len(pkts) < 2 {
		t.Fatalf("应分多包: %d", len(pkts))
	}
	if pkts[0].Mark() {
		t.Fatal("首包不应 mark")
	}
	if !pkts[len(pkts)-1].Mark() {
		t.Fatal("末包应 mark")
	}
}
