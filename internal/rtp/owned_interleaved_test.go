package rtp

import (
	"bytes"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// TestTrackOwnsInterleavedStorage 验证接管独占交织帧时字节与时间戳等价且长度非法会拒绝。
func TestTrackOwnsInterleavedStorage(t *testing.T) {
	payload := []byte{0x80, 96, 0, 1, 0, 0, 0x2c, 0x10, 1, 2, 3, 4, 9, 9}
	wire := append([]byte{'$', 42, 0, byte(len(payload))}, payload...)
	a, b := NewTrack(10, nil), NewTrack(10, nil)
	old, err := a.Input(media.TrackVideo, 90000, payload)
	if err != nil || old == nil {
		t.Fatal(err)
	}
	got, err := b.InputOwnedInterleaved(media.TrackVideo, 90000, wire)
	if err != nil || got == nil {
		t.Fatal(err)
	}
	if &got.Data[0] != &wire[0] || !bytes.Equal(got.Data, old.Data) || got.NtpStamp != old.NtpStamp {
		t.Fatal("not equivalent owned RTP")
	}
	bad := bytes.Clone(got.Data)
	bad[3]--
	if _, err := b.InputOwnedInterleaved(media.TrackVideo, 90000, bad); err == nil {
		t.Fatal("invalid length accepted")
	}
}
