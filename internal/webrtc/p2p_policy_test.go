package webrtc

import (
	"context"
	"crypto/rand"
	"net"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/pion/turn/v5"
	pion "github.com/pion/webrtc/v4"
)

type policyRoom struct {
	rooms *RoomManager
	turn  *turn.Server
	key   string
}

// TestP2PPolicy 每个用例独占一个本地 TURN 和信令端口，避免用其他会话的分配冒充当前链路。
func TestP2PPolicy(t *testing.T) {
	for _, tc := range []struct {
		name, caller, host string
		ok                 bool
	}{
		{"Relay", "1", "1", true}, {"Direct", "2", "2", true}, {"All", "0", "0", true},
		{"RelayCaller", "1", "0", true}, {"RelayHost", "0", "1", true},
		{"Conflict", "1", "2", false}, {"ReverseConflict", "2", "1", false},
		{"BadCredentials", "1", "1", false}, {"NoServer", "1", "1", false}, {"NoRemoteRelay", "1", "0", false},
		{"RemoteRelayAll", "1", "0", true}, {"RemoteRelay", "1", "1", true}, {"InvalidServer", "1", "1", false},
		{"Timeout", "1", "1", false}, {"Disconnect", "1", "1", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			room := startPolicyRoom(t, tc.host, tc.name)
			p := room.connect(t, tc.caller, tc.ok, tc.name == "Timeout")
			if tc.ok {
				room.checkSelected(t, p, tc.host, tc.caller)
			}
			if tc.name == "Disconnect" {
				if err := room.rooms.DeleteKeeper(t.Context(), room.key); err != nil {
					t.Fatal(err)
				}
				select {
				case <-p.ctx.Done():
				case <-time.After(signalTimeout):
					t.Fatal("注销被叫后主叫仍然在线")
				}
			}
			p.close()
			room.waitRelease(t)
			if tc.name == "Relay" {
				again := room.connect(t, tc.caller, true, false)
				room.checkSelected(t, again, tc.host, tc.caller)
				again.close()
				room.waitRelease(t)
			}
		})
	}
}

// startPolicyRoom 用随机凭据隔离本次测试，在真服务上观察鉴权失败和分配释放。
// 允许超长：TURN、房间和注册应答共用临时凭据，在同一处管理生命周期可以避免把凭据传出测试。
func startPolicyRoom(t *testing.T, policy, mode string) policyRoom {
	t.Helper()
	udp, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := udp.LocalAddr().(*net.UDPAddr).Port
	if err := udp.Close(); err != nil {
		t.Fatal(err)
	}
	username, pwd := rand.Text(), rand.Text()
	server, err := listenTURN("127.0.0.1", Settings{IcePort: uint16(port), IceUfrag: username, IcePwd: pwd, EnableTurn: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := server.Close(); err != nil {
			t.Error(err)
		}
	})
	switch mode {
	case "BadCredentials":
		pwd = rand.Text()
	case "NoServer", "NoRemoteRelay":
		port = 0
	}
	cfg := policyConfig(t, map[string]string{KeyIceTransportPolicy: policy, KeyIceUfrag: username, KeyIcePwd: pwd, KeyIcePort: strconv.Itoa(port), KeyEnableTurn: "1"})
	rooms := NewRoomManager(t.Context(), cfg)
	rooms.Media = RoomMedia{RTC: &Manager{cfg: cfg}, Registry: media.NewRegistry(func() media.RegistryConfig { return media.RegistryConfigFrom(cfg.Snapshot()) })}
	srv := httptest.NewServer(rooms)
	t.Cleanup(srv.Close)
	key := strings.TrimPrefix(srv.URL, "http://")
	if err := rooms.AddKeeper(t.Context(), key, "host", false); err != nil {
		t.Fatal(err)
	}
	// 被叫已经取得正确的服务，仅改变后续主叫注册得到的地址。
	if mode == "RemoteRelay" || mode == "RemoteRelayAll" || mode == "InvalidServer" {
		update := map[string]string{KeyIcePort: "0"}
		if mode == "InvalidServer" {
			update = map[string]string{KeyExternIP: "["}
		}
		if _, err := cfg.Update(update, nil, filepath.Join(t.TempDir(), "room.ini")); err != nil {
			t.Fatal(err)
		}
	}
	return policyRoom{rooms: rooms, turn: server, key: key}
}

// policyConfig 让双方使用独立配置，主叫只能从房间取得 TURN 凭据。
func policyConfig(t *testing.T, values map[string]string) *config.Config {
	t.Helper()
	cfg := config.New()
	if _, err := cfg.Update(values, nil, filepath.Join(t.TempDir(), "config.ini")); err != nil {
		t.Fatal(err)
	}
	return cfg
}

// connect 用实际推流入口协商，超时用例在分配出现后取消，避免靠固定等待猜测进度。
// 允许超长：在同一连接上安排取消时机和断言，确保取消的是本次握手。
func (r policyRoom) connect(t *testing.T, policy string, ok, timeout bool) *player {
	t.Helper()
	limit := signalTimeout
	if !ok {
		// 拒绝用例至少跨过 Pion 等待中继提名的时间，避免把仍在协商的成功路径当作策略拒绝。
		limit = signalTimeout / 2
	}
	ctx, cancel := context.WithTimeout(t.Context(), limit)
	t.Cleanup(cancel)
	cfg := policyConfig(t, map[string]string{KeyIceTransportPolicy: policy})
	p, err := clientPeer(ctx, cfg.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.close)
	tr, err := pion.NewTrackLocalStaticRTP(pion.RTPCodecCapability{MimeType: pion.MimeTypeH264, ClockRate: 90000}, "video", "sample")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.pc.AddTrack(tr); err != nil {
		t.Fatal(err)
	}
	if timeout {
		go func() {
			tick := time.NewTicker(time.Millisecond)
			defer tick.Stop()
			for r.turn.AllocationCount() == 0 {
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
				}
			}
			cancel()
		}()
	}
	err = p.connectClient("webrtc://"+r.key+"/live/sample?signaling_protocols=1&peer_room_id=host", true)
	if (err == nil) != ok {
		t.Fatalf("策略 %s，期待接通 %t，实际接通 %t", policy, ok, err == nil)
	}
	return p
}

// checkSelected 同时核对选中链路和服务端分配，防止通过只改上报字段掩盖直连回退。
func (r policyRoom) checkSelected(t *testing.T, p *player, host, caller string) {
	t.Helper()
	pair, err := p.pc.SCTP().Transport().ICETransport().GetSelectedCandidatePair()
	if err != nil || pair == nil {
		t.Fatalf("未取得候选对 %v", err)
	}
	local, remote := pair.Local.Typ, pair.Remote.Typ
	count := r.turn.AllocationCount()
	t.Logf("候选对 %v ↔ %v，中继分配 %d", local, remote, count)
	if caller == "1" && host == "1" && count == 2 && strings.Contains(p.pc.LocalDescription().SDP, " typ host") {
		t.Fatal("强制中继连接仍有可直连的本地候选")
	}
	if caller == "1" && len(p.pc.GetConfiguration().ICEServers) == 0 && (count != 1 || remote != pion.ICECandidateTypeRelay) {
		t.Fatal("主叫没有 TURN 时只能使用被叫分配的中继地址")
	}
	relay := local == pion.ICECandidateTypeRelay || remote == pion.ICECandidateTypeRelay
	if (host == "1" || caller == "1") && (!relay || count == 0) || host == "2" && (relay || count != 0) {
		t.Fatal("选中链路或分配与策略不符")
	}
}

// waitRelease 只等被测会话的成员和中继回收，超时保留剩余计数。
func (r policyRoom) waitRelease(t *testing.T) {
	t.Helper()
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for r.turn.AllocationCount() != 0 || len(r.rooms.ListRooms()) > 1 {
		select {
		case <-timer.C:
			t.Fatalf("中继分配剩余 %d，房间剩余 %d", r.turn.AllocationCount(), len(r.rooms.ListRooms()))
		case <-tick.C:
		}
	}
}

// TestP2PPolicySDP 核对内嵌候选与独立信令走同一策略，反射地址不能绕过被拒绝的中继。
func TestP2PPolicySDP(t *testing.T) {
	const host = "a=candidate:1 1 udp 10 127.0.0.1 3000 typ host\r\n"
	const relay = "a=candidate:2 1 udp 20 127.0.0.1 4000 typ relay raddr 127.0.0.1 rport 3000\r\n"
	const broken = "a=candidate:invalid\r\n"
	const prefix = "a=ice-options:trickle\r\n"
	for _, tc := range []struct {
		policy int
		want   string
	}{{0, host + relay + broken}, {1, relay}, {2, host}} {
		p := player{icePolicy: tc.policy}
		if got := p.roomSDP(prefix + host + relay + broken); got != prefix+tc.want {
			t.Errorf("策略 %d 过滤结果 %q", tc.policy, got)
		}
		if tc.policy != 2 {
			continue
		}
		pair := &pion.ICECandidatePair{
			Local:  &pion.ICECandidate{Typ: pion.ICECandidateTypeHost},
			Remote: &pion.ICECandidate{Typ: pion.ICECandidateTypePrflx, Address: "127.0.0.1", Port: 4000},
		}
		if p.allowRoomPair(pair) {
			t.Error("中继端口被当作直连地址")
		}
		pair.Remote.Port = 3000
		if !p.allowRoomPair(pair) {
			t.Error("合法反射地址被误拒绝")
		}
	}
}
