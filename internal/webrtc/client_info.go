package webrtc

import (
	"errors"
	"net"
	"strconv"

	pion "github.com/pion/webrtc/v4"
)

// TransportInfo 从正在拉流的真实传输读取状态，关闭或重连期间不能返回过期的候选对。
func (r *Puller) TransportInfo() (map[string]any, error) {
	p := r.peer.Load()
	if p == nil {
		return nil, errors.New("WebRTC transport not available")
	}
	pc := p.pc
	receivers := pc.GetReceivers()
	if len(receivers) == 0 || receivers[0].Transport() == nil {
		return nil, errors.New("WebRTC transport not available")
	}
	dtls := receivers[0].Transport()
	ice := dtls.ICETransport()
	params, err := ice.GetLocalParameters()
	if err != nil {
		return nil, err
	}
	pair, err := ice.GetSelectedCandidatePair()
	if err != nil {
		return nil, err
	}
	if pair == nil {
		return nil, errors.New("WebRTC transport not available")
	}
	stats, ok := ice.GetSelectedCandidatePairStats()
	if !ok {
		return nil, errors.New("WebRTC transport not available")
	}
	protocol := "whep_whip"
	if p.roomPeer {
		protocol = "websocket"
	}
	connected := dtls.State() == pion.DTLSTransportStateConnected
	return map[string]any{
		"transport_id": params.UsernameFragment, "role": "client", "signaling_protocol": protocol,
		"has_offer_sdp": pc.LocalDescription() != nil, "has_answer_sdp": pc.RemoteDescription() != nil,
		"dtls_state": dtls.State().String(), "srtp_send_ready": connected, "srtp_recv_ready": connected,
		"ice_checklists": selectedChecklist(pair, stats),
	}, nil
}

// selectedChecklist 按 ICE 控制端的候选优先级生成已选链路信息，端口来自实际握手。
func selectedChecklist(pair *pion.ICECandidatePair, stats pion.ICECandidatePairStats) map[string]any {
	l, r := pair.Local, pair.Remote
	local := net.JoinHostPort(l.Address, strconv.Itoa(int(l.Port)))
	remote := net.JoinHostPort(r.Address, strconv.Itoa(int(r.Port)))
	name := l.Typ.String() + " " + local + " <-> " + r.Typ.String() + " " + remote
	a, b := uint64(l.Priority), uint64(r.Priority)
	priority := min(a, b)<<32 + 2*max(a, b)
	if a > b {
		priority++
	}
	state := "Running"
	if stats.Nominated && string(stats.State) == "succeeded" {
		state = "Completed"
	}
	item := map[string]any{"candidate_pair": name, "nominated": stats.Nominated, "priority": priority, "state": string(stats.State)}
	return map[string]any{
		"ice_state": state, "selected_pair": map[string]any{"candidate_pair": name, "local_addr": local, "remote_addr": remote},
		"checklists": []any{item}, "checklists_count": 1,
		"local_candidates": []any{candidateInfo(l)}, "local_candidates_count": 1,
		"remote_candidates": []any{candidateInfo(r)}, "remote_candidates_count": 1,
	}
}

// candidateInfo 保留候选和基础地址字段，直连时它们使用同一个端点。
func candidateInfo(c *pion.ICECandidate) map[string]any {
	host, port := c.RelatedAddress, c.RelatedPort
	if host == "" {
		host, port = c.Address, c.Port
	}
	return map[string]any{"type": c.Typ.String(), "host": c.Address, "port": c.Port, "base_host": host, "base_port": port, "priority": c.Priority}
}
