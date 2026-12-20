package webrtc

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/pion/sdp/v3"
	pion "github.com/pion/webrtc/v4"
)

const (
	// 临时房间和来宾后缀各自独立生成，避免并发访问同一个房间时误配。
	ringingPrefix = "ringing_"
	roomSuffixLen = 16
)

// peerLink 记录一次呼叫的地址和方向，候选消息和离开通知都沿用这组标识。
type peerLink struct {
	conn                *websocket.Conn
	room, guest, sender string
}

// peerServers 只取注册应答的第一个服务器，未开启 ICE 监听时使用本机候选直连。
func peerServers(raw any) []pion.ICEServer {
	item, _ := raw.(map[string]any)
	endpoint, _ := item["url"].(string)
	base, _, _ := strings.Cut(endpoint, "?")
	if base == "" || strings.HasSuffix(base, ":0") {
		return nil
	}
	if strings.HasPrefix(base, "stun:") {
		return []pion.ICEServer{{URLs: []string{base}}}
	}
	username, _ := item["ufrag"].(string)
	pwd, _ := item["pwd"].(string)
	return []pion.ICEServer{{URLs: []string{endpoint}, Username: username, Credential: pwd}}
}

// connectRoom 为每次主叫独立注册一个临时房间，连接成功后由监听协程持有到代理退出。
func (p *player) connectRoom(u *url.URL, push bool) error {
	info, err := media.ParseMediaInfo(u.String(), p.enableVhost)
	if err != nil {
		return err
	}
	room := u.Query().Get("peer_room_id")

	endpoint := url.URL{Scheme: u.Scheme, Host: u.Host, Path: signalPath}
	k := keeper{id: ringingPrefix + rand.Text()[:roomSuffixLen], endpoint: endpoint.String()}
	ctx, cancel := context.WithTimeout(p.ctx, clientTimeout)
	defer cancel()
	conn, err := k.connect(ctx)
	if err != nil {
		return err
	}
	link := peerLink{conn: conn, room: room, guest: k.id + "_" + rand.Text()[:roomSuffixLen]}
	link.sender = link.guest
	if err = p.pc.SetConfiguration(pion.Configuration{ICEServers: k.ice}); err == nil {
		err = link.call(ctx, p.pc, info, push)
	}
	if err != nil {
		_ = conn.CloseNow() // 尽力清理：协商失败时注销临时房间
		return err
	}
	p.roomPeer = true
	go link.listen(p, k.id)
	select {
	case <-p.ready:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// 允许超长：一次协商只读到匹配应答为止，避免并发读取同一连接。
// call 先用事务号、目标和来宾匹配应答，收到正确的应答后才发送本地候选。
func (l peerLink) call(ctx context.Context, pc *pion.PeerConnection, info media.MediaInfo, push bool) error {
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		return err
	}
	if err = pc.SetLocalDescription(offer); err != nil {
		return err
	}
	kind := "play"
	if push {
		kind = "push"
	}
	tx := transactionID()
	request := map[string]any{"class": "request", "method": "call", "transaction_id": tx, "room_id": l.room, "guest_id": l.guest, "vhost": info.Vhost, "app": info.App, "stream": info.Stream, "type": kind, "sdp": offer.SDP}
	if err = sendSignal(ctx, l.conn, request); err != nil {
		return err
	}
	for {
		var msg map[string]any
		if err = wsjson.Read(ctx, l.conn, &msg); err != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return errors.New("recv response timeout")
			}
			return err
		}
		if msg["transaction_id"] != tx || msg["method"] != "call" || msg["room_id"] != l.room || msg["guest_id"] != l.guest {
			continue
		}
		switch msg["class"] {
		case "reject":
			return fmt.Errorf("call refuses by server, reason: %v", msg["reason"])
		case "accept":
			answer, _ := msg["sdp"].(string)
			if err = pc.SetRemoteDescription(pion.SessionDescription{Type: pion.SDPTypeAnswer, SDP: answer}); err != nil {
				return err
			}
			return l.sendCandidates(ctx, pc)
		}
	}
}

// bundleCredentials 优先使用 BUNDLE 首个媒体段的凭据，缺少时沿用会话级属性，不能用空值匹配候选。
func bundleCredentials(desc *sdp.SessionDescription) (string, string, bool) {
	if len(desc.MediaDescriptions) == 0 {
		return "", "", false
	}
	md := desc.MediaDescriptions[0]
	user, hasUser := md.Attribute("ice-ufrag")
	if !hasUser {
		user, hasUser = desc.Attribute("ice-ufrag")
	}
	pwd, hasPwd := md.Attribute("ice-pwd")
	if !hasPwd {
		pwd, hasPwd = desc.Attribute("ice-pwd")
	}
	return user, pwd, hasUser && hasPwd && user != "" && pwd != ""
}

// sendCandidates 只转发 BUNDLE 共用的第一组候选，凭证取自同一个真实的 ICE 传输。
func (l peerLink) sendCandidates(ctx context.Context, pc *pion.PeerConnection) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-pion.GatheringCompletePromise(pc):
	}
	desc, err := NormalizeOffer(pc.LocalDescription().SDP)
	if err != nil {
		return err
	}
	user, pwd, ok := bundleCredentials(desc)
	if !ok {
		return errors.New(invalidOrigin)
	}
	md := desc.MediaDescriptions[0]
	for _, attr := range md.Attributes {
		if attr.Key != "candidate" {
			continue
		}
		msg := map[string]any{"class": "indication", "method": "candidate", "transaction_id": transactionID(), "room_id": l.room, "guest_id": l.guest, "sender": l.sender, "candidate": attr.Value, "ufrag": user, "pwd": pwd}
		if err := sendSignal(ctx, l.conn, msg); err != nil {
			return err
		}
	}
	return nil
}

// addCandidate 只处理同一通话的有效候选。对端断线或挂断时通知媒体循环立即收尾。
func (l peerLink) addCandidate(pc *pion.PeerConnection, msg map[string]any) error {
	if msg["class"] != "indication" || msg["room_id"] != l.room || msg["guest_id"] != l.guest {
		return nil
	}
	if msg["method"] == "bye" {
		return errors.New("deleted by websocket signaling server")
	}
	candidate, _ := msg["candidate"].(string)
	tx, _ := msg["transaction_id"].(string)
	if msg["method"] != "candidate" || candidate == "" || tx == "" {
		return nil
	}
	remote, err := NormalizeOffer(pc.RemoteDescription().SDP)
	if err != nil {
		return err
	}
	user, pwd, ok := bundleCredentials(remote)
	if !ok || msg["ufrag"] != user || msg["pwd"] != pwd {
		return nil
	}
	return pc.AddICECandidate(pion.ICECandidateInit{Candidate: candidate})
}

// listen 用独立的读取上下文保证代理退出时还能发送离开通知，远端断开也会同步停止媒体。
func (l peerLink) listen(p *player, id string) {
	defer p.cancel()
	defer l.conn.CloseNow() // 尽力清理：释放这次呼叫的独立信令连接
	ctx, cancel := context.WithCancel(context.WithoutCancel(p.ctx))
	defer cancel()
	frames := make(chan map[string]any)
	go readKeeper(ctx, l.conn, frames)
	for {
		select {
		case <-p.ctx.Done():
			l.bye(ctx)
			if err := sendSignal(ctx, l.conn, map[string]any{"class": "request", "method": "unregister", "transaction_id": transactionID(), "room_id": id}); err != nil {
				slog.Debug("注销临时房间失败", "err", err)
			}
			return
		case msg, ok := <-frames:
			if !ok {
				return
			}
			if err := l.addCandidate(p.pc, msg); err != nil {
				slog.Debug("房间呼叫结束", "err", err)
				return
			}
		}
	}
}

// bye 在本地媒体结束时通知对端，防止对端仅靠超时判断成员状态。
func (l peerLink) bye(ctx context.Context) {
	msg := map[string]any{"class": "indication", "method": "bye", "transaction_id": transactionID(), "room_id": l.room, "guest_id": l.guest, "sender": l.sender}
	if err := sendSignal(ctx, l.conn, msg); err != nil {
		slog.Debug("通知挂断失败", "err", err)
	}
}
