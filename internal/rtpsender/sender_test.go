package rtpsender

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// TestUDPActiveSend 主动 UDP 模式能把分片 RTP 发到本地 UDP 口。
// 允许超长：需要异步建立UDP监听并发送分片RTP帧完整流程。
func TestUDPActiveSend(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()

	dst := pc.LocalAddr().(*net.UDPAddr)
	args := Args{
		ConType: ConUDPActive, DataType: DataES, SSRC: "100",
		DstURL: "127.0.0.1", DstPort: uint16(dst.Port),
		PayloadType: 96, VideoMTU: 1400, AudioMTU: 600,
		ListenIP: "::",
	}
	s := NewSender(args, "30000-35000")
	defer s.Close()
	done := make(chan struct{})
	s.Start(context.Background(), nil, func(port uint16, err error) {
		if err != nil {
			t.Error(err)
		}
		s.AddTrack(media.NewH264Track(nil, nil, nil))
		s.AddTrackCompleted()
		payload := []byte{0, 0, 0, 1, 0x65, 0x88}
		s.InputFrame(media.Frame{Codec: media.CodecH264, DTS: 40, Data: payload, Prefix: 4})
		s.Flush()
		close(done)
	})
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("超时")
	}
	buf := make([]byte, 2048)
	if err := pc.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	n, _, err := pc.ReadFrom(buf)
	const rtpHeaderSize = 12
	if err != nil || n != rtpHeaderSize+2 || buf[12] != 0x65 {
		t.Fatalf("未收到 RTP: n=%d err=%v", n, err)
	}
}
