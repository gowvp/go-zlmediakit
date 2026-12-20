package webrtc

import (
	"errors"
	"slices"
	"strings"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
	pion "github.com/pion/webrtc/v4"
)

// rtcClock 只列出能从 RTP 还原媒体帧并能重新打包的格式，避免协商到只有 SDP 声明的编码。
func rtcClock(id media.CodecID) uint32 {
	switch id {
	case media.CodecG711A, media.CodecG711U:
		return 8000
	case media.CodecOpus:
		return 48000
	case media.CodecH264, media.CodecH265, media.CodecAV1, media.CodecVP8, media.CodecVP9:
		return 90000
	}
	return 0
}

// receiveCodecs 按配置顺序取实际可接收的编码，避免音频名称误入视频段。
func (cfg Settings) receiveCodecs(kind media.TrackType) []string {
	prefs := cfg.PreferredCodecV
	if kind == media.TrackAudio {
		prefs = cfg.PreferredCodecA
	}
	var names []string
	for _, name := range prefs {
		id := media.CodecByName(name)
		if id.TrackType() == kind && rtcClock(id) != 0 && !slices.Contains(names, id.Name()) {
			names = append(names, id.Name())
		}
	}
	return names
}

// rtcDecoder 每条轨道独占解包状态。H26x 的 GOP 判定由复用器处理，与其他格式统一只交出帧。
func rtcDecoder(id media.CodecID) func(*rtp.Packet) []media.Frame {
	onlyFrames := func(f []media.Frame, _ bool) []media.Frame { return f }
	switch id {
	case media.CodecH264:
		d := rtp.NewH264Decoder()
		return func(p *rtp.Packet) []media.Frame { return onlyFrames(d.Input(p)) }
	case media.CodecH265:
		d := rtp.NewH265Decoder()
		return func(p *rtp.Packet) []media.Frame { return onlyFrames(d.Input(p)) }
	case media.CodecG711A, media.CodecG711U, media.CodecOpus:
		return rtp.NewCommonDecoder(id).Input
	case media.CodecVP8:
		return rtp.NewVP8Decoder().Input
	case media.CodecVP9:
		return rtp.NewVP9Decoder().Input
	case media.CodecAV1:
		return rtp.NewAV1Decoder().Input
	}
	return nil
}

// proxyCodecs 从 Pion 已注册的格式中取交集，保留各个 profile 的负载号与参数。每种媒体最多五个偏好。
func proxyCodecs(registered []pion.RTPCodecParameters, names []string) []pion.RTPCodecParameters {
	var codecs []pion.RTPCodecParameters
	for _, name := range names {
		for _, c := range registered {
			_, codec, _ := strings.Cut(c.MimeType, "/")
			if strings.EqualFold(codec, name) {
				codecs = append(codecs, c)
			}
		}
	}
	return codecs
}

// offerSourceCodec 让发送端只声明源上的真实编码。否则 Pion 的默认 offer 会让对端优先选到其他格式。
func (tr *playTrack) offerSourceCodec(pc *pion.PeerConnection) error {
	for _, trans := range pc.GetTransceivers() {
		if trans.Sender() != tr.sender {
			continue
		}
		codecs := proxyCodecs(tr.sender.GetParameters().Codecs, []string{tr.codec.Name()})
		// 房间信令返回 Pion 的原始应答。只声明本地打包器的参数，双方才能选中同一个 H264 负载号。
		if tr.plan.Fmtp != "" {
			codecs = slices.DeleteFunc(codecs, func(c pion.RTPCodecParameters) bool { return c.SDPFmtpLine != tr.plan.Fmtp })
		}
		if len(codecs) == 0 {
			break
		}
		return trans.SetCodecPreferences(codecs)
	}
	return errors.New(noActiveMedia)
}

// acceptedOutputs 按 offer 原来的媒体顺序核对 answer，避免给对端已禁用的轨道发送数据或统计流量。
func acceptedOutputs(raw string, outputs []*playTrack) ([]*playTrack, error) {
	answer, err := NormalizeOffer(raw)
	if err != nil {
		return nil, err
	}
	var active []*playTrack
	for i, md := range answer.MediaDescriptions {
		if i >= len(outputs) || md.MediaName.Port.Value == 0 || hasAttr(md.Attributes, "inactive") || hasAttr(md.Attributes, "sendonly") {
			continue
		}
		tr := outputs[i]
		if _, ok := pickPayloadType(md, []string{tr.codec.Name()}); ok {
			active = append(active, tr)
		}
	}
	if len(active) == 0 {
		return nil, errors.New(noActiveMedia)
	}
	return active, nil
}
