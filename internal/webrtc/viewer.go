package webrtc

import (
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/netx"
	"github.com/gowvp/go-zlmediakit/internal/stat"
)

const (
	// viewerKickHold 是 kick_session 踢出 WebRTC 观看者后，观看者和会话在列表里继续保留的时长。
	// 依据：官方版实测（客户端只用回环候选，每 500ms 采样），踢出后 2.5 秒仍在、3 秒已消失。
	viewerKickHold = 2750 * time.Millisecond
	// viewerKickRebuild 是观看者消失后，对端还在发包时空会话被重建的间隔。
	// 依据：官方版实测（每 500ms 采样），3 秒消失、4.0 到 4.5 秒之间会话表里又出现一条没有观看者的 WebRtcSession；
	// 保留期 2.75 秒加 1.5 秒，落在这个区间内。
	viewerKickRebuild = 1500 * time.Millisecond
)

// viewer 是一个 WebRTC 观看者在观看者列表和会话表里的登记状态。
// 官方版踢出观看者只结束观看会话，不关闭 DTLS 和 ICE，对端继续发包时按地址重建一条没有观看者的会话，
// 所以登记状态要能在踢出后延迟摘除、再重建空会话。
type viewer struct {
	registry *netx.Registry
	src      *media.Source
	info     netx.SessionInfo
	sock     media.SockInfo
	fd       int
	holdFor  time.Duration
	rebuild  time.Duration
	kicked   chan struct{}

	mu          sync.Mutex
	closed      bool
	addedReader bool
	kickOnce    sync.Once
	timer       *time.Timer
	detach      func() // 摘除观看者列表里的登记
	remove      func() // 注销会话表里的登记
}

// listViewer 把本会话登记为所播放输出（rtsp）的观看者，同时登记进会话表，两处用同一个会话 id。
// 地址取 ICE 选中的候选对，取不到时只登记类型。官方版把 WebRTC 观看者和 RTSP 观看者挂在同一路输出上，
// 列表里靠类型名区分。被 kick_session 踢掉时停止下行并按官方时序摘除登记。返回注销函数。
func (p *player) listViewer() func() {
	v := p.newViewer()
	v.start()
	return v.stop
}

// newViewer 按本会话的地址信息准备好观看者登记，但还没有登记；延迟时长取官方版实测值。
func (p *player) newViewer() *viewer {
	v := &viewer{
		registry: p.registry,
		src:      p.src,
		info:     netx.SessionInfo{Kind: sessionKind, Proto: netx.UDP, CreatedAt: time.Now()},
		sock:     media.SockInfo{Identifier: strconv.FormatUint(p.viewID, 10)},
		fd:       int(p.viewID),
		holdFor:  viewerKickHold,
		rebuild:  viewerKickRebuild,
		kicked:   make(chan struct{}),
	}
	if tr := p.pc.SCTP(); tr != nil {
		if pair, err := tr.Transport().ICETransport().GetSelectedCandidatePair(); err == nil && pair != nil {
			v.sock.PeerIP, v.sock.PeerPort = pair.Remote.Address, pair.Remote.Port
			v.sock.LocalIP, v.sock.LocalPort = pair.Local.Address, pair.Local.Port
			v.info.PeerIP, v.info.PeerPort = v.sock.PeerIP, int(v.sock.PeerPort)
			v.info.LocalIP, v.info.LocalPort = v.sock.LocalIP, int(v.sock.LocalPort)
			v.fd = int(pair.Remote.Port)
		}
	}
	p.kicked = v.kicked
	return v
}

// start 开始登记：会话表和观看者列表各加一条。
func (v *viewer) start() {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.joinLocked()
}

// joinLocked 登记一个带观看者的会话：会话表里一条 UDP 会话（计入 UdpSession 和 Socket），观看者列表里一条，并累加读者数。
// 没有登记表时只进观看者列表，会话 id 退回为「序号-端口」。调用方持有 v.mu。
func (v *viewer) joinLocked() {
	v.remove = v.attachSession(v.kick)
	v.detach = v.src.AttachPlayer(media.Player{Sock: v.sock, TypeID: sessionKind})
	if v.src != nil && !v.addedReader {
		v.src.AddReader()
		v.addedReader = true
	}
}

// attachSession 在会话表里登记一条 UDP 会话并返回注销函数，同时给 getStatistic 记上 UdpSession 和 Socket 各一。
// 会话 id 写回 v.sock.Identifier，保证观看者列表和会话表对得上。
func (v *viewer) attachSession(kick func()) func() {
	if v.registry == nil {
		base, _, _ := strings.Cut(v.sock.Identifier, "-")
		v.sock.Identifier = base + "-" + strconv.Itoa(v.fd)
		return func() {}
	}
	id, remove := v.registry.AttachKeep(v.info, v.fd, kick)
	v.sock.Identifier = id
	release := v.registry.Stats.Track(stat.UdpSession, stat.Socket)
	return func() { remove(); release() }
}

// kick 是会话表里的踢人动作：通知播放循环停止下行，过一段时间后摘除观看者和会话，之后重建空会话。
func (v *viewer) kick() {
	v.kickOnce.Do(func() {
		v.mu.Lock()
		defer v.mu.Unlock()
		if v.closed {
			return
		}
		close(v.kicked)
		v.timer = time.AfterFunc(v.holdFor, v.dropAfterKick)
	})
}

// dropAfterKick 在保留期结束后摘除观看者列表和会话表里的登记，再安排重建没有观看者的会话。
func (v *viewer) dropAfterKick() {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed {
		return
	}
	v.detach()
	v.remove()
	v.timer = time.AfterFunc(v.rebuild, v.rebuildEmpty)
}

// rebuildEmpty 对端仍在发包，按官方版在会话表里重建一条没有观看者的会话。
func (v *viewer) rebuildEmpty() {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed {
		return
	}
	v.remove = v.attachSession(func() {})
}

// stop 在播放结束时注销所有登记并取消还没触发的定时动作，可重复调用。
func (v *viewer) stop() {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed {
		return
	}
	v.closed = true
	if v.timer != nil {
		v.timer.Stop()
	}
	if v.addedReader && v.src != nil {
		v.src.RemoveReader()
		v.addedReader = false
	}
	v.detach()
	v.remove()
}
