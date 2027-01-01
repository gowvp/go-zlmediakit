package webrtc

import (
	"errors"
	"log/slog"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/httpx"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
	"github.com/gowvp/go-zlmediakit/internal/rtpsender"
	"github.com/gowvp/go-zlmediakit/internal/rtpserver"
	"github.com/pion/sdp/v3"
	pion "github.com/pion/webrtc/v4"
)

// talkSession 把回传发送器限制在本次已鉴权的会话内，不向源的其他订阅者广播话筒。
type talkSession struct {
	sender     *rtpsender.Sender
	frames     chan media.Frame
	audio      *playTrack
	maxSize    uint32
	deviceDone <-chan struct{}
}

// Talk 解析官方对讲参数。实际回传连接取自目标源，URL 不能另外指定接收设备。
func (m *Manager) Talk(src *media.Source, ip string, offer Offer, info media.MediaInfo, hooks *hook.Client) (string, string, error) {
	snap := m.cfg.Snapshot()
	args := httpx.ParseArgs(info.Params, "&", "=")
	// 缺省参数按官方的空串处理，留给发送器按实际封装格式校验。
	value := func(key string) string {
		if v, ok := args.Get(key); ok {
			return v
		}
		return ""
	}
	sender := rtpsender.NewSender(rtpsender.Args{
		ConType: rtpsender.ConVoiceTalk, OnlyAudio: true, SSRC: value("ssrc"),
		PayloadType: uint8(config.Int(value("pt"))), DataType: rtpsender.DataType(config.Int(value("data_type"))),
		AudioMTU: snap.Int("rtp.audioMtuSize"), VideoMTU: snap.Int("rtp.videoMtuSize"),
		G711Duration: snap.Uint32("rtp_proxy.rtp_g711_dur_ms"),
	}, snap.Get("rtp_proxy.port_range"))
	talk := &talkSession{sender: sender, frames: make(chan media.Frame), maxSize: snap.Uint32("rtp.rtpMaxSize")}
	return m.start(&player{src: src, talk: talk, flow: m.newFlow(info, hooks, "talk")}, ip, offer)
}

// configure 只允许话筒回传音频。没有音轨的源仍可接收话筒，有音轨时必须与源的编码匹配。
func (t *talkSession) configure(tr *playTrack, md *sdp.MediaDescription, tracks []media.Track) {
	if md.MediaName.Media != "audio" || md.MediaName.Port.Value == 0 || hasAttr(md.Attributes, "inactive") || t.audio != nil {
		return
	}
	if !tr.active && hasAttr(md.Attributes, "recvonly") {
		return
	}
	// 播放已经选好了源轨道和索引，其他音轨不参与这次协商。只有源完全没有音轨时才按话筒编码接收。
	codec := tr.codec
	if codec.TrackType() != media.TrackAudio {
		for _, track := range tracks {
			if track.Codec().TrackType() == media.TrackAudio {
				return
			}
		}
		codec = media.CodecByName(tr.plan.Name)
	}
	switch codec {
	case media.CodecG711A, media.CodecG711U, media.CodecOpus:
		tr.codec = codec
	default:
		return
	}
	t.audio = tr
	if !hasAttr(md.Attributes, "recvonly") {
		tr.duplex = tr.active
		tr.inbound = !tr.active
		tr.active = true
	}
}

// startTalk 在握手后才占用设备的收流连接，失败时同步归还引用，避免取消与发送器初始化竞争。
func (p *player) startTalk() error {
	t := p.talk
	proc := rtpserver.ProcessForSource(p.src)
	if proc == nil || t.audio == nil {
		return errors.New("对讲缺少 RTP 连接或音轨")
	}
	t.deviceDone = proc.Done()
	target := proc.TalkTransport()
	if target == nil {
		return errors.New("设备连接不可用")
	}
	var track media.Track
	if t.audio.codec == media.CodecOpus {
		track = media.NewOpusTrack(nil)
	} else {
		audio, err := media.NewG711Track(t.audio.codec, nil)
		if err != nil {
			return err
		}
		track = audio
	}
	started := make(chan error, 1)
	t.sender.SetOnClose(func(err error) {
		if err != nil {
			slog.Debug("回传连接断开", "err", err)
			p.cancel()
		}
	})
	t.sender.Start(p.ctx, target, func(_ uint16, err error) { started <- err })
	if err := <-started; err != nil {
		return err
	}
	if !t.sender.AddTrack(track) {
		t.sender.Close()
		return errors.New("回传音频编码不可用")
	}
	t.sender.AddTrackCompleted()
	return nil
}

// receiveVoice 只解包协商过的音频，复用收流排序器，发送器始终由会话协程串行驱动。
func (p *player) receiveVoice(remote *pion.TrackRemote, receiver *pion.RTPReceiver) {
	t := p.talk
	if remote.Kind() != pion.RTPCodecTypeAudio || t.audio == nil || (!t.audio.inbound && !t.audio.duplex) || uint8(remote.PayloadType()) != t.audio.plan.PayloadType {
		return
	}
	if p.flow != nil {
		go p.readPushReports(receiver, remote.RID())
	}
	input := rtp.NewTrack(t.maxSize, nil)
	input.SetPayloadType(t.audio.plan.PayloadType)
	decode := rtcDecoder(t.audio.codec)
	input.OnSorted = func(pkt *rtp.Packet) {
		for _, frame := range onlyFrames(decode(pkt)) {
			select {
			case t.frames <- frame:
			case <-p.ctx.Done():
				return
			}
		}
	}
	buf := make([]byte, rtp.DefaultMaxSizeKB*1024)
	for p.ctx.Err() == nil {
		n, _, err := remote.Read(buf)
		if err != nil {
			slog.Debug("话筒读取结束", "err", err)
			p.cancel()
			return
		}
		if _, err := input.Input(media.TrackAudio, int(t.audio.plan.ClockRate), buf[:n]); err != nil {
			slog.Debug("无效的话筒报文", "err", err)
			p.cancel()
			return
		}
	}
}
