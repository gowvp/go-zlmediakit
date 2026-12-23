package rtspserver

import (
	"errors"
	"slices"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/ring"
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

// TestRawStreamMerge 设置了合并写后，同一时间戳的包先留在缓冲里，时间戳变化时成批进环，关闭时补发剩下的包。
func TestRawStreamMerge(t *testing.T) {
	r, err := NewRawStream(media.MediaTuple{Vhost: "__defaultVhost__", App: "live", Stream: "merge"}, false, rawTestSDP)
	if err != nil {
		t.Fatal(err)
	}
	r.Merge = func() MergeConfig { return MergeConfig{} }
	write := func(seq, ts byte, key bool) {
		r.Write(rtp.NewPacket(media.TrackVideo, 90000, []byte{0x80, 96, 0, seq, 0, 1, ts, 0, 0, 0, 0, 2, 0x65}), key)
	}
	write(1, 1, true)
	write(2, 1, false)
	if n := len(r.live.packets.Cached()); n != 0 {
		t.Fatalf("同一帧还没结束就进环 %d 个包", n)
	}
	write(3, 2, false)
	if n := len(r.live.packets.Cached()); n != 2 {
		t.Fatalf("时间戳变化后环里有 %d 个包，期望 2", n)
	}
	sub := r.live.packets.Subscribe(ring.SubOptions{})
	defer sub.Close()
	r.Close()
	var got []uint16
	for item := range sub.C() {
		got = append(got, item.Data.Seq())
	}
	if !slices.Equal(got, []uint16{1, 2, 3}) {
		t.Fatalf("播放端收到 %v，期望关闭前补发剩下的包", got)
	}
}
