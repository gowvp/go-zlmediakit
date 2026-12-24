package rtpsender

import (
	"context"
	"errors"
	"slices"
	"sync"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/netx"
	"github.com/gowvp/go-zlmediakit/internal/ring"
	"github.com/gowvp/go-zlmediakit/internal/rtpserver"
)

// entry 让连接和订阅一起退出，避免替换同一 SSRC 后旧回调误删新连接。
type entry struct {
	sender  *Sender
	sub     *ring.Subscriber[media.FrameRef]
	limited bool
	ready   chan struct{}
}

// MuxController 随媒体源关闭，每路外发独立占用一项，允许同一个 SSRC 发往多个目标。
type MuxController struct {
	m         *media.Muxer
	portRange string
	mu        sync.Mutex
	sends     []*entry
	closed    bool
}

// ForMuxer 将控制器放在媒体源上，避免进程级表一直持有已下线的流。
func ForMuxer(m *media.Muxer, portRange string) *MuxController {
	return m.SenderController(func() media.SenderController { return &MuxController{m: m, portRange: portRange} }).(*MuxController)
}

// StartSendRtp 完成轨道登记和订阅后才回复成功，后续列表和停止请求可以立即看到这路连接。
func (c *MuxController) StartSendRtp(ctx context.Context, args Args, talk TalkTransport, cb func(uint16, error)) {
	c.m.EnsureFrameRing()
	s := NewSender(args, c.portRange)
	tcp := args.ConType == ConTCPActive || args.ConType == ConTCPPassive || talk != nil && !talk.UDP()
	e := &entry{sender: s, limited: args.EnableOriginRecvLimit && tcp}
	s.SetOnClose(func(err error) { c.remove(e, err) })
	tracks := c.m.Tracks(false)
	s.Start(ctx, talk, func(port uint16, err error) {
		if err != nil {
			s.Close()
			cb(port, err)
			return
		}
		for _, track := range tracks {
			s.AddTrack(track)
		}
		s.AddTrackCompleted()
		e.sub = c.m.Subscribe(ring.SubOptions{})
		if !c.register(ctx, e) {
			e.stop()
			cb(0, ErrClosed)
			return
		}
		go e.pump(c)
		cb(port, nil)
	})
}

// register 在同一把锁下替换旧连接；关闭连接会通知订阅者，需放到锁外执行。
func (c *MuxController) register(ctx context.Context, e *entry) bool {
	c.mu.Lock()
	if c.closed || ctx.Err() != nil {
		c.mu.Unlock()
		return false
	}
	select {
	case <-e.sender.stopCh:
		c.mu.Unlock()
		return false
	default:
	}
	var old []*entry
	if !e.sender.args.SSRCMultiSend {
		old = c.take(e.sender.args.SSRC)
	}
	c.sends = append(c.sends, e)
	c.mu.Unlock()
	for _, item := range old {
		item.stop()
	}
	return true
}

// pump 串行调用编码器，订阅丢失后同步断开，避免无消费端的连接继续占用端口。
func (e *entry) pump(c *MuxController) {
	for it := range e.sub.C() {
		e.sender.InputFrame(it.Data.Value())
		if e.limited && len(e.sub.C()) == 0 {
			c.resume(e)
		}
	}
	e.sender.Flush()
	e.sender.Close()
}

// stop 先关网络解除阻塞的写入，再取消订阅以结束推送协程。
func (e *entry) stop() {
	e.sender.Close()
	if e.sub != nil {
		e.sub.Close()
	}
}

// remove 只处理仍然登记的连接。主动停止和源关闭已经摘表，不发异常停止通知。
func (c *MuxController) remove(e *entry, err error) {
	c.mu.Lock()
	if !slices.Contains(c.sends, e) {
		c.mu.Unlock()
		return
	}
	id := e.sender.args.SSRC
	removed := c.take(id)
	c.mu.Unlock()
	for _, item := range removed {
		item.stop()
	}
	if err != nil {
		code, msg := netx.SockErrCode(err), netx.ErrText(err)
		if errors.Is(err, errWaitUDP) || errors.Is(err, errWaitTCP) || errors.Is(err, errWaitRR) {
			code, msg = netx.SockTimeout, err.Error()
		} else if errors.Is(err, rtpserver.ErrTalkDisconnected) {
			code, msg = netx.SockOther, err.Error()
		}
		c.m.EmitSendRtpStopped(id, msg, code)
	}
}

// take 在控制器锁内一次扫描摘除指定 SSRC 的全部连接，空串代表停止所有外发。
func (c *MuxController) take(id string) []*entry {
	var removed []*entry
	c.sends = slices.DeleteFunc(c.sends, func(e *entry) bool {
		if id != "" && e.sender.args.SSRC != id {
			return false
		}
		removed = append(removed, e)
		return true
	})
	return removed
}

// StopSendRtp 返回是否命中过连接，重复停止时由接口返回官方错误。
func (c *MuxController) StopSendRtp(id string) bool {
	c.mu.Lock()
	removed := c.take(id)
	c.mu.Unlock()
	for _, e := range removed {
		e.stop()
	}
	return len(removed) > 0
}

// Close 阻止未完成的连接在源关闭后登记，并关闭仍在等对端的监听器。
func (c *MuxController) Close() {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	c.StopSendRtp("")
}

// ListInfo 记录单个发送端对外公开的流量统计。
type ListInfo struct {
	SSRC                   string
	BytesSpeed, TotalBytes uint64
}

// List 按官方列表的逆登记顺序返回每个目标，重复 SSRC 也占独立的一行。
func (c *MuxController) List() []ListInfo {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]ListInfo, 0, len(c.sends))
	for _, e := range slices.Backward(c.sends) {
		s := e.sender
		out = append(out, ListInfo{SSRC: s.args.SSRC, BytesSpeed: s.SendSpeed(), TotalBytes: s.SendTotalBytes()})
	}
	return out
}
