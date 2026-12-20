package rtpserver

import (
	"errors"
	"net"
	"sync"
	"time"
)

// ErrTalkDisconnected 只表示对讲目标连接已经关闭，其他传输错误保留原始原因。
var ErrTalkDisconnected = errors.New("dst socket disconnected")

// talkTransport 是 Process 上复用的对讲发送通道，实现 rtpsender.TalkTransport。
type talkTransport struct {
	mu      sync.Mutex
	udp     bool
	udpC    net.PacketConn
	peer    net.Addr
	tcp     net.Conn
	retired bool
	users   int
	held    *sockPair
}

// BindTalkUDP 在对讲模式下绑定可回发的 UDP 通道与对端地址。
func (p *Process) BindTalkUDP(pc net.PacketConn, peer net.Addr) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.talk == nil && !p.closed {
		p.talk = &talkTransport{udp: true, udpC: pc, peer: peer}
	}
}

// BindTalkTCP 在对讲模式下绑定可回发的 TCP 连接。
func (p *Process) BindTalkTCP(c net.Conn) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.talk == nil && !p.closed {
		p.talk = &talkTransport{tcp: c}
	}
}

// Done 让没有下行订阅的对讲会话也能在设备下线时及时归还连接。
func (p *Process) Done() <-chan struct{} { return p.stop }

// TalkTransport 返回对讲传输；还没有收流时为 nil。
func (p *Process) TalkTransport() *talkTransport {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.talk
}

// Send 直接写入对讲启动时选中的连接。对端已经断开时，官方通知使用专门的错误文字。
func (t *talkTransport) Send(pkt []byte, _ bool, offset int) error {
	if t.udp {
		_, err := t.udpC.WriteTo(pkt[offset:], t.peer)
		return err
	}
	_, err := t.tcp.Write(pkt[offset:])
	if errors.Is(err, net.ErrClosed) {
		return ErrTalkDisconnected
	}
	return err
}

// UDP 返回对讲是否采用 UDP 传输。
func (t *talkTransport) UDP() bool { return t.udp }

// Acquire 在目标关闭前登记一个发送者，和目标下线互斥，避免关闭后又接入新的发送者。
func (t *talkTransport) Acquire() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.retired || t.udpC == nil && t.tcp == nil {
		return false
	}
	t.users++
	return true
}

// Release 释放一个发送者。只有已下线目标的最后一路外发停止时才归还 UDP 端口。
func (t *talkTransport) Release() {
	t.mu.Lock()
	t.users--
	var pair *sockPair
	if t.users == 0 {
		pair, t.held = t.held, nil
	}
	t.mu.Unlock()
	if pair != nil {
		pair.release()
	}
}

// keepTalkUDP 让现有发送者接手目标的 UDP 端口。停止收包但保留写入，避免一处下线打断多路语音。
func (p *Process) keepTalkUDP(pair *sockPair) bool {
	t := p.TalkTransport()
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.retired = true
	if !t.udp || t.users == 0 || t.udpC != pair.rtp {
		return false
	}
	if err := t.udpC.SetReadDeadline(time.Now()); err != nil {
		logClose(err)
		return false
	}
	closeQuiet(pair.rtcp)
	t.held = &sockPair{rtp: pair.rtp, pool: pair.pool, pos: pair.pos}
	return true
}

// LocalPort 返回对讲复用的真实收流端口，让调用方能确认双向通道使用同一连接。
func (t *talkTransport) LocalPort() uint16 {
	if t.udp {
		return portOf(t.udpC)
	}
	return uint16(t.tcp.LocalAddr().(*net.TCPAddr).Port)
}
