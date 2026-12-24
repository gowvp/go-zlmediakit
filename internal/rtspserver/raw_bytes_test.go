package rtspserver

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

// TestRawStream_WriteTracksBytes 覆盖：RawStream.Write 必须调用 Source.AddBytes 累计直通流的字节数，
// 确保客户端拉直通流时 getMediaList 的 bytesSpeed / totalBytes 正常累加。
func TestRawStream_WriteTracksBytes(t *testing.T) {
	t.Parallel()
	sdp := "v=0\r\nm=video 0 RTP/AVP 96\r\na=rtpmap:96 H264/90000\r\na=control:trackID=0\r\n"
	raw, err := NewRawStream(media.MediaTuple{Vhost: "__defaultVhost__", App: "live", Stream: "raw_bytes"}, false, sdp)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()

	payload := []byte{0x24, 0x00, 0x00, 0x0c, 0x80, 0x60, 0x00, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00}
	pkt := rtp.NewPacket(media.TrackVideo, 90000, payload)

	raw.Write(pkt, true)
	if got := raw.Source.TotalBytes(media.TrackVideo); got != uint64(len(pkt.RTP())) {
		t.Fatalf("Source.TotalBytes() = %d, 期望 %d", got, len(pkt.RTP()))
	}
}
