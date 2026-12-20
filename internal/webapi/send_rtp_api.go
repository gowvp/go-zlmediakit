package webapi

import (
	"context"
	"errors"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtpsender"
)

const (
	// senderStartTimeout 限制一次启动请求的等待时间，客户端取消时提前退出。
	senderStartTimeout      = 10 * time.Second
	msgSourceStreamNotFound = "can not find the source stream"
	msgStopSendRtpFailed    = "stopSendRtp failed"
	msgNoMuxer              = "get muxer from media source failed"

	argsSendRtpActive  = `"vhost", "app", "stream", "ssrc", "dst_url", "dst_port", "is_udp"`
	argsSendRtpPassive = `"vhost", "app", "stream", "ssrc"`
	argsSendRtpTalk    = `"vhost", "app", "stream", "ssrc", "recv_stream_id"`
	argsStopSendRtp    = `"vhost", "app", "stream"`
	argsListRtpSender  = `"vhost", "app", "stream"`
)

// notSourceStream 返回未找到源流的API错误。
func notSourceStream() error { return &apiError{code: codeNotFound, msg: msgSourceStreamNotFound} }

// registerSendRtpAPIs 登记 RTP 外发相关接口。
func (a *API) registerSendRtpAPIs() {
	a.register("/index/api/startSendRtp", (*call).startSendRtp)
	a.register("/index/api/startSendRtpPassive", (*call).startSendRtpPassive)
	a.register("/index/api/startSendRtpTalk", (*call).startSendRtpTalk)
	a.register("/index/api/stopSendRtp", (*call).stopSendRtp)
	a.register("/index/api/listRtpSender", (*call).listRtpSender)
}

// findSourceStream 优先复用已登记的流，只有启动发送时才允许按需加载本地录像。
func (c *call) findSourceStream(allowMP4 bool) (*media.Source, error) {
	reg := c.api.opts.Media
	tuple := c.vodTuple()
	src := reg.FindAny(tuple.Vhost, tuple.App, tuple.Stream)
	if src == nil && allowMP4 && config.Int(c.Value("from_mp4")) != 0 && reg.LoadVOD != nil {
		if !c.api.cfg.Snapshot().Bool("general.enableVhost") {
			tuple.Vhost = media.DefaultVhost
		}
		// 点播会同步登记多个协议。即使本次加载重名，也要复查并发请求刚登记的源。
		reg.LoadVOD(media.MediaInfo{Schema: media.SchemaRTMP, MediaTuple: tuple})
		src = reg.FindAny(tuple.Vhost, tuple.App, tuple.Stream)
	}
	if src == nil {
		return nil, notSourceStream()
	}
	return src, nil
}

// parseSendRtpArgs 从HTTP请求中解析RTP外发配置参数。
// 允许超长：集中解析RTP外发主动被动、TCP/UDP、MTU、负载类型等多种入参。
func (c *call) parseSendRtpArgs(passive bool) (rtpsender.Args, error) {
	var a rtpsender.Args
	snap := c.api.cfg.Snapshot()
	a.ListenIP = snap.Get("general.listen_ip")
	a.VideoMTU = snap.Int("rtp.videoMtuSize")
	a.AudioMTU = snap.Int("rtp.audioMtuSize")
	a.G711Duration = snap.Uint32("rtp_proxy.rtp_g711_dur_ms")
	a.H264StapA = snap.Bool("rtp.h264_stap_a")
	a.LowLatency = snap.Bool("rtp.lowLatency")
	if passive {
		if config.Bool(c.Value("is_udp")) {
			a.ConType = rtpsender.ConUDPPassive
		} else {
			a.ConType = rtpsender.ConTCPPassive
		}
	} else if config.Bool(c.Value("is_udp")) {
		a.ConType = rtpsender.ConUDPActive
	} else {
		a.ConType = rtpsender.ConTCPActive
	}
	dt := int(config.Int(c.Value("type")))
	if c.Value("use_ps") != "" {
		dt = int(config.Int(c.Value("use_ps")))
	}
	a.DataType = rtpsender.DataType(dt)
	if a.DataType == 0 && c.Value("type") == "" && c.Value("use_ps") == "" {
		a.DataType = rtpsender.DataPS
	}
	a.DstURL = c.Value("dst_url")
	a.DstPort = config.Uint16(c.Value("dst_port"))
	a.SSRC = c.Value("ssrc")
	a.SrcPort = config.Uint16(c.Value("src_port"))
	a.PayloadType = uint8(config.Int(c.Value("pt")))
	if c.Value("pt") == "" {
		a.PayloadType = 96
	}
	a.OnlyAudio = config.Bool(c.Value("only_audio"))
	a.SSRCMultiSend = config.Bool(c.Value("ssrc_multi_send"))
	a.UDPRtcpTimeout = config.Bool(c.Value("udp_rtcp_timeout"))
	a.CloseDelayMs = config.Uint32(c.Value("close_delay_ms"))
	a.RecvStreamID = c.Value("recv_stream_id")
	a.RecvStreamApp = c.Value("app")
	a.RecvStreamVhost = c.Value("vhost")
	a.EnableOriginRecvLimit = config.Bool(c.Value("enable_origin_recv_limit"))
	return a, nil
}

// startSendRtp 处理主动模式RTP外发接口。
func (c *call) startSendRtp() error { return c.startSendRtpMode(false) }

// startSendRtpPassive 处理被动模式RTP外发接口。
func (c *call) startSendRtpPassive() error { return c.startSendRtpMode(true) }

// startSendRtpMode 统一调度主动或被动RTP外发请求。
func (c *call) startSendRtpMode(passive bool) error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	text := argsSendRtpActive
	if passive {
		text = argsSendRtpPassive
	}
	if err := c.require(text); err != nil {
		return err
	}
	src, err := c.findSourceStream(true)
	if err != nil {
		return err
	}
	args, err := c.parseSendRtpArgs(passive)
	if err != nil {
		return err
	}
	mux, err := media.MuxerFromSource(src)
	if err != nil {
		return &apiError{code: codeException, msg: msgNoMuxer}
	}
	return c.executeSendRtp(mux, args, nil)
}

// startSendRtpTalk 处理GB28181语音对讲RTP外发接口。
func (c *call) startSendRtpTalk() error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	if err := c.require(argsSendRtpTalk); err != nil {
		return err
	}
	src, err := c.findSourceStream(true)
	if err != nil {
		return err
	}
	args, err := c.parseSendRtpArgs(false)
	if err != nil {
		return err
	}
	args.ConType = rtpsender.ConVoiceTalk
	args.SSRCMultiSend = false
	args.DataType = rtpsender.DataPS
	if c.Value("type") != "" {
		args.DataType = rtpsender.DataType(config.Int(c.Value("type")))
	}
	mux, err := media.MuxerFromSource(src)
	if err != nil {
		return &apiError{code: codeException, msg: msgNoMuxer}
	}
	vhost, app := args.RecvStreamVhost, args.RecvStreamApp
	if c.api.opts.Media.FindAny(vhost, app, args.RecvStreamID) == nil {
		return c.startFailed("can not find the target stream")
	}
	proc := c.api.opts.RTP.FindProcess(vhost, app, args.RecvStreamID)
	if proc == nil {
		return c.startFailed("get rtp processor from target stream failed")
	}
	talk := proc.TalkTransport()
	if talk == nil {
		return c.startFailed("get sock from rtp processor failed")
	}
	return c.executeSendRtp(mux, args, talk)
}

// startFailed 保留官方连接失败时的 local_port 字段，参数异常则走另一条响应路径。
func (c *call) startFailed(msg string) error {
	c.val["code"] = codeOtherFailed
	c.val["msg"] = msg
	c.val["local_port"] = 0
	return nil
}

// executeSendRtp 同步等待RTP外发启动并填入响应字段。
func (c *call) executeSendRtp(mux *media.Muxer, args rtpsender.Args, talk rtpsender.TalkTransport) error {
	if args.ConType != rtpsender.ConVoiceTalk && args.RecvStreamID != "" {
		args.Return = c.api.opts.RTP
	}
	type startResult struct {
		port uint16
		err  error
	}
	ch := make(chan startResult, 1)
	portRange := c.api.cfg.Snapshot().Get("rtp_proxy.port_range")
	ctrl := rtpsender.ForMuxer(mux, portRange)
	ctx, cancel := context.WithTimeout(c.r.Context(), senderStartTimeout)
	defer cancel()

	ctrl.StartSendRtp(ctx, args, talk, func(port uint16, err error) {
		ch <- startResult{port: port, err: err}
	})

	select {
	case res := <-ch:
		if res.err != nil {
			if _, badType := errors.AsType[rtpsender.InvalidType](res.err); badType || errors.Is(res.err, rtpsender.ErrSSRC) || args.ConType == rtpsender.ConTCPPassive || args.ConType == rtpsender.ConUDPPassive {
				c.val["code"] = codeException
				c.val["msg"] = res.err.Error()
				return nil
			}
			return c.startFailed(res.err.Error())
		}
		c.val["code"] = codeSuccess
		c.val["local_port"] = int(res.port)
		return nil
	case <-ctx.Done():
		c.val["code"] = codeOtherFailed
		c.val["msg"] = "startSendRtp timeout"
		return nil
	}
}

// stopSendRtp 处理停止指定流或指定SSRC的RTP外发接口。
func (c *call) stopSendRtp() error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	if err := c.require(argsStopSendRtp); err != nil {
		return err
	}
	src := c.api.opts.Media.FindAny(c.Value("vhost"), c.Value("app"), c.Value("stream"))
	if src == nil {
		return notFound(msgStreamNotFound)
	}
	mux, err := media.MuxerFromSource(src)
	if err != nil {
		return &apiError{code: codeException, msg: msgNoMuxer}
	}
	ssrc := c.Value("ssrc")
	ctrl := rtpsender.ForMuxer(mux, c.api.cfg.Snapshot().Get("rtp_proxy.port_range"))
	if !ctrl.StopSendRtp(ssrc) {
		c.val["code"] = codeOtherFailed
		c.val["msg"] = msgStopSendRtpFailed
	}
	return nil
}

// listRtpSender 处理查询某路流当前所有RTP外发状态接口。
func (c *call) listRtpSender() error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	if err := c.require(argsListRtpSender); err != nil {
		return err
	}
	src, err := c.findSourceStream(false)
	if err != nil {
		return err
	}
	mux, err := media.MuxerFromSource(src)
	if err != nil {
		return &apiError{code: codeException, msg: msgNoMuxer}
	}
	ctrl := rtpsender.ForMuxer(mux, c.api.cfg.Snapshot().Get("rtp_proxy.port_range"))
	var data []any
	for _, info := range ctrl.List() {
		data = append(data, info.SSRC)
		c.val["bytesSpeed"] = info.BytesSpeed
		c.val["totalBytes"] = info.TotalBytes
	}
	if len(data) > 0 {
		c.val["data"] = data
	}
	return nil
}
