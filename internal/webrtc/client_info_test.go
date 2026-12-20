package webrtc

import (
	"context"
	"sync"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/config"

	pion "github.com/pion/webrtc/v4"
)

// TestICEChecklist 同一组候选保持不变，仅切换实际选中的 ID，不能按优先级或提名推断选中项。
func TestICEChecklist(t *testing.T) {
	report := pion.StatsReport{
		"l":      pion.ICECandidateStats{ID: "l", Type: pion.StatsTypeLocalCandidate, CandidateType: pion.ICECandidateTypeHost, IP: "127.0.0.1", Port: 10001, Priority: 300},
		"r1":     pion.ICECandidateStats{ID: "r1", Type: pion.StatsTypeRemoteCandidate, CandidateType: pion.ICECandidateTypeHost, IP: "127.0.0.1", Port: 20001, Priority: 100},
		"r2":     pion.ICECandidateStats{ID: "r2", Type: pion.StatsTypeRemoteCandidate, CandidateType: pion.ICECandidateTypePrflx, IP: "127.0.0.2", Port: 20002, Priority: 200},
		"unused": pion.ICECandidateStats{ID: "unused", Type: pion.StatsTypeRemoteCandidate, CandidateType: pion.ICECandidateTypeHost, IP: "127.0.0.3", Port: 20003, Priority: 90},
		"a":      pion.ICECandidatePairStats{ID: "a", LocalCandidateID: "l", RemoteCandidateID: "r1", State: pion.StatsICECandidatePairStateSucceeded, Nominated: true},
		"b":      pion.ICECandidatePairStats{ID: "b", LocalCandidateID: "l", RemoteCandidateID: "r2", State: pion.StatsICECandidatePairStateSucceeded, Nominated: true},
	}
	for id, addr := range map[string]string{"a": "127.0.0.1:20001", "b": "127.0.0.2:20002"} {
		out := iceChecklist(report, id, pion.ICETransportStateConnected, nil)
		if out["ice_state"] != "Completed" || out["selected_pair"].(map[string]any)["remote_addr"] != addr || out["remote_candidates_count"] != 3 || out["checklists_count"] != 2 {
			t.Fatal(out)
		}
	}
	delete(report, "r1")
	out := iceChecklist(report, "a", pion.ICETransportStateChecking, nil)
	if out["selected_pair"] != nil || out["ice_state"] != "Running" || out["checklists_count"] != 1 {
		t.Fatal(out)
	}
	out = iceChecklist(report, "b", pion.ICETransportStateFailed, nil)
	if out["selected_pair"] != nil || out["ice_state"] != "Failed" {
		t.Fatal(out)
	}
}

// TestICEChecklistRelay 保留中继地址和基础地址的区别，并校验检查中的状态名。
func TestICEChecklistRelay(t *testing.T) {
	report := pion.StatsReport{
		"l": pion.ICECandidateStats{ID: "l", Type: pion.StatsTypeLocalCandidate, CandidateType: pion.ICECandidateTypeRelay, IP: "127.0.0.1", Port: 30001, Priority: 50, Protocol: "udp"},
		"r": pion.ICECandidateStats{ID: "r", Type: pion.StatsTypeRemoteCandidate, CandidateType: pion.ICECandidateTypeHost, IP: "127.0.0.2", Port: 20001, Priority: 100},
		"a": pion.ICECandidatePairStats{ID: "a", LocalCandidateID: "l", RemoteCandidateID: "r", State: pion.StatsICECandidatePairStateInProgress},
	}
	bases := candidateBases(&pion.SessionDescription{SDP: "a=candidate:1 1 udp 50 127.0.0.1 30001 typ relay raddr 127.0.0.1 rport 10001\r\n"}, nil)
	out := iceChecklist(report, "", pion.ICETransportStateChecking, bases)
	if out["checklists"].([]map[string]any)[0]["state"] != "in_progress" || out["selected_pair"] != nil {
		t.Fatal(out)
	}
	report["a"] = pion.ICECandidatePairStats{ID: "a", LocalCandidateID: "l", RemoteCandidateID: "r", State: pion.StatsICECandidatePairStateSucceeded, Nominated: true}
	out = iceChecklist(report, "a", pion.ICETransportStateCompleted, bases)
	selected := out["selected_pair"].(map[string]any)
	if selected["local_addr"] != "127.0.0.1:10001" || selected["relayed_addr"] != "127.0.0.1:30001" {
		t.Fatal(out)
	}
}

// TestTransportInfoConcurrent 让四个查询共享真实的 Pion 连接，取消后即使指针还没清除也不能读到旧数据。
func TestTransportInfoConcurrent(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p, err := clientPeer(ctx, config.New().Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	r := Puller{URL: "webrtc://127.0.0.1/live/camera"}
	r.peer.Store(&pullTransport{id: "current", ctx: p.ctx, pc: p.pc})
	first, err := r.TransportInfo()
	if err != nil || first["has_offer_sdp"] != false || first["transport_id"] != "current" {
		t.Fatal(first, err)
	}
	var group sync.WaitGroup
	for range 4 {
		group.Go(func() {
			info, err := r.TransportInfo()
			if err != nil || info["transport_id"] != first["transport_id"] {
				t.Error("并发查询读到了另一条连接", err)
			}
		})
	}
	group.Wait()
	cancel()
	if info, err := r.TransportInfo(); err == nil || info != nil {
		t.Fatal("取消后仍能读到数据", info)
	}
}
