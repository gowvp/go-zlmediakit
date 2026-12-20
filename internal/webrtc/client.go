package webrtc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	pion "github.com/pion/webrtc/v4"
)

const (
	// maxClientURL 限制代理的信令地址和附加查询参数总长度。
	maxClientURL = 8192
	// 媒体协商只接收 SDP，限制异常响应占用的内存。
	maxAnswerBytes = 1 << 20
	// 信令和 ICE 握手共用超时，连接建立后由媒体会话自己计时。
	clientTimeout = 10 * time.Second
)

// clientPeer 创建独立的 ICE-full 连接，避免把服务端共享端口的凭证带到主动发起的请求中。
func clientPeer(ctx context.Context, snap *config.Snapshot) (*player, error) {
	cfg := LoadSettings(snap)
	cfg.ExternIP, cfg.IceUfrag, cfg.IcePwd = "", "", ""
	var se pion.SettingEngine
	if err := cfg.ApplySettingEngine(&se); err != nil {
		return nil, err
	}
	se.SetLite(false)
	se.SetIncludeLoopbackCandidate(true)
	p := &player{icePolicy: cfg.IceTransportPolicy}
	if p.icePolicy == roomRelayOnly {
		if err := p.roomICE.prepareRelayNetwork(&se); err != nil {
			return nil, err
		}
	}
	api, err := transportAPI(se, cfg, nil)
	if err != nil {
		return nil, err
	}
	pc, err := api.NewPeerConnection(pion.Configuration{})
	if err != nil {
		return nil, err
	}
	p.pc = pc
	p.ready, p.alive = make(chan struct{}, 1), make(chan struct{}, 1)
	p.timeout = time.Duration(cfg.TimeoutSec) * time.Second
	if p.timeout <= 0 {
		p.timeout = idleFallback
	}
	p.ctx, p.cancel = context.WithCancel(ctx)
	p.enableVhost = snap.Bool("general.enableVhost")
	pc.OnConnectionStateChange(p.state)
	return p, nil
}

// clientURL 选择信令协议，房间呼叫保留媒体路径，普通代理把路径转为 WHIP 或 WHEP 参数。
func clientURL(raw string, push bool) (string, error) {
	if len(raw) > maxClientURL {
		return "", errors.New("illegal webrtc url")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "webrtc" && u.Scheme != "webrtcs") {
		return "", errors.New("illegal webrtc url")
	}
	app, stream, _ := strings.Cut(strings.TrimPrefix(u.Path, "/"), "/")
	if app == "" || stream == "" {
		return "", errors.New("illegal webrtc url")
	}
	if protocol := u.Query().Get("signaling_protocols"); protocol != "" {
		mode, err := strconv.Atoi(protocol)
		if err != nil {
			return "", errors.New("stoi")
		}
		switch mode {
		case 1:
			u.Scheme = "ws" + strings.TrimPrefix(u.Scheme, "webrtc")
			return u.String(), nil
		case 0:
		default:
			return "", fmt.Errorf("not support signaling_protocols: %d", mode)
		}
	}
	u.Scheme = "http" + strings.TrimPrefix(u.Scheme, "webrtc")
	u.Path, u.RawPath, u.Fragment = "/index/api/whep", "", ""
	if push {
		u.Path = "/index/api/whip"
	}
	args := "app=" + url.QueryEscape(app) + "&stream=" + url.QueryEscape(stream)
	if u.RawQuery != "" {
		args += "&" + u.RawQuery
	}
	u.RawQuery = args
	return u.String(), nil
}

// connectClient 只在 DTLS 建立后交给媒体读写方，首包到达前的失败会同步传给调用者。
// 允许超长：按顺序处理一次请求的 offer、answer 和连接结果，三个阶段共用一次超时。
func (p *player) connectClient(raw string, push bool) error {
	endpoint, err := clientURL(raw, push)
	if err != nil {
		return err
	}
	if strings.HasPrefix(endpoint, "ws") {
		u, err := url.Parse(endpoint)
		if err != nil {
			return err
		}
		return p.connectRoom(u, push)
	}
	offer, err := p.pc.CreateOffer(nil)
	if err != nil {
		return err
	}
	if err = p.pc.SetLocalDescription(offer); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(p.ctx, clientTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(offer.SDP))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/sdp")
	httpClient := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close() // 尽力清理：会话建立后不再需要 HTTP 响应
	body, err := io.ReadAll(io.LimitReader(res.Body, maxAnswerBytes+1))
	if err != nil {
		return err
	}
	if res.StatusCode != http.StatusCreated || len(body) > maxAnswerBytes || len(body) == 0 {
		return fmt.Errorf("WebRTC SDP answer: %s", res.Status)
	}
	if err = p.pc.SetRemoteDescription(pion.SessionDescription{Type: pion.SDPTypeAnswer, SDP: string(body)}); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-p.ready:
		return nil
	}
}
