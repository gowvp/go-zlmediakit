package webrtc

import (
	"errors"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pion/ice/v4"
	pion "github.com/pion/webrtc/v4"
)

const (
	// 房间仅中继要求本地或远端至少有一个中继，不能要求双方都能分配。
	roomRelayOnly = 1
	// 房间仅直连允许主机和反射地址，不能借助任一端的中继。
	roomDirectOnly = 2
	// 等候在途分配响应，避免取消时已经分配的地址只能等服务端租约过期。
	roomAllocationGrace = time.Second
)

// roomICE 只记录本次呼叫的收集方式和已知中继，识别对端主动探测产生的反射地址。
type roomICE struct {
	usesTURN   bool
	relayOnly  bool
	remoteOnly bool
	mu         sync.Mutex
	relays     map[string]bool
}

// configureRoomICE 在双方开始收集候选前应用注册配置，不影响 HTTP 代理和共享监听。
func (p *player) configureRoomICE(servers []pion.ICEServer) error {
	if p.icePolicy == roomDirectOnly && len(servers) > 0 {
		// 房间的 UDP TURN 端口也处理 STUN。直连只查询映射，不发送凭据或占用中继。
		endpoint, _, _ := strings.Cut(servers[0].URLs[0], "?")
		if addr, ok := strings.CutPrefix(endpoint, "turn:"); ok {
			servers = []pion.ICEServer{{URLs: []string{"stun:" + addr}}}
		} else if !strings.HasPrefix(endpoint, "stun:") {
			servers = nil
		}
	}
	cfg := pion.Configuration{ICEServers: servers}
	p.roomICE.usesTURN = len(servers) > 0 && (strings.HasPrefix(servers[0].URLs[0], "turn:") || strings.HasPrefix(servers[0].URLs[0], "turns:"))
	p.roomICE.relayOnly = p.icePolicy == roomRelayOnly && p.roomICE.usesTURN
	p.roomICE.remoteOnly = p.icePolicy == roomRelayOnly && !p.roomICE.usesTURN
	if p.roomICE.relayOnly {
		cfg.ICETransportPolicy = pion.ICETransportPolicyRelay
	}
	if err := p.pc.SetConfiguration(cfg); err != nil {
		return errors.New("invalid room ICE server")
	}
	if p.icePolicy != roomRelayOnly && p.icePolicy != roomDirectOnly {
		return nil
	}
	p.guardRoomPair()
	return nil
}

// guardRoomPair 在初次建立和切换链路时都核对候选类型，不让不合规路径进入媒体收发。
func (p *player) guardRoomPair() {
	transport := p.pc.SCTP().Transport().ICETransport()
	transport.OnSelectedCandidatePairChange(func(pair *pion.ICECandidatePair) {
		if !p.allowRoomPair(pair) {
			p.cancel()
		}
	})
	p.pc.OnConnectionStateChange(func(state pion.PeerConnectionState) {
		if state == pion.PeerConnectionStateConnected {
			pair, err := transport.GetSelectedCandidatePair()
			if err != nil || !p.allowRoomPair(pair) {
				p.cancel()
				return
			}
		}
		p.state(state)
	})
}

// allowRoomPair 在放行媒体前和换路时都检查实际候选对，避免对端反射产生未通过信令的路径。
func (p *player) allowRoomPair(pair *pion.ICECandidatePair) bool {
	if pair == nil {
		return false
	}
	relay := pair.Local.Typ == pion.ICECandidateTypeRelay || pair.Remote.Typ == pion.ICECandidateTypeRelay
	if p.icePolicy == roomDirectOnly {
		addr := net.JoinHostPort(pair.Remote.Address, strconv.Itoa(int(pair.Remote.Port)))
		p.roomICE.mu.Lock()
		defer p.roomICE.mu.Unlock()
		return !relay && !p.roomICE.relays[addr]
	}
	return relay
}

// allowRoomCandidate 只在本端没有中继时要求对端提供中继，直连模式记录被拒绝的地址以防通过反射路径重入。
func (p *player) allowRoomCandidate(raw string) bool {
	if p.icePolicy != roomRelayOnly && p.icePolicy != roomDirectOnly || p.roomICE.relayOnly {
		return true
	}
	c, err := ice.UnmarshalCandidate(raw)
	if err != nil {
		return false
	}
	relay := c.Type() == ice.CandidateTypeRelay
	if !relay {
		return p.icePolicy == roomDirectOnly
	}
	addr := net.JoinHostPort(c.Address(), strconv.Itoa(c.Port()))
	p.roomICE.mu.Lock()
	defer p.roomICE.mu.Unlock()
	if p.roomICE.relays == nil {
		p.roomICE.relays = make(map[string]bool)
	}
	if len(p.roomICE.relays) >= maxPendingCandidates && !p.roomICE.relays[addr] {
		p.cancel()
		return false
	}
	p.roomICE.relays[addr] = true
	return p.icePolicy == roomRelayOnly
}

// roomSDP 按行过滤内嵌候选，使其遵循与后续独立信令帧相同的规则，时间复杂度为 O(SDP 长度)。
func (p *player) roomSDP(raw string) string {
	if p.icePolicy != roomRelayOnly && p.icePolicy != roomDirectOnly {
		return raw
	}
	var out strings.Builder
	for line := range strings.SplitAfterSeq(raw, "\n") {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), "a=candidate:"); ok && !p.allowRoomCandidate(value) {
			continue
		}
		out.WriteString(line)
	}
	return out.String()
}

// finishRoomAllocation 让 Pion 有机会收到已发出的分配响应，再由 Close 发出释放请求。
// 只在协商被中断时等待，正常关闭和没有 TURN 的连接直接返回。
func (p *player) finishRoomAllocation() {
	if !p.roomICE.usesTURN || p.pc.ICEGatheringState() != pion.ICEGatheringStateGathering {
		return
	}
	select {
	case <-pion.GatheringCompletePromise(p.pc):
	case <-time.After(roomAllocationGrace):
	}
}
