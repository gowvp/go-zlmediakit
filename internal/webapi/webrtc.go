package webapi

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"

	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/httpx"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/webrtc"
)

const (
	// RTC 信令使用原始 SDP 请求体，独立于表单解析。
	rtcPath       = "/index/api/webrtc"
	whipPath      = "/index/api/whip"
	whepPath      = "/index/api/whep"
	deleteRTCPath = "/index/api/delete_webrtc"
	// 官方版通过 HTTP 暴露这些断言的完整文本和源文件行号。
	rtcEmpty  = "Assertion failed: (!offer.empty(), http body(webrtc offer sdp) is empty), function operator(), file /opt/media/ZLMediaKit/server/WebApi.cpp, line 2214."
	whipEmpty = "Assertion failed: (!offer.empty(), http body(webrtc offer sdp) is empty), function operator(), file /opt/media/ZLMediaKit/server/WebApi.cpp, line 2236."
	rtcMethod = "Assertion failed: (allArgs.parser.method() == \"DELETE\", http method is not DELETE: %s), function operator(), file /opt/media/ZLMediaKit/server/WebApi.cpp, line 2265."
)

// playWebRTC 按原生接口的校验顺序处理推拉流，失败时由 API 框架返回 JSON。
func (c *call) playWebRTC() error {
	if err := c.require(`"type"`); err != nil {
		return err
	}
	body, err := io.ReadAll(c.r.Body)
	if err != nil {
		return err
	}
	if len(body) == 0 {
		return errors.New(rtcEmpty)
	}
	kind := c.Value("type")
	if kind != "play" && kind != "talk" && kind != "push" {
		return errors.New("the type can not supported")
	}
	if err := c.require(`"app", "stream"`); err != nil {
		return err
	}
	id, answer, err := c.exchangeRTC(kind == "push", string(body))
	if err != nil {
		return err
	}
	c.val["id"], c.val["type"], c.val["sdp"] = id, "answer", answer
	return nil
}

// whipWhep 将同一套协商结果封装成原始 SDP 或错误文本，地址里的令牌只允许删除本次会话。
func (c *call) whipWhep() error {
	if err := c.require(`"app", "stream"`); err != nil {
		return err
	}
	body, err := io.ReadAll(c.r.Body)
	if err != nil {
		return err
	}
	if len(body) == 0 {
		return errors.New(whipEmpty)
	}
	id, answer, err := c.exchangeRTC(c.path == whipPath, string(body))
	status, content, token := http.StatusCreated, "application/sdp", ""
	if err != nil {
		status, content, answer = http.StatusNotAcceptable, "text/plain", err.Error()
	} else {
		token = c.api.opts.RTC.DeleteToken(id)
	}
	scheme := "http"
	if c.r.TLS != nil {
		scheme = "https"
	}
	q := url.Values{"id": {id}, "token": {token}}
	c.setHeader("Location", scheme+"://"+c.r.Host+deleteRTCPath+"?"+q.Encode())
	c.setHeader("Content-Type", content)
	c.rtcReply(status, answer)
	return nil
}

// deleteRTC 只核对会话令牌，和官方版一样不使用 API 密钥。
func (c *call) deleteRTC() error {
	if err := c.require(`"id", "token"`); err != nil {
		return err
	}
	if c.r.Method != http.MethodDelete {
		return fmt.Errorf(rtcMethod, c.r.Method)
	}
	var found, authorized bool
	if m := c.api.opts.RTC; m != nil {
		found, authorized = m.Delete(c.Value("id"), c.Value("token"))
	}
	switch {
	case !found:
		c.rtcReply(http.StatusNotFound, "id not found")
	case !authorized:
		c.rtcReply(http.StatusUnauthorized, "token incorrect")
	default:
		c.rtcReply(http.StatusOK, "")
	}
	return nil
}

// rtcReply 交给 HTTP 核心统一处理连接与写错误，保留接口指定的原始 Content-Type。
func (c *call) rtcReply(status int, body string) {
	c.replied = true
	c.api.hs.Respond(c.w, c.r.Request, httpx.Reply{Status: status, Headers: c.headers, ContentType: "application/json", Body: []byte(body)})
}

// 允许超长：同一处按官方顺序构造鉴权地址、查找来源和分发会话，避免对讲漏过播放鉴权。
// exchangeRTC 让鉴权拿到带会话标识的 RTC 地址，只有播放查流时才切换成 RTSP。
func (c *call) exchangeRTC(push bool, sdp string) (string, string, error) {
	req := c.r.Request
	sock := media.SockInfo{PeerIP: httpx.ConnIP(req), PeerPort: uint16(httpx.PeerPort(req)), Identifier: c.api.hs.SessionID(req)}
	if a, ok := req.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr); ok {
		sock.LocalIP = a.IP.String()
		sock.LocalPort = uint16(a.Port)
	}
	raw := "rtc://" + req.Host + "/" + c.Value("app") + "/" + c.Value("stream") + "?" + req.URL.RawQuery + "&session=" + sock.Identifier
	info, err := media.ParseMediaInfo(raw, c.api.cfg.Snapshot().Bool("general.enableVhost"))
	if err != nil {
		return "", "", err
	}
	offer := webrtc.Offer{
		SDP: sdp, PreferredTCP: c.Value("preferred_tcp"), RembBitRate: c.Value("remb_bitrate"),
		CandUDP: c.Value("cand_udp"), CandTCP: c.Value("cand_tcp"),
	}
	opts := c.api.opts
	if push {
		opt := media.NewProtocolOption(c.api.cfg.Snapshot())
		if opts.Hooks != nil {
			opt, err = opts.Hooks.Publish(req.Context(), info, media.OriginRTCPush, hook.SessionFrom(&sock))
			if err != nil {
				return "", "", err
			}
		}
		if opts.RTC == nil {
			return "", "", errors.New("stream not found")
		}
		return opts.RTC.Push(webrtc.PublishRequest{Info: info, Sock: sock, Option: opt, Registry: opts.Media, Outputs: opts.RTCOutputs}, offer, opts.Hooks)
	}
	if opts.Hooks != nil {
		if err := opts.Hooks.Play(req.Context(), info, hook.SessionFrom(&sock)); err != nil {
			return "", "", err
		}
	}
	lookup := info
	lookup.Schema = "rtsp"
	src := opts.Media.FindWait(req.Context(), lookup, &sock)
	if src == nil || opts.RTC == nil {
		return "", "", errors.New("stream not found")
	}
	if c.path == rtcPath && c.Value("type") == "talk" {
		return opts.RTC.Talk(src, sock.LocalIP, offer, info, opts.Hooks)
	}
	return opts.RTC.Play(src, sock.LocalIP, offer, info, opts.Hooks)
}
