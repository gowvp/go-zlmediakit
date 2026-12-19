package webrtc

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/stat"
	"github.com/pion/ice/v4"
	pion "github.com/pion/webrtc/v4"
)

const (
	// idleFallback 沿用 WebRtcTransport 对零超时的回退值。
	idleFallback = 5 * time.Second
	// icePasswordLength 与官方版生成的单次播放密码长度相同。
	icePasswordLength = 24
)

// Manager 在进程里共享传输端口。每个播放器独立协商，关闭时等待所有订阅和连接退出。
type Manager struct {
	cfg      *config.Config
	udp      ice.UDPMux
	tcp      ice.TCPMux
	release  func()
	ctx      context.Context
	stop     context.CancelFunc
	mu       sync.Mutex
	sessions sync.WaitGroup
}

// Listen 只为开启的端口建立监听；后续端口冲突时同步释放已经取得的资源。
func Listen(cfg *config.Config, stats *stat.Registry) (*Manager, error) {
	ctx, stop := context.WithCancel(context.Background())
	m := &Manager{cfg: cfg, ctx: ctx, stop: stop}
	snap := cfg.Snapshot()
	host := snap.Get("general.listen_ip")
	if port := snap.Uint16(KeyPort); port != 0 {
		conn, err := net.ListenPacket("udp", net.JoinHostPort(host, strconv.Itoa(int(port))))
		if err != nil {
			stop()
			return nil, err
		}
		m.udp = ice.NewUDPMuxDefault(ice.UDPMuxParams{UDPConn: conn})
		if counter, ok := stats.Counter(stat.UdpServer); ok {
			m.release = counter.Track()
		}
	}
	if port := snap.Uint16(KeyTCPPort); port != 0 {
		ln, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(int(port))))
		if err != nil {
			m.Close()
			return nil, err
		}
		m.tcp = ice.NewTCPMuxDefault(ice.TCPMuxParams{Listener: ln})
	}
	return m, nil
}

// Close 先停止接受播放请求，再等所有会话退出，防止共享端口先于会话关闭。
func (m *Manager) Close() {
	m.mu.Lock()
	if m.ctx.Err() != nil {
		m.mu.Unlock()
		return
	}
	m.stop()
	m.mu.Unlock()
	m.sessions.Wait()
	if m.udp != nil {
		if err := m.udp.Close(); err != nil {
			slog.Warn("关闭 RTC UDP 监听失败", "err", err)
		}
	}
	if m.release != nil {
		m.release()
	}
	if m.tcp != nil {
		if err := m.tcp.Close(); err != nil {
			slog.Warn("关闭 RTC TCP 监听失败", "err", err)
		}
	}
}

// peer 按会话生成独立凭证。公网候选只在信令中公布，避免把多个公网地址当成本机网卡交给 pion。
func (m *Manager) peer(cfg Settings) (*pion.PeerConnection, error) {
	cfg.ExternIP = ""
	cfg.IceUfrag = rand.Text()[:12]
	cfg.IcePwd = rand.Text()[:icePasswordLength]
	var se pion.SettingEngine
	if err := cfg.ApplySettingEngine(&se); err != nil {
		return nil, err
	}
	se.SetIncludeLoopbackCandidate(true)
	var nets []pion.NetworkType
	if m.udp != nil {
		se.SetICEUDPMux(m.udp)
		nets = append(nets, pion.NetworkTypeUDP4, pion.NetworkTypeUDP6)
	}
	if m.tcp != nil {
		se.SetICETCPMux(m.tcp)
		nets = append(nets, pion.NetworkTypeTCP4, pion.NetworkTypeTCP6)
	}
	if len(nets) == 0 {
		return nil, errors.New("WebRTC 监听未开启")
	}
	se.SetNetworkTypes(nets)
	if err := se.SetAnsweringDTLSRole(pion.DTLSRoleServer); err != nil {
		return nil, err
	}
	return pion.NewAPI(pion.WithSettingEngine(se)).NewPeerConnection(pion.Configuration{})
}

// Play 注册协商中的会话，返回后由播放协程接管连接，HTTP 请求结束不会终止播放。
func (m *Manager) Play(src *media.Source, ip, raw string) (string, string, error) {
	m.mu.Lock()
	if m.ctx.Err() != nil {
		m.mu.Unlock()
		return "", "", net.ErrClosed
	}
	m.sessions.Add(1)
	m.mu.Unlock()
	snap := m.cfg.Snapshot()
	cfg := LoadSettings(snap)
	pc, err := m.peer(cfg)
	if err != nil {
		m.sessions.Done()
		return "", "", err
	}
	ctx, cancel := context.WithCancel(m.ctx)
	p := &player{pc: pc, ctx: ctx, cancel: cancel, src: src, ready: make(chan struct{}, 1), alive: make(chan struct{}, 1), timeout: time.Duration(cfg.TimeoutSec) * time.Second}
	if p.timeout == 0 {
		p.timeout = idleFallback
	}
	pc.OnConnectionStateChange(p.state)
	id, answer, err := p.negotiate(raw, ip, cfg, snap)
	if err != nil {
		p.close()
		m.sessions.Done()
		return "", "", err
	}
	go func() { defer m.sessions.Done(); defer p.close(); p.run() }()
	return id, answer, nil
}

// player 独占 PeerConnection 与打包器，避免不同播放端争用 RTP 序号和订阅状态。
type player struct {
	pc           *pion.PeerConnection
	ctx          context.Context
	cancel       context.CancelFunc
	src          *media.Source
	ready, alive chan struct{}
	timeout      time.Duration
	outputs      []*playTrack
}

// state 只在 DTLS 建立后开始消费 GOP，避免在握手期间丢掉首个关键帧。
func (p *player) state(s pion.PeerConnectionState) {
	switch s {
	case pion.PeerConnectionStateConnected:
		select {
		case p.ready <- struct{}{}:
		default:
		}
	case pion.PeerConnectionStateFailed, pion.PeerConnectionStateClosed:
		p.cancel()
	}
}

// close 同时终止 RTCP 读取和 ICE 传输，协商中途失败也走这里。
func (p *player) close() {
	p.cancel()
	if err := p.pc.Close(); err != nil {
		slog.Warn("关闭 WebRTC 播放失败", "err", err)
	}
}

// run 握手和播放都受超时控制。播放时按对端的 RTCP 活动续期，单纯发包不能延长会话。
func (p *player) run() {
	timer := time.NewTimer(p.timeout)
	defer timer.Stop()
	select {
	case <-p.ready:
	case <-p.ctx.Done():
		return
	case <-timer.C:
		return
	}
	sub := p.src.SubscribeRTP()
	if sub == nil {
		return
	}
	defer sub.Close()
	for _, out := range p.outputs {
		go p.receiveReports(out.sender)
	}
	timer.Reset(p.timeout)
	for {
		select {
		case <-p.ctx.Done():
			return
		case <-timer.C:
			return
		case <-p.alive:
			timer.Reset(p.timeout)
		case item, ok := <-sub.C():
			if !ok {
				return
			}
			for _, out := range p.outputs {
				if err := out.write(item.Data); err != nil {
					slog.Debug("WebRTC 发送中断", "err", err)
					return
				}
			}
		}
	}
}

// receiveReports 读取并交给 pion 的拦截器处理 RTCP，合并同一时刻的多个续期通知。
func (p *player) receiveReports(sender *pion.RTPSender) {
	for {
		if _, _, err := sender.ReadRTCP(); err != nil {
			if p.ctx.Err() == nil {
				slog.Debug("WebRTC 收到对端关闭", "err", err)
				p.cancel()
			}
			return
		}
		select {
		case p.alive <- struct{}{}:
		default:
		}
	}
}
