package webrtc

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// TestTalkDirections 验证话筒权限取决于协商方向，不能把单向收听升级为双向。
func TestTalkDirections(t *testing.T) {
	audio, err := media.NewG711Track(media.CodecG711A, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, dir               string
		source                  bool
		active, inbound, duplex bool
	}{
		{"无音轨只收听", "recvonly", false, false, false, false},
		{"无音轨只发话", "sendrecv", false, true, true, false},
		{"双向", "sendrecv", true, true, false, true},
		{"只收听", "recvonly", true, true, false, false},
		{"只发话", "sendonly", true, true, true, false},
		{"停用", "inactive", true, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			offer := mustNormalize(t, "v=0\r\no=- 1 1 IN IP4 127.0.0.1\r\ns=-\r\nt=0 0\r\nm=audio 9 UDP/TLS/RTP/SAVPF 8\r\na=rtpmap:8 PCMA/8000/1\r\na="+tc.dir+"\r\n")
			var tracks []media.Track
			if tc.source {
				tracks = []media.Track{audio}
			}
			md := offer.MediaDescriptions[0]
			tr := chooseTrack(offer, md, tracks, Settings{PreferredCodecA: []string{"PCMA"}})
			talk := new(talkSession)
			talk.configure(tr, md, tracks)
			if tr.active != tc.active || tr.inbound != tc.inbound || tr.duplex != tc.duplex || (talk.audio != nil) != tc.active {
				t.Fatalf("收发方向不对 active=%v inbound=%v duplex=%v 选择了音轨=%v", tr.active, tr.inbound, tr.duplex, talk.audio != nil)
			}
		})
	}
}

// TestTalkSelectedTrack 让 PCMA 位于另一条音轨之后，确保话筒配置沿用实际选中的编码和索引。
func TestTalkSelectedTrack(t *testing.T) {
	chosen, err := media.NewG711Track(media.CodecG711A, nil)
	if err != nil {
		t.Fatal(err)
	}
	chosen.SetIndex(193)
	other, err := media.NewG711Track(media.CodecG711U, nil)
	if err != nil {
		t.Fatal(err)
	}
	other.SetIndex(192)
	for _, dir := range []string{"sendrecv", "sendonly"} {
		offer := mustNormalize(t, "v=0\r\no=- 1 1 IN IP4 127.0.0.1\r\ns=-\r\nt=0 0\r\nm=audio 9 UDP/TLS/RTP/SAVPF 8\r\na=rtpmap:8 PCMA/8000/1\r\na="+dir+"\r\n")
		md := offer.MediaDescriptions[0]
		tracks := []media.Track{other, chosen}
		tr := chooseTrack(offer, md, tracks, Settings{})
		talk := new(talkSession)
		talk.configure(tr, md, tracks)
		if talk.audio != tr || !tr.active || tr.duplex != (dir == "sendrecv") || tr.inbound != (dir == "sendonly") || tr.index != 193 || tr.codec != media.CodecG711A {
			t.Fatalf("%s 未沿用协商结果，方向 %s，索引 %d，编码 %s", dir, tr.direction(), tr.index, tr.codec.Name())
		}
	}
}
