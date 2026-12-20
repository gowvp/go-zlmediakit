package rtspserver

import (
	"bytes"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtsp"
)

// TestBridgeCodec 用静态负载验证没有 rtpmap 时的选轨，错误编码不能混入同类型轨道。
func TestBridgeCodec(t *testing.T) {
	s := &session{stream: &live{}}
	if err := s.sendFrame(media.Frame{Codec: media.CodecAAC}); err != nil {
		t.Fatal(err)
	}
	srv := NewServer(ServerConfig{AudioMTU: 600})
	desc := rtsp.ParseSDP("m=audio 0 RTP/AVP 8\r\na=control:trackID=0\r\n").AvailableTracks()[0]
	if err := srv.packetizer(s.stream, desc); err != nil {
		t.Fatal(err)
	}
	data := bytes.Repeat([]byte{0x55}, 160)
	for _, codec := range []media.CodecID{media.CodecAAC, media.CodecG711U} {
		if err := s.sendFrame(media.Frame{Codec: codec, Data: data}); err != nil {
			t.Fatal(err)
		}
		if s.stream.latest[media.TrackAudio].Load() != nil {
			t.Fatalf("混入了 %s", codec.Name())
		}
	}
	if err := s.sendFrame(media.Frame{Codec: media.CodecG711A, Data: data}); err != nil {
		t.Fatal(err)
	}
	p := s.stream.latest[media.TrackAudio].Load()
	if p == nil || p.RTP()[1] != 8 || !bytes.Equal(p.Payload(), data) {
		t.Fatal("PCMA 的负载类型或采样数据错误")
	}
}
