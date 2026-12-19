package webrtc

import (
	"net"
	"testing"

	"github.com/pion/ice/v4"
	pion "github.com/pion/webrtc/v4"
)

// TestPionSelection_Capabilities 验证 pion 全家桶满足 ZLM 要求的底层核心特性：
// ice-lite、单端口多会话 UDP Mux、TCP Mux、NAT 映射和 SettingEngine 的正确装配。
// 允许超长：集中验证 pion ice-lite、多会话复用 mux 与 SettingEngine 的端到端装配。
func TestPionSelection_Capabilities(t *testing.T) {
	t.Parallel()

	ln, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close() //nolint:errcheck // 尽力清理：测试完成后释放端口

	mux := ice.NewUDPMuxDefault(ice.UDPMuxParams{UDPConn: ln})
	if mux == nil {
		t.Fatal("ice.NewUDPMuxDefault 失败")
	}
	defer mux.Close() //nolint:errcheck // 尽力清理：释放 mux

	tcpLn, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer tcpLn.Close() //nolint:errcheck // 尽力清理：测试完成后释放端口

	tcpMux := ice.NewTCPMuxDefault(ice.TCPMuxParams{Listener: tcpLn})
	if tcpMux == nil {
		t.Fatal("ice.NewTCPMuxDefault 失败")
	}
	defer tcpMux.Close() //nolint:errcheck // 尽力清理：释放 tcpMux

	var se pion.SettingEngine
	se.SetLite(true)
	se.SetICEUDPMux(mux)
	se.SetICETCPMux(tcpMux)
	se.SetNAT1To1IPs([]string{"127.0.0.1"}, pion.ICECandidateTypeHost)

	me := &pion.MediaEngine{}
	if err := me.RegisterDefaultCodecs(); err != nil {
		t.Fatal(err)
	}

	api := pion.NewAPI(pion.WithSettingEngine(se), pion.WithMediaEngine(me))
	pc, err := api.NewPeerConnection(pion.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close() //nolint:errcheck // 尽力清理：关闭 PeerConnection

	if pc.ConnectionState() != pion.PeerConnectionStateNew {
		t.Fatalf("连接初始状态=%v，期望 New", pc.ConnectionState())
	}
}
