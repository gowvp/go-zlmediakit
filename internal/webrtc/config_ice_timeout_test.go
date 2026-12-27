package webrtc

import (
	"context"
	"net"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/pion/ice/v4"
	"github.com/pion/stun/v3"
	pion "github.com/pion/webrtc/v4"
)

const (
	// 对端每 200 毫秒发保活，在最短一秒的断线窗口内能看到多次探测。
	iceProbeInterval = 200 * time.Millisecond
	// 允许本机调度和回调延迟，仍要能区分一秒和三秒两个档位。
	iceProbeSlack = 300 * time.Millisecond
)

// iceProbeConn 只拦截真实回环套接字收到的 STUN，保留其他报文的原始收发路径。
type iceProbeConn struct {
	net.PacketConn
	drop     atomic.Bool
	dropped  atomic.Int32
	accepted atomic.Int32
	last     atomic.Pointer[time.Time]
}

// ReadFrom 每包检查一次类型，记录最后实际交给 ICE 的时间，用于计算无数据时长。
func (c *iceProbeConn) ReadFrom(b []byte) (int, net.Addr, error) {
	for {
		n, addr, err := c.PacketConn.ReadFrom(b)
		if err != nil {
			return n, addr, err
		}
		if stun.IsMessage(b[:n]) {
			if c.drop.Load() {
				c.dropped.Add(1)
				continue
			}
			c.accepted.Add(1)
		}
		now := time.Now()
		c.last.Store(&now)
		return n, addr, nil
	}
}

// iceProbe 保存一次协商的实际连接和首次断线事件，避免用媒体层超时推断 ICE。
type iceProbe struct {
	pc           *pion.PeerConnection
	conn         *iceProbeConn
	disconnected chan time.Duration
}

// TestConfigICETimeout 同时建立三路空闲数据通道，两路只丢 STUN，一路保持正常。
// 每个会话用独立的回环端口，不发送媒体，也不启动播放器的空闲定时器。
func TestConfigICETimeout(t *testing.T) {
	cfg := config.New()
	file := filepath.Join(t.TempDir(), "config.ini")
	var probes []*iceProbe
	for _, seconds := range []string{"1", "3", "1"} {
		if _, err := cfg.Update(map[string]string{"rtc.iceSessionTimeoutSec": seconds}, nil, file); err != nil {
			t.Fatal(err)
		}
		probes = append(probes, connectICEProbe(t, cfg.Snapshot()))
	}
	control := probes[2]
	before := control.conn.accepted.Load()
	for _, p := range probes[:2] {
		p.conn.drop.Store(true)
	}
	for i, limit := range []time.Duration{time.Second, 3 * time.Second} {
		p := probes[i]
		select {
		case elapsed := <-p.disconnected:
			// 服务端按半个超时周期轮询，断线应落在阈值之后的第一个周期内。
			lost := p.conn.dropped.Load()
			t.Logf("阈值 %v，最后收包到断线 %v，丢弃 STUN %d", limit, elapsed, lost)
			if lost == 0 || elapsed < limit || elapsed > limit+limit/2+iceProbeSlack {
				t.Fatal("断线时间或丢包不符合预期")
			}
		case <-time.After(2*limit + iceProbeSlack):
			t.Fatalf("配置 %v 未收到断线事件，已丢弃 STUN %d，实际 %v", limit, p.conn.dropped.Load(), p.pc.ICEConnectionState())
		}
	}
	got := control.conn.accepted.Load() - before
	if got == 0 || len(control.disconnected) != 0 || control.pc.ICEConnectionState() != pion.ICEConnectionStateConnected {
		t.Fatalf("正常对照异常，接收 STUN %d，状态 %v", got, control.pc.ICEConnectionState())
	}
	t.Logf("正常对照实收 STUN %d，仍连接", got)
}

// connectICEProbe 使用服务端的共享端口实现和真实应答流程，按配置快照创建会话。
func connectICEProbe(t *testing.T, snap *config.Snapshot) *iceProbe {
	t.Helper()
	socket, err := net.ListenPacket("udp4", feedbackHost+":0")
	if err != nil {
		t.Fatal(err)
	}
	conn := &iceProbeConn{PacketConn: socket}
	udp := ice.NewUDPMuxDefault(ice.UDPMuxParams{UDPConn: conn})
	t.Cleanup(func() {
		if err := udp.Close(); err != nil {
			t.Error(err)
		}
	})
	m := &Manager{udp: udp}
	server, err := m.peer(LoadSettings(snap), false, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := server.Close(); err != nil {
			t.Error(err)
		}
	})
	p := &iceProbe{pc: server, conn: conn, disconnected: make(chan time.Duration, 1)}
	server.OnICEConnectionStateChange(p.state)
	client := iceProbeClient(t)
	feedbackConnect(t, client, func(offer string) (string, string, error) {
		if err := server.SetRemoteDescription(pion.SessionDescription{Type: pion.SDPTypeOffer, SDP: offer}); err != nil {
			return "", "", err
		}
		ctx, cancel := context.WithTimeout(t.Context(), feedbackTimeout)
		defer cancel()
		if _, err := (&player{ctx: ctx, pc: server}).localAnswer(); err != nil {
			return "", "", err
		}
		return "", server.LocalDescription().SDP, nil
	})
	return p
}

// iceProbeClient 只向回环地址建链，保活周期固定，避免对端默认值长于测试中的断线阈值。
func iceProbeClient(t *testing.T) *pion.PeerConnection {
	t.Helper()
	var se pion.SettingEngine
	se.SetIncludeLoopbackCandidate(true)
	se.SetIPFilter(net.IP.IsLoopback)
	se.SetNetworkTypes([]pion.NetworkType{pion.NetworkTypeUDP4})
	se.SetICETimeouts(clientTimeout, 2*clientTimeout, iceProbeInterval)
	pc, err := pion.NewAPI(pion.WithSettingEngine(se)).NewPeerConnection(pion.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := pc.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := pc.CreateDataChannel("local", nil); err != nil {
		t.Fatal(err)
	}
	return pc
}

// state 只记录首次断线。没有收到数据就无法建链，因此断线时已有最后收包时间。
func (p *iceProbe) state(state pion.ICEConnectionState) {
	if state != pion.ICEConnectionStateDisconnected {
		return
	}
	select {
	case p.disconnected <- time.Since(*p.conn.last.Load()):
	default:
	}
}
