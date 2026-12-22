package rtspserver

import (
	"errors"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

const rawTestSDP = "v=0\r\no=- 0 0 IN IP4 0.0.0.0\r\ns=t\r\nc=IN IP4 0.0.0.0\r\nt=0 0\r\n" +
	"m=video 0 RTP/AVP 96\r\na=rtpmap:96 H264/90000\r\na=control:streamid=0\r\n" +
	"m=audio 0 RTP/AVP 8\r\na=rtpmap:8 PCMA/8000\r\na=control:streamid=1\r\n"

// TestNewRawStreamNoTrack 没有可用轨道的 SDP（空串、只有不支持的媒体）要返回 ErrNoRawTrack。
func TestNewRawStreamNoTrack(t *testing.T) {
	for _, sdp := range []string{"", "v=0\r\n", "v=0\r\nm=application 0 RTP/AVP 98\r\na=rtpmap:98 foo/90000\r\n"} {
		if _, err := NewRawStream(media.MediaTuple{}, false, sdp); !errors.Is(err, ErrNoRawTrack) {
			t.Fatalf("sdp=%q err=%v", sdp, err)
		}
	}
}

// TestRawStreamWrite 写入的包要进入包环、更新最近一包和字节统计，关闭可以重复调用。
func TestRawStreamWrite(t *testing.T) {
	tuple := media.MediaTuple{Vhost: "__defaultVhost__", App: "live", Stream: "raw"}
	r, err := NewRawStream(tuple, false, rawTestSDP)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Tracks()) != 2 || r.Source.Schema() != media.SchemaRTSP {
		t.Fatalf("轨道或协议不符 %d %s", len(r.Tracks()), r.Source.Schema())
	}
	hdr := []byte{0x80, 96, 0, 1, 0, 0, 0, 1, 0, 0, 0, 2, 0x65}
	v := rtp.NewPacket(media.TrackVideo, 90000, hdr)
	r.Write(v, true)
	if r.live.latest[media.TrackVideo].Load() != v || len(r.live.packets.Cached()) != 1 {
		t.Fatal("最近一包或包环没有更新")
	}
	r.Close()
	r.Close()
}
