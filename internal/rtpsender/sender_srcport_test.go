package rtpsender

import (
	"context"
	"net"
	"testing"
	"time"
)

// TestUDPActiveFixedSrcPort 指定源端口时应绑定该端口。
func TestUDPActiveFixedSrcPort(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	dst := pc.LocalAddr().(*net.UDPAddr)
	// 在高端口范围挑一个空闲 UDP 口作源端口
	probe, err := net.ListenPacket("udp", "127.0.0.1:30100")
	if err != nil {
		t.Skip("30100 不可用")
	}
	_ = probe.Close() // 尽力清理：探测口仅用于确认空闲
	args := Args{
		ConType: ConUDPActive, SSRC: "11", DataType: DataES,
		DstURL: "127.0.0.1", DstPort: uint16(dst.Port), SrcPort: 30100,
		PayloadType: 96, VideoMTU: 1400, ListenIP: "127.0.0.1",
	}
	s := NewSender(args, "")
	ready := make(chan uint16, 1)
	s.Start(context.Background(), nil, func(port uint16, err error) {
		if err != nil {
			t.Error(err)
		}
		ready <- port
	})
	select {
	case port := <-ready:
		if port != 30100 {
			t.Fatalf("端口=%d", port)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("超时")
	}
	s.Close()
}
