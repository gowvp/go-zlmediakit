package webapi

import (
	"context"
	"errors"
	"strings"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtpserver"
)

// RTP 收流类接口用到的固定文字，和官方版逐字一致。
const (
	argsRtpStreamID   = `"stream_id"`
	argsOpenRtp       = `"port", "stream_id"`
	argsConnectRtp    = `"stream_id", "dst_url", "dst_port"`
	argsUpdateRtpSSRC = `"stream_id", "ssrc"`

	msgRtpServerNotFound = "RtpServer not found by stream_id"
	msgMultiplexDefault  = "::"
)

// registerRtpAPIs 登记 RTP 收流与外发类接口。
func (a *API) registerRtpAPIs() {
	a.registerSendRtpAPIs()
	a.register("/index/api/getRtpInfo", (*call).getRtpInfo)
	a.register("/index/api/openRtpServer", (*call).openRtpServer)
	a.register("/index/api/openRtpServerMultiplex", (*call).openRtpServerMultiplex)
	a.register("/index/api/connectRtpServer", (*call).connectRtpServer)
	a.register("/index/api/closeRtpServer", (*call).closeRtpServer)
	a.register("/index/api/updateRtpServerSSRC", (*call).updateRtpServerSSRC)
	a.register("/index/api/listRtpServer", (*call).listRtpServer)
	a.register("/index/api/pauseRtpCheck", (*call).pauseRtpCheck)
	a.register("/index/api/resumeRtpCheck", (*call).resumeRtpCheck)
}

// rtpTuple 取 vhost、app、stream_id 三个参数组成流标识：vhost 缺省是默认虚拟主机，app 缺省是 rtp。
func (c *call) rtpTuple() media.MediaTuple {
	t := media.MediaTuple{Vhost: media.DefaultVhost, App: rtpserver.DefaultApp(), Stream: c.Value("stream_id")}
	if v := c.Value("vhost"); v != "" {
		t.Vhost = v
	}
	if v := c.Value("app"); v != "" {
		t.App = v
	}
	return t
}

// getRtpInfo 查询某路流是否由 RTP 推流产生；是的话返回推流端的连接信息。
func (c *call) getRtpInfo() error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	if err := c.require(argsRtpStreamID); err != nil {
		return err
	}
	t := c.rtpTuple()
	proc := c.api.opts.RTP.FindProcess(t.Vhost, t.App, t.Stream)
	if proc == nil {
		c.val["exist"] = false
		return nil
	}
	c.val["exist"] = true
	peerIP, peerPort, localIP, localPort := "::", 0, "::", 0
	if s := proc.SockInfo(); s != nil {
		peerIP, peerPort, localIP, localPort = s.PeerIP, int(s.PeerPort), s.LocalIP, int(s.LocalPort)
	}
	for k, v := range sockFields(peerIP, peerPort, localIP, localPort, t.Stream) {
		c.val[k] = v
	}
	return nil
}

// rtpOpenParams 解析 openRtpServer 和 openRtpServerMultiplex 共有的参数，并兼容老版本的 enable_tcp、only_audio。
func (c *call) rtpOpenParams() rtpserver.Params {
	p := rtpserver.Params{
		Port:      config.Uint16(c.Value("port")),
		Tuple:     c.rtpTuple(),
		TCPMode:   config.Int(c.Value("tcp_mode")),
		OnlyTrack: config.Int(c.Value("only_track")),
	}
	if config.Int(c.Value("enable_tcp")) != 0 && p.TCPMode == 0 {
		p.TCPMode = rtpserver.TCPModePassive
	}
	if config.Bool(c.Value("only_audio")) {
		p.OnlyTrack = int(rtpserver.TrackOnlyAudio)
	}
	return p
}

// openRtp 创建收流服务并回复端口；流 ID 重复按参数错误回复，启动失败按异常回复。
func (c *call) openRtp(p rtpserver.Params) error {
	port, err := c.api.opts.RTP.Open(p)
	if errors.Is(err, rtpserver.ErrExists) {
		return &apiError{code: codeInvalidArgs, msg: err.Error()}
	}
	if err != nil {
		return err
	}
	c.val["port"] = int(port)
	return nil
}

// openRtpServer 开一个 RTP 收流端口（UDP，按需加 TCP）。
func (c *call) openRtpServer() error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	if err := c.require(argsOpenRtp); err != nil {
		return err
	}
	p := c.rtpOpenParams()
	p.LocalIP = c.api.cfg.Snapshot().Get("general.listen_ip")
	if v := c.Value("local_ip"); v != "" {
		p.LocalIP = v
	}
	p.ReusePort = config.Bool(c.Value("re_use_port"))
	p.SSRC = config.Uint32(c.Value("ssrc"))
	return c.openRtp(p)
}

// openRtpServerMultiplex 开一个多路复用的 RTP 收流端口：强制复用端口，按对端和 SSRC 区分多路流。
func (c *call) openRtpServerMultiplex() error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	if err := c.require(argsOpenRtp); err != nil {
		return err
	}
	p := c.rtpOpenParams()
	p.LocalIP = msgMultiplexDefault
	if v := c.Value("local_ip"); v != "" {
		p.LocalIP = v
	}
	p.ReusePort, p.Multiplex = true, true
	return c.openRtp(p)
}

// connectRtpServer 让 TCP 主动模式的收流服务去连接对端。成功回 code 0；失败回 -1 和失败原因，连接不关闭。
func (c *call) connectRtpServer() error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	if err := c.require(argsConnectRtp); err != nil {
		return err
	}
	err := c.api.opts.RTP.Connect(context.Background(), c.rtpTuple(), c.Value("dst_url"), config.Uint16(c.Value("dst_port")))
	if err != nil {
		c.val["code"], c.val["msg"] = codeOtherFailed, err.Error()
	}
	return nil
}

// closeRtpServer 关闭收流服务，hit 表示有没有命中。
func (c *call) closeRtpServer() error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	if err := c.require(argsRtpStreamID); err != nil {
		return err
	}
	c.val["hit"] = 0
	if c.api.opts.RTP.Close(c.rtpTuple()) {
		c.val["hit"] = 1
	}
	return nil
}

// updateRtpServerSSRC 修改收流服务过滤用的 SSRC。
func (c *call) updateRtpServerSSRC() error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	if err := c.require(argsUpdateRtpSSRC); err != nil {
		return err
	}
	if err := c.api.opts.RTP.UpdateSSRC(c.rtpTuple(), config.Uint32(c.Value("ssrc"))); err != nil {
		return &apiError{code: codeNotFound, msg: msgRtpServerNotFound}
	}
	return nil
}

// listRtpServer 列出全部收流服务；一个都没有时不带 data 字段。
func (c *call) listRtpServer() error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	list := c.api.opts.RTP.List()
	if len(list) == 0 {
		return nil
	}
	data := make([]any, 0, len(list))
	for _, s := range list {
		data = append(data, map[string]any{
			"vhost": s.Tuple.Vhost, "app": s.Tuple.App, "stream_id": firstSegment(s.Tuple.Stream),
			"port": int(s.Port), "ssrc": s.SSRC, "tcp_mode": s.TCPMode, "only_track": s.OnlyTrack,
		})
	}
	c.val["data"] = data
	return nil
}

// firstSegment 返回第一个「/」之前的部分：官方版把 vhost/app/stream 整串按「/」拆开再取第三段，
// 流 ID 里带「/」时只剩第一段。
func firstSegment(stream string) string {
	return strings.SplitN(stream, "/", 2)[0]
}

// pauseRtpCheck 暂停某路 RTP 流的超时检测；找不到时 code 是 -500，没有 msg。
func (c *call) pauseRtpCheck() error {
	return c.rtpCheck(true)
}

// resumeRtpCheck 恢复某路 RTP 流的超时检测。
func (c *call) resumeRtpCheck() error {
	return c.rtpCheck(false)
}

// rtpCheck 是暂停和恢复的共同实现。
func (c *call) rtpCheck(pause bool) error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	if err := c.require(argsRtpStreamID); err != nil {
		return err
	}
	t := c.rtpTuple()
	proc := c.api.opts.RTP.FindProcess(t.Vhost, t.App, t.Stream)
	if proc == nil {
		c.val["code"] = codeNotFound
		return nil
	}
	if pause {
		proc.PauseTimeout(true, config.Uint32(c.Value("pause_seconds")))
	} else {
		proc.PauseTimeout(false, 0)
	}
	return nil
}
