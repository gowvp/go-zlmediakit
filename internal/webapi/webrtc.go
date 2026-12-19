package webapi

import (
	"errors"
	"io"
	"net"
	"net/http"

	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/httpx"
	"github.com/gowvp/go-zlmediakit/internal/media"
)

const (
	// rtcPath 使用原始 SDP 请求体，独立于其他接口的表单解析。
	rtcPath = "/index/api/webrtc"
	// rtcEmpty 是 WebApi.cpp 空正文的固定断言文本，调用方可以直接看到。
	rtcEmpty = "Assertion failed: (!offer.empty(), http body(webrtc offer sdp) is empty), function operator(), file /opt/media/ZLMediaKit/server/WebApi.cpp, line 2214."
)

// playWebRTC 按官方顺序先检验类型和正文，再鉴权、等待 RTSP 源。此入口不调用密钥和 IP 检查。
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
	if kind != "play" {
		return errors.New("the type can not supported")
	}
	src, ip, err := c.rtcSource()
	if err != nil {
		return err
	}
	if src == nil || c.api.opts.RTC == nil {
		return errors.New("stream not found")
	}
	id, answer, err := c.api.opts.RTC.Play(src, ip, string(body))
	if err != nil {
		return err
	}
	c.val["id"], c.val["type"], c.val["sdp"] = id, "answer", answer
	return nil
}

// rtcSource 让播放鉴权拿到完整的 RTC URL，查流时才切到 RTSP，缺流事件也按这个协议发出。
func (c *call) rtcSource() (*media.Source, string, error) {
	req := c.r.Request
	sock := media.SockInfo{PeerIP: httpx.ConnIP(req), PeerPort: uint16(httpx.PeerPort(req)), Identifier: c.api.hs.SessionID(req)}
	if a, ok := req.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr); ok {
		sock.LocalIP = a.IP.String()
		sock.LocalPort = uint16(a.Port)
	}
	raw := "rtc://" + req.Host + "/" + c.Value("app") + "/" + c.Value("stream") + "?" + req.URL.RawQuery + "&session=" + sock.Identifier
	info, err := media.ParseMediaInfo(raw, c.api.cfg.Snapshot().Bool("general.enableVhost"))
	if err != nil {
		return nil, "", err
	}
	if h := c.api.opts.Hooks; h != nil {
		if err := h.Play(req.Context(), info, hook.SessionFrom(&sock)); err != nil {
			return nil, "", err
		}
	}
	info.Schema = "rtsp"
	return c.api.opts.Media.FindWait(req.Context(), info, &sock), sock.LocalIP, nil
}
