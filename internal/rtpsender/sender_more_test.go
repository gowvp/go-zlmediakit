package rtpsender

import (
	"context"
	"net"
	"strconv"
	"sync"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

// TestSenderInvalidConType 非法连接类型应报错。
func TestSenderInvalidConType(t *testing.T) {
	s := NewSender(Args{ConType: 99, SSRC: "1"}, "")
	done := make(chan error, 1)
	s.Start(context.Background(), nil, func(_ uint16, err error) { done <- err })
	if err := <-done; err == nil {
		t.Fatal("应失败")
	}
}

// TestSenderDataTS 真实封装 H264，核实 TS 按 188 字节切包且负载类型使用 MP2T。
func TestSenderDataTS(t *testing.T) {
	var packets []*rtp.Packet
	sink, err := newPSSink(Args{DataType: DataTS, SSRC: "1", PayloadType: 96, VideoMTU: 1500}, func(p []*rtp.Packet) {
		packets = append(packets, p...)
	})
	if err != nil {
		t.Fatal(err)
	}
	if !sink.AddTrack(media.NewH264Track(nil, nil, nil)) {
		t.Fatal("未接受视频轨")
	}
	if !sink.InputFrame(media.Frame{Codec: media.CodecH264, DTS: 40, Data: []byte{0, 0, 0, 1, 0x65, 0x88}, Prefix: 4}) {
		t.Fatal("未接受视频帧")
	}
	sink.Flush()
	if len(packets) == 0 {
		t.Fatal("没有生成 TS 包")
	}
	for _, p := range packets {
		if p.RTP()[1]&127 != 33 || len(p.Payload())%188 != 0 || p.Payload()[0] != 0x47 {
			t.Fatalf("TS 报文异常 %x", p.RTP())
		}
	}
}

// TestOnlyAudioRejectsVideo 只发音频时，PS 和 TS 也必须在登记轨道前排除视频。
func TestOnlyAudioRejectsVideo(t *testing.T) {
	for _, format := range []DataType{DataPS, DataTS} {
		s := NewSender(Args{DataType: format, SSRC: "1", OnlyAudio: true, VideoMTU: 1400}, "")
		if err := s.initSink(); err != nil {
			t.Fatal(err)
		}
		if s.AddTrack(media.NewH264Track(nil, nil, nil)) {
			t.Errorf("只发音频时仍然接受视频轨，封装类型 %d", format)
		}
	}
}

// TestRTCPConcurrentStop 让被动 UDP 打洞和停止同时发生，控制端口必须随 RTP 端口释放。
func TestRTCPConcurrentStop(t *testing.T) {
	args := Args{SSRC: "1", ConType: ConUDPPassive, UDPRtcpTimeout: true, ListenIP: "127.0.0.1"}
	s := NewSender(args, "")
	t.Cleanup(s.Close)
	port, err := s.start(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	peer, err := net.Dial("udp4", net.JoinHostPort(args.ListenIP, strconv.Itoa(int(port))))
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	if _, err := peer.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Go(s.Close)
	wg.Go(s.Close)
	wg.Wait()
	for _, p := range []uint16{port, port + 1} {
		conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP(args.ListenIP), Port: int(p)})
		if err != nil {
			t.Fatal(err)
		}
		if err := conn.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
