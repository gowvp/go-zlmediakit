package webrtc

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"

	"github.com/coder/websocket"
	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/media"
	pion "github.com/pion/webrtc/v4"
)

// maxPendingCandidates 限制单路等待鉴权期间缓存的候选数，慢呼叫不能阻塞其他成员和心跳。
const maxPendingCandidates = 32

// RoomMedia 让信令呼叫与 HTTP 协商使用同一份鉴权、媒体源和输出。
type RoomMedia struct {
	RTC      *Manager
	Hooks    *hook.Client
	Registry *media.Registry
	Outputs  map[media.OutputKind]media.OutputFactory
}

// inboundCall 的生命周期限于一次注册。transport 由房间锁保护，协商成功后才对列表可见。
type inboundCall struct {
	peerLink
	transport  string
	cancel     context.CancelFunc
	candidates chan map[string]any
}

// dispatch 只在信令读循环里分配呼叫，用独立协程等待鉴权和媒体，避免阻塞并发请求。
func (k *keeper) dispatch(ctx context.Context, conn *websocket.Conn, msg map[string]any, wg *sync.WaitGroup) {
	guest, _ := msg["guest_id"].(string)
	tx, _ := msg["transaction_id"].(string)
	if msg["room_id"] != k.id || guest == "" || tx == "" {
		return
	}
	k.rooms.mu.Lock()
	defer k.rooms.mu.Unlock()
	c := k.calls[guest]
	if msg["class"] == "request" && msg["method"] == "call" && c == nil {
		run, stop := context.WithCancel(ctx)
		c = &inboundCall{peerLink: peerLink{conn: conn, room: k.id, guest: guest, sender: k.id}, cancel: stop, candidates: make(chan map[string]any, maxPendingCandidates)}
		k.calls[guest] = c
		wg.Go(func() { k.answer(ctx, run, c, msg) })
		return
	}
	if c == nil || msg["class"] != "indication" {
		return
	}
	switch msg["method"] {
	case "bye":
		c.cancel()
	case "candidate":
		select {
		case c.candidates <- msg:
		default:
			c.cancel()
		}
	}
}

// answer 为每个来宾独立处理拒绝、应答和结束。首个候选只在应答之后发送。
func (k *keeper) answer(link, ctx context.Context, c *inboundCall, msg map[string]any) {
	defer c.cancel()
	defer func() {
		k.rooms.mu.Lock()
		delete(k.calls, c.guest)
		k.rooms.mu.Unlock()
	}()
	p, id, err := k.accept(ctx, msg)
	if p != nil {
		defer p.close()
	}
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		delete(msg, "sdp")
		msg["class"], msg["reason"] = "reject", err.Error()
		if err := sendSignal(link, c.conn, msg); err != nil {
			slog.Debug("拒绝呼叫失败", "err", err)
		}
		return
	}
	k.rooms.mu.Lock()
	c.transport = id
	k.rooms.mu.Unlock()
	msg["class"], msg["sdp"] = "accept", peerAnswer(p.pc.LocalDescription().SDP)
	if err := sendSignal(link, c.conn, msg); err != nil {
		slog.Debug("呼叫应答失败", "err", err)
		return
	}
	if err := c.sendCandidates(link, p.pc); err != nil {
		slog.Debug("发送候选失败", "err", err)
		return
	}
	c.serve(p)
	if ctx.Err() == nil {
		c.bye(link)
	}
}

// peerAnswer 把候选留给独立信令帧传递，避免应答中提前结束候选收集。按 SDP 行数线性处理。
func peerAnswer(raw string) string {
	var out strings.Builder
	for line := range strings.SplitAfterSeq(raw, "\n") {
		if !strings.HasPrefix(line, "a=candidate:") && !strings.HasPrefix(line, "a=end-of-candidates") {
			out.WriteString(line)
		}
	}
	return out.String()
}

// serve 在同一条通话内并行处理媒体和晚到的候选，退出前等待媒体注销。
func (c *inboundCall) serve(p *player) {
	done := make(chan struct{})
	go func() { defer close(done); defer p.cancel(); p.run() }()
	for {
		select {
		case <-p.ctx.Done():
			<-done
			return
		case candidate := <-c.candidates:
			if err := c.addCandidate(p.pc, candidate); err != nil {
				slog.Debug("接收候选失败", "err", err)
				p.cancel()
			}
		}
	}
}

// accept 在接通媒体前完成鉴权和协商，使用独立的 ICE-full 传输，不占用 HTTP 服务端的共享端口。
func (k *keeper) accept(ctx context.Context, msg map[string]any) (*player, string, error) {
	svc := k.rooms.Media
	if svc.RTC == nil || svc.Registry == nil {
		return nil, "", errors.New("stream not found")
	}
	for _, key := range []string{"app", "stream", "vhost", "sdp", "type"} {
		if value, ok := msg[key].(string); !ok || value == "" {
			return nil, "", errors.New("invalid call")
		}
	}
	snap := k.rooms.cfg.Snapshot()
	p, err := clientPeer(ctx, snap)
	if err != nil {
		return nil, "", err
	}
	if err = p.pc.SetConfiguration(pion.Configuration{ICEServers: k.ice}); err == nil {
		err = svc.prepare(p, k.sock, msg)
	}
	if err != nil {
		p.close()
		return nil, "", err
	}
	p.roomPeer = true
	svc.RTC.bindDataChannels(p)
	id, _, err := p.negotiate(msg["sdp"].(string), k.sock.LocalIP, LoadSettings(snap), snap)
	if err != nil {
		p.close()
		return nil, "", err
	}
	return p, id, nil
}

// prepare 使用来宾标识构造会话，先走对应的 Hook，再查找源或建立推流输出。
func (svc RoomMedia) prepare(p *player, sock media.SockInfo, msg map[string]any) error {
	sock.Identifier = msg["guest_id"].(string)
	raw := "rtc://" + media.DefaultVhost + "/" + msg["app"].(string) + "/" + msg["stream"].(string) + "?&session=" + sock.Identifier
	info, err := media.ParseMediaInfo(raw, p.enableVhost)
	if err != nil {
		return err
	}
	switch msg["type"] {
	case "play":
		if svc.Hooks != nil {
			if err := svc.Hooks.Play(p.ctx, info, hook.SessionFrom(&sock)); err != nil {
				return err
			}
		}
		info.Schema = media.SchemaRTSP
		p.src = svc.Registry.FindWait(p.ctx, info, &sock)
		if p.src == nil {
			return errors.New("stream not found")
		}
	case "push":
		opt := media.NewProtocolOption(svc.RTC.cfg.Snapshot())
		if svc.Hooks != nil {
			opt, err = svc.Hooks.Publish(p.ctx, info, media.OriginRTCPush, hook.SessionFrom(&sock))
			if err != nil {
				return err
			}
		}
		req := PublishRequest{Info: info, Sock: sock, Option: opt, Registry: svc.Registry, Outputs: svc.Outputs}
		tuple := req.outputTuple()
		if svc.Registry.Find(media.SchemaRTSP, tuple.Vhost, tuple.App, tuple.Stream) != nil {
			return errors.New("already publishing")
		}
		p.push = &publisher{manager: svc.RTC, PublishRequest: req, frames: make(chan inboundFrame)}
	default:
		return errors.New("the type can not supported")
	}
	return nil
}
