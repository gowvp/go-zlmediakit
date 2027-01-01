package webrtc

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/netx"
	"github.com/gowvp/go-zlmediakit/internal/proxy"
	"github.com/gowvp/go-zlmediakit/internal/ring"
	"github.com/gowvp/go-zlmediakit/internal/stat"
	"github.com/gowvp/go-zlmediakit/internal/traffic"
	"github.com/pion/ice/v4"
	"github.com/pion/rtcp"
	"github.com/pion/turn/v5"
	pion "github.com/pion/webrtc/v4"
)

const (
	// sliceQuietTime 给同一张图像的连续切片留出到达时间。没有后续切片时，单片和尾帧也会及时发出。
	sliceQuietTime = 10 * time.Millisecond
	// idleFallback 沿用 WebRtcTransport 对零超时的回退值。
	idleFallback = 5 * time.Second
	// icePasswordLength 与官方版生成的单次播放密码长度相同。
	icePasswordLength = 24
	// sessionKind 是观看者列表里 WebRTC 连接的类型名。
	sessionKind = "mediakit::WebRtcSession"
)

// Manager 在进程里共享传输端口。每个播放器独立协商，关闭时等待所有订阅和连接退出。
type Manager struct {
	// Sessions 是全进程共用的会话登记表：播放中的 WebRTC 观看者登记进去，getAllSession 能列出、kick_session 能踢掉。
	// 启动监听后、接受请求前由调用方设置；为空时不登记。
	Sessions *netx.Registry
	Traffic  *traffic.Gate

	cfg      *config.Config
	udp      ice.UDPMux
	tcp      ice.TCPMux
	turn     *turn.Server
	release  func()
	ctx      context.Context
	stop     context.CancelFunc
	mu       sync.Mutex
	sessions sync.WaitGroup
	flowSeq  atomic.Uint64
	viewSeq  atomic.Uint64 // 观看者列表里会话编号的序号
	writers  sync.Map      // 只记录已收到首帧、正在创建或使用输出的推流。
	active   map[string]*player
	channels sync.Map // 保存零号数据通道和实际订阅源，连接关闭时摘除。
}

// Listen 只为开启的端口建立监听；后续端口冲突时同步释放已经取得的资源。
func Listen(cfg *config.Config, stats *stat.Registry) (*Manager, error) {
	ctx, stop := context.WithCancel(context.Background())
	m := &Manager{cfg: cfg, ctx: ctx, stop: stop, active: make(map[string]*player)}
	snap := cfg.Snapshot()
	host := snap.Get("general.listen_ip")
	if port := snap.Uint16(KeyPort); port != 0 {
		conn, err := net.ListenPacket("udp", net.JoinHostPort(host, strconv.Itoa(int(port))))
		if err != nil {
			stop()
			return nil, err
		}
		m.udp = ice.NewUDPMuxDefault(ice.UDPMuxParams{UDPConn: conn})
		m.release = stats.Track(stat.UdpServer, stat.Socket)
	}
	if port := snap.Uint16(KeyTCPPort); port != 0 {
		ln, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(int(port))))
		if err != nil {
			m.Close()
			return nil, err
		}
		m.tcp = ice.NewTCPMuxDefault(ice.TCPMuxParams{Listener: netx.TrackListener(ln, nil, stats)})
	}
	server, err := listenTURN(host, LoadSettings(snap), stats)
	if err != nil {
		m.Close()
		return nil, err
	}
	m.turn = server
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
	if m.turn != nil {
		if err := m.turn.Close(); err != nil {
			slog.Warn("关闭 TURN 监听失败", "err", err)
		}
	}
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
func (m *Manager) peer(cfg Settings, push bool, flow *rtcFlow) (*pion.PeerConnection, error) {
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
	// FFmpeg 推流指定 passive，推流时让 pion 选择互补角色。
	if !push {
		if err := se.SetAnsweringDTLSRole(pion.DTLSRoleServer); err != nil {
			return nil, err
		}
	}
	api, err := transportAPI(se, cfg, flow)
	if err != nil {
		return nil, err
	}
	return api.NewPeerConnection(pion.Configuration{})
}

// Play 注册协商中的会话，返回后由播放协程接管连接，HTTP 请求结束不会终止播放。
func (m *Manager) Play(src *media.Source, ip string, offer Offer, info media.MediaInfo, hooks *hook.Client) (string, string, error) {
	return m.start(&player{src: src, flow: m.newFlow(info, hooks, "play")}, ip, offer)
}

// Push 在两种信令入口共用推流会话，拒绝已经登记的同名源，避免抢占正在推送的流。
func (m *Manager) Push(req PublishRequest, offer Offer, hooks *hook.Client) (string, string, error) {
	info := req.outputTuple()
	if req.Registry.Find("rtsp", info.Vhost, info.App, info.Stream) != nil {
		return "", "", errors.New("already publishing")
	}
	p := &player{flow: m.newFlow(req.Info, hooks, "push"), push: &publisher{manager: m, PublishRequest: req, frames: make(chan inboundFrame), stats: newLossStats()}}
	return m.start(p, req.Sock.LocalIP, offer)
}

// start 只在协商成功后公布可删除的会话，和关闭共享端口的流程共用一个计数器。
// 允许超长：同一操作完成会话协商、注册、失败清理及关闭计数。
func (m *Manager) start(p *player, ip string, offer Offer) (string, string, error) {
	m.mu.Lock()
	if m.ctx.Err() != nil {
		if p.flow != nil {
			p.flow.counter.Close()
		}
		m.mu.Unlock()
		return "", "", net.ErrClosed
	}
	m.sessions.Add(1)
	m.mu.Unlock()
	snap := m.cfg.Snapshot()
	cfg := LoadSettings(snap)
	cfg.applyOffer(offer)
	pc, err := m.peer(cfg, p.push != nil, p.flow)
	if err != nil {
		if p.flow != nil {
			p.flow.counter.Close()
		}
		m.sessions.Done()
		return "", "", err
	}
	p.pc = pc
	p.registry = m.Sessions
	p.ctx, p.cancel = context.WithCancel(m.ctx)
	p.ready, p.alive = make(chan struct{}, 1), make(chan struct{}, 1)
	p.timeout = time.Duration(cfg.TimeoutSec) * time.Second
	if p.timeout == 0 {
		p.timeout = idleFallback
	}
	m.bindDataChannels(p)
	pc.OnConnectionStateChange(p.state)
	id, answer, err := p.negotiate(offer.SDP, ip, cfg, snap)
	if err != nil {
		p.close()
		m.sessions.Done()
		return "", "", err
	}
	p.token = rand.Text()
	p.viewID = m.viewSeq.Add(1)
	m.mu.Lock()
	m.active[id] = p
	m.mu.Unlock()
	go m.serve(id, p)
	return id, answer, nil
}

// serve 统一回收超时、失败和主动关闭的会话，退出后才释放共享端口的引用。
func (m *Manager) serve(id string, p *player) {
	defer m.sessions.Done()
	p.run()
	p.close()
	if p.flow != nil {
		p.flow.report(p.push == nil)
	}
	m.mu.Lock()
	delete(m.active, id)
	m.mu.Unlock()
}

// DeleteToken 返回该会话独立生成的删除凭据，避免和 ICE 密码混用。
func (m *Manager) DeleteToken(id string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if p := m.active[id]; p != nil {
		return p.token
	}
	return ""
}

// Delete 校验成功后立即摘除会话，防止重复请求再次命中已关闭的连接。
func (m *Manager) Delete(id, token string) (bool, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.active[id]
	if p == nil {
		return false, false
	}
	if p.token != token {
		return true, false
	}
	delete(m.active, id)
	p.cancel()
	return true, true
}

// player 独占 PeerConnection 与打包器，避免不同播放端争用 RTP 序号和订阅状态。
type player struct {
	flow         *rtcFlow
	enableVhost  bool
	roomPeer     bool
	icePolicy    int
	roomICE      roomICE
	pc           *pion.PeerConnection
	ctx          context.Context
	cancel       context.CancelFunc
	src          *media.Source
	ready, alive chan struct{}
	timeout      time.Duration
	outputs      []*playTrack
	token        string
	viewID       uint64          // 在观看者列表里的会话编号
	registry     *netx.Registry  // 会话登记表，为空时观看者只出现在观看者列表里
	kicked       <-chan struct{} // 被 kick_session 踢出观看者后关闭：停止下行，但不断开连接
	push         *publisher
	talk         *talkSession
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
	if p.flow != nil {
		defer p.flow.counter.Close()
	}
	p.cancel()
	p.finishRoomAllocation()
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
		if p.flow != nil && p.talk == nil {
			p.flow.rememberPeer(p.pc)
		}
	case <-p.ctx.Done():
		return
	case <-timer.C:
		return
	}
	if p.push != nil {
		p.push.run(p)
		return
	}
	if native, ok := p.src.Attachment().(rtspPackets); p.roomPeer && ok {
		if err := p.forwardPackets(native, proxy.PushSession{}); err != nil && !errors.Is(err, context.Canceled) {
			slog.Debug("房间媒体发送结束", "err", err)
		}
		return
	}
	if p.talk != nil {
		if err := p.startTalk(); err != nil {
			slog.Debug("对讲回传未启动", "err", err)
			return
		}
		defer p.talk.sender.Close()
	}
	p.play(timer)
}

// play 在握手后按协商方向收发，收到对端反馈或话筒数据才延长会话。
// 允许超长：同一个循环串行处理两个方向，确保取消或设备下线后统一回收连接。
func (p *player) play(timer *time.Timer) {
	var replay replayPacer
	var down <-chan ring.Item[media.FrameRef]
	var kicked <-chan struct{}
	if len(p.outputs) > 0 {
		sub := p.src.SubscribeRTP()
		if sub == nil {
			return
		}
		defer sub.Close()
		down = sub.C()
		for _, out := range p.outputs {
			if p.talk == nil && out.codec == media.CodecH264 {
				replay = replayPacer{left: sub.ReplayLen(), index: out.index}
				break
			}
		}
		defer p.listViewer()()
		kicked = p.kicked
		// 官方对讲只给下行读者上报。纯话筒和订阅失败的会话不保留上报地址。
		if p.talk != nil && p.flow != nil {
			p.flow.rememberPeer(p.pc)
		}
	}
	var mic <-chan media.Frame
	var deviceDone <-chan struct{}
	if p.talk != nil {
		mic, deviceDone = p.talk.frames, p.talk.deviceDone
	}
	var tail <-chan time.Time
	var deadline *time.Timer
	for _, out := range p.outputs {
		go p.receiveReports(out.sender)
		if out.flushH264 != nil && deadline == nil {
			deadline = time.NewTimer(sliceQuietTime)
			deadline.Stop()
			defer deadline.Stop()
		}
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
		case <-deviceDone:
			return
		case <-kicked:
			// 官方版踢掉观看者只结束观看会话，不断开 DTLS 和 ICE；这里停止下行，连接留给对端或超时去结束。
			down, kicked, tail = nil, nil, nil
		case f := <-mic:
			if !p.talk.sender.InputFrame(f) {
				return
			}
			timer.Reset(p.timeout)
		case <-tail:
			tail = nil
			if !p.flushSlices() {
				return
			}
		case item, ok := <-down:
			if !ok {
				p.flushSlices()
				return
			}
			f := item.Data.Value()
			if replay.left > 0 && !replay.wait(p.ctx, kicked, f) {
				down, kicked, tail = nil, nil, nil
				continue
			}
			for _, out := range p.outputs {
				if err := out.write(f); err != nil {
					slog.Debug("WebRTC 发送中断", "err", err)
					return
				}
				if out.flushH264 != nil && f.Codec == out.codec && f.TrackIndex() == out.index {
					deadline.Reset(sliceQuietTime)
					tail = deadline.C
				}
			}
		}
	}
}

// flushSlices 在播放循环里串行发送剩余切片，避免定时器并发改写打包器和序号。
func (p *player) flushSlices() bool {
	for _, out := range p.outputs {
		if out.flushH264 != nil {
			if err := out.writePackets(out.flushH264()); err != nil {
				slog.Debug("WebRTC 末片发送中断", "err", err)
				return false
			}
		}
	}
	return true
}

// receiveReports 读取并交给 pion 的拦截器处理 RTCP，合并同一时刻的多个续期通知。
func (p *player) receiveReports(sender *pion.RTPSender) {
	for {
		packets, _, err := sender.ReadRTCP()
		if err != nil {
			if p.ctx.Err() == nil {
				slog.Debug("WebRTC 收到对端关闭", "err", err)
				p.cancel()
			}
			return
		}
		for _, packet := range packets {
			switch packet.(type) {
			case *rtcp.PictureLossIndication, *rtcp.FullIntraRequest:
				p.requestKeyFrame()
			}
		}
		select {
		case p.alive <- struct{}{}:
		default:
		}
	}
}
