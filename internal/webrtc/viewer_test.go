package webrtc

import (
	"testing"
	"time"

	pion "github.com/pion/webrtc/v4"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/netx"
	"github.com/gowvp/go-zlmediakit/internal/stat"
)

// newViewerPlayer 造一个只用于登记观看者的播放会话：没有真实连接，ICE 候选对取不到，只登记类型。
func newViewerPlayer(t *testing.T, reg *netx.Registry, cancelled chan struct{}) *player {
	t.Helper()
	pc, err := pion.NewPeerConnection(pion.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pc.Close() }) // 尽力清理：测试用连接
	p := &player{pc: pc, viewID: 7, registry: reg, src: media.NewSource("rtsp", media.MediaTuple{}, false, nil)}
	p.cancel = func() { close(cancelled) }
	return p
}

// TestListViewer_registersSession 覆盖：观看者列表和会话表里是同一个 id；注销后两边都消失；没有登记表时只进观看者列表。
func TestListViewer_registersSession(t *testing.T) {
	reg := netx.NewRegistry()
	reg.Stats = stat.NewRegistry()
	p := newViewerPlayer(t, reg, make(chan struct{}))
	done := p.listViewer()
	players := p.src.Players()
	if len(players) != 1 || players[0].TypeID != sessionKind {
		t.Fatalf("观看者列表不对：%+v", players)
	}
	id := players[0].Sock.Identifier
	info, ok := reg.Get(id)
	if !ok || info.Kind != sessionKind || info.Proto != netx.UDP {
		t.Fatalf("会话表里没有对应会话：%q %+v", id, info)
	}
	done()
	if _, ok := reg.Get(id); ok || len(p.src.Players()) != 0 {
		t.Fatal("注销后会话或观看者还在")
	}

	p = newViewerPlayer(t, nil, make(chan struct{}))
	defer p.listViewer()()
	if got := p.src.Players(); len(got) != 1 || got[0].Sock.Identifier == "" {
		t.Fatalf("没有登记表时仍应列出观看者：%+v", got)
	}
}

// TestListViewer_kickHold 覆盖：踢人只通知播放循环停止下行，不结束连接；观看者和会话先保留，再摘除，最后重建没有观看者的空会话。
func TestListViewer_kickHold(t *testing.T) {
	reg := netx.NewRegistry()
	reg.Stats = stat.NewRegistry()
	cancelled := make(chan struct{})
	p := newViewerPlayer(t, reg, cancelled)
	v := p.newViewer()
	v.holdFor, v.rebuild = 80*time.Millisecond, 80*time.Millisecond
	v.start()
	defer v.stop()
	kickID := p.src.Players()[0].Sock.Identifier
	if !reg.Kick(kickID) {
		t.Fatal("踢人失败")
	}
	select {
	case <-p.kicked:
	case <-cancelled:
		t.Fatal("踢人不应结束连接")
	default:
		t.Fatal("踢人后播放循环没有收到停止下行的通知")
	}
	if _, ok := reg.Get(kickID); !ok || len(p.src.Players()) != 1 {
		t.Fatal("踢人后保留期内观看者和会话应该还在")
	}
	if !reg.Kick(kickID) {
		t.Fatal("保留期内重复踢人也应执行")
	}
	waitUntil(t, func() bool { _, ok := reg.Get(kickID); return !ok && len(p.src.Players()) == 0 })
	waitUntil(t, func() bool { return reg.Len() == 1 })
	if len(p.src.Players()) != 0 {
		t.Fatal("重建的空会话不应带观看者")
	}
	if got := reg.Stats.Snapshot(); got[stat.UdpSession] != 1 || got[stat.Socket] != 1 {
		t.Fatalf("重建后应只计一条 UDP 会话：%v", got)
	}
	v.stop()
	if reg.Len() != 0 || reg.Stats.Snapshot()[stat.UdpSession] != 0 || reg.Stats.Snapshot()[stat.Socket] != 0 {
		t.Fatalf("注销后会话或计数没有清零：%d %v", reg.Len(), reg.Stats.Snapshot())
	}
}

// waitUntil 轮询等待条件成立，超过 3 秒判失败，不用固定睡眠。
func waitUntil(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("等待条件超时")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestListViewer_countsUDPSession 覆盖：观看者登记后 getStatistic 的 UdpSession 和 Socket 各加一，注销后恢复。
func TestListViewer_countsUDPSession(t *testing.T) {
	reg := netx.NewRegistry()
	reg.Stats = stat.NewRegistry()
	before := reg.Stats.Snapshot()
	stop := newViewerPlayer(t, reg, make(chan struct{})).listViewer()
	got := reg.Stats.Snapshot()
	if got[stat.UdpSession] != before[stat.UdpSession]+1 || got[stat.Socket] != before[stat.Socket]+1 {
		t.Fatalf("登记后计数不对：前 %v 后 %v", before, got)
	}
	stop()
	if after := reg.Stats.Snapshot(); after[stat.UdpSession] != before[stat.UdpSession] || after[stat.Socket] != before[stat.Socket] {
		t.Fatalf("注销后计数没恢复：%v", after)
	}
}
