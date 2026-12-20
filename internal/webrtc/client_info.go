package webrtc

import (
	"cmp"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/pion/ice/v4"
	pion "github.com/pion/webrtc/v4"
)

// 允许超长：从同一次协商读取所有传输字段，返回之前还要确认连接没有更换。
// TransportInfo 只读当前拉流连接。协商开始后就能查询，断线重连时不复用旧连接的数据。
func (r *Puller) TransportInfo() (map[string]any, error) {
	p := r.peer.Load()
	if p == nil || p.ctx.Err() != nil {
		return nil, errors.New("WebRTC transport not available")
	}
	pc := p.pc
	dtls := pc.SCTP().Transport()
	transport := dtls.ICETransport()
	// 注册返回后才能设置 TURN。GetLocalParameters 会提前创建 ICE 实例，查询只读当前会话标识。
	// 从实际信令入口判断，避免与房间握手完成时写入的 roomPeer 发生竞态。
	endpoint, err := clientURL(r.URL, false)
	if err != nil {
		return nil, err
	}
	protocol := "whep_whip"
	if strings.HasPrefix(endpoint, "ws") {
		protocol = "websocket"
	}
	offer, answer := pc.LocalDescription(), pc.RemoteDescription()
	var report pion.StatsReport
	var selectedID string
	// 官方在收到应答后才开始收集候选，等待播放鉴权时不展示 Pion 提前收集的本地地址。
	if answer != nil {
		report = pc.GetStats()
		// 选中链路可能在采集统计时切换，用最后一次选中结果更新对应的检查。
		if selected, ok := transport.GetSelectedCandidatePairStats(); ok {
			selectedID = selected.ID
			report[selectedID] = selected
		}
	}
	ready := answer != nil && dtls.State() == pion.DTLSTransportStateConnected
	checklist := iceChecklist(report, selectedID, transport.State(), candidateBases(offer, answer))
	if r.peer.Load() != p || p.ctx.Err() != nil {
		return nil, errors.New("WebRTC transport not available")
	}
	// 官方 dtls_state 只看 DTLS 对象是否存在，SRTP 的两个标记才表示握手完成。
	return map[string]any{
		"transport_id": p.id, "role": "client", "signaling_protocol": protocol,
		"has_offer_sdp": offer != nil, "has_answer_sdp": answer != nil,
		"dtls_state": "connected", "srtp_send_ready": ready, "srtp_recv_ready": ready,
		"ice_checklists": checklist,
	}, nil
}

// iceEndpoint 区分两端和协议，避免同一地址上的 UDP、TCP 候选覆盖彼此的基础地址。
type iceEndpoint struct {
	side           pion.StatsType
	protocol, host string
	port           int
}

// candidateBases 补足统计中没有的 raddr 和 rport。只读取 SDP 里带基础地址的候选，耗时与 SDP 长度成正比。
func candidateBases(offer, answer *pion.SessionDescription) map[iceEndpoint]ice.CandidateRelatedAddress {
	bases := make(map[iceEndpoint]ice.CandidateRelatedAddress)
	for side, desc := range map[pion.StatsType]*pion.SessionDescription{pion.StatsTypeLocalCandidate: offer, pion.StatsTypeRemoteCandidate: answer} {
		if desc == nil || !strings.Contains(desc.SDP, " raddr ") {
			continue
		}
		for line := range strings.SplitSeq(desc.SDP, "\n") {
			raw, ok := strings.CutPrefix(strings.TrimSpace(line), "a=candidate:")
			if !ok || !strings.Contains(raw, " raddr ") {
				continue
			}
			c, err := ice.UnmarshalCandidate(raw)
			if err != nil || c.RelatedAddress() == nil {
				// Pion 允许忽略无法识别的扩展候选，这类行不能用来补充有效统计。
				continue
			}
			key := iceEndpoint{side, c.NetworkType().NetworkShort(), c.Address(), c.Port()}
			bases[key] = *c.RelatedAddress()
		}
	}
	return bases
}

// iceChecklist 按候选 ID 还原真实检查列表，独立保留还没参与检查的候选。排序比较次数为 O(n log n)。
// 允许超长：三张列表与选中项必须用同一份统计，避免切换链路时出现地址与检查不对应。
func iceChecklist(report pion.StatsReport, selectedID string, state pion.ICETransportState, bases map[iceEndpoint]ice.CandidateRelatedAddress) map[string]any {
	local, remote, checks := []map[string]any{}, []map[string]any{}, []map[string]any{}
	var selected any
	status := "Running"
	if state == pion.ICETransportStateFailed {
		status = "Failed"
	}
	// 统计是无序映射，先按 ID 固定同优先级的次序。
	for _, id := range slices.Sorted(maps.Keys(report)) {
		switch item := report[id].(type) {
		case pion.ICECandidateStats:
			if item.Deleted {
				continue
			}
			info := candidateInfo(item, bases)
			if item.Type == pion.StatsTypeLocalCandidate {
				local = append(local, info)
			} else {
				remote = append(remote, info)
			}
		case pion.ICECandidatePairStats:
			l, lok := report[item.LocalCandidateID].(pion.ICECandidateStats)
			r, rok := report[item.RemoteCandidateID].(pion.ICECandidateStats)
			if !lok || !rok || l.Deleted || r.Deleted {
				continue
			}
			entry := checkInfo(l, r, item)
			checks = append(checks, entry)
			if id == selectedID && state != pion.ICETransportStateFailed {
				selected = selectedInfo(l, r, entry["candidate_pair"], bases)
				if item.State == pion.StatsICECandidatePairStateSucceeded && item.Nominated {
					status = "Completed"
				}
			}
		}
	}
	slices.SortStableFunc(checks, func(a, b map[string]any) int { return cmp.Compare(b["priority"].(uint64), a["priority"].(uint64)) })
	slices.SortStableFunc(remote, func(a, b map[string]any) int { return cmp.Compare(a["priority"].(uint32), b["priority"].(uint32)) })
	return map[string]any{
		"ice_state": status, "selected_pair": selected,
		"checklists": checks, "checklists_count": len(checks),
		"local_candidates": local, "local_candidates_count": len(local),
		"remote_candidates": remote, "remote_candidates_count": len(remote),
	}
}

// candidateType 保留官方对对端反射候选的拼写，列表和候选对共用同一名称。
func candidateType(c pion.ICECandidateStats) string {
	if c.CandidateType == pion.ICECandidateTypePrflx {
		return "reflx"
	}
	return c.CandidateType.String()
}

// candidateAddr 按官方 dumpString 直接拼接端口，IPv6 地址也不额外加方括号。
func candidateAddr(c pion.ICECandidateStats) string { return c.IP + ":" + strconv.Itoa(int(c.Port)) }

// checkInfo 用实际检查状态和本地控制端的优先级公式，不能把所有有效候选都视为已提名。
func checkInfo(l, r pion.ICECandidateStats, pair pion.ICECandidatePairStats) map[string]any {
	a, b := uint64(uint32(l.Priority)), uint64(uint32(r.Priority))
	priority := min(a, b)<<32 | (2 * max(a, b))
	if a > b {
		priority |= 1
	}
	state := string(pair.State)
	if pair.State == pion.StatsICECandidatePairStateInProgress {
		state = "in_progress"
	}
	name := candidateType(l) + " " + candidateAddr(l) + " <-> " + candidateType(r) + " " + candidateAddr(r)
	return map[string]any{"candidate_pair": name, "nominated": pair.Nominated, "priority": priority, "state": state}
}

// candidateInfo 优先展示真实基础地址，直连时使用候选自身的地址。
func candidateInfo(c pion.ICECandidateStats, bases map[iceEndpoint]ice.CandidateRelatedAddress) map[string]any {
	host, port := c.IP, int(c.Port)
	if base, ok := bases[iceEndpoint{c.Type, c.Protocol, host, port}]; ok {
		host, port = base.Address, base.Port
	}
	return map[string]any{"type": candidateType(c), "host": c.IP, "port": c.Port, "base_host": host, "base_port": port, "priority": uint32(c.Priority)}
}

// selectedInfo 用真实选中对区分直接地址与中继地址，避免把转发端口当成本地端口。
func selectedInfo(l, r pion.ICECandidateStats, name any, bases map[iceEndpoint]ice.CandidateRelatedAddress) map[string]any {
	pair := map[string]any{"candidate_pair": name, "local_addr": candidateAddr(l), "remote_addr": candidateAddr(r)}
	if l.CandidateType == pion.ICECandidateTypeRelay {
		pair["relayed_addr"] = candidateAddr(l)
		if base, ok := bases[iceEndpoint{l.Type, l.Protocol, l.IP, int(l.Port)}]; ok {
			pair["local_addr"] = base.Address + ":" + strconv.Itoa(base.Port)
		}
	}
	return pair
}
