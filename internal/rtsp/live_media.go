package rtsp

import (
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

const (
	// dynamicPT 是官方为转协议轨道分配的首个动态负载类型。
	dynamicPT = 96
	// profileEnd 是 SPS 中 NAL 头和三个 profile 字节的总长度。
	profileEnd = 4
	// JPEG 按官方媒体描述使用静态载荷号。
	jpegPT = 26
	// PCMA 和 PCMU 的单声道 8000 Hz 使用 RFC 3551 静态负载号，不额外写 rtpmap。
	pcmaPT = 8
	pcmuPT = 0
	// Opus 在 RTP 里固定按 48000 Hz 双声道声明，官方的 rtpmap 也是 opus/48000/2。
	opusClockRate = 48000
	opusChannels  = 2
)

// MediaDescription 让推流和转协议播放共用同一套 SDP 参数和负载分配。
type MediaDescription struct{ StapA bool }

// WriteMedia 用发布时的配置生成媒体段，编码参数不完整时不向播放器宣告这条轨道。
// 允许超长：各编码先完成参数检查，再统一写入完整的媒体段，避免失败后留下部分 SDP。
func (m MediaDescription) WriteMedia(b *strings.Builder, index int, info media.TrackInfo, bitrate int, params [][]byte) bool {
	pt := dynamicPT + index
	var mapping, fmtp string
	encode := base64.StdEncoding.EncodeToString
	switch info.CodecID {
	case media.CodecH264:
		if len(params) != 2 || len(params[0]) < profileEnd || len(params[1]) == 0 {
			return false
		}
		mode := 0
		if m.StapA {
			mode = 1
		}
		mapping = "H264/90000"
		fmtp = fmt.Sprintf("packetization-mode=%d; profile-level-id=%X; sprop-parameter-sets=%s,%s", mode, params[0][1:profileEnd], encode(params[0]), encode(params[1]))
	case media.CodecH265:
		if len(params) != 3 || len(params[0]) == 0 || len(params[2]) == 0 {
			return false
		}
		profile, tier, level, ok := media.HEVCProfileTierLevel(params[1])
		if !ok {
			return false
		}
		mapping = "H265/90000"
		fmtp = fmt.Sprintf("level-id=%d; profile-id=%d; tier-flag=%d; sprop-vps=%s; sprop-sps=%s; sprop-pps=%s", level, profile, tier, encode(params[0]), encode(params[1]), encode(params[2]))
	case media.CodecG711A, media.CodecG711U:
		pt = pcmaPT
		if info.CodecID == media.CodecG711U {
			pt = pcmuPT
		}
		if spec := staticPayloads[pt]; info.SampleRate != spec.clockRate || info.Channels != spec.channels {
			return false
		}
	case media.CodecAAC:
		if len(params) != 1 || info.SampleRate <= 0 || info.Channels <= 0 {
			return false
		}
		cfg, err := media.RegenerateAACConfig(params[0])
		if err != nil {
			return false
		}
		mapping = fmt.Sprintf("mpeg4-generic/%d/%d", info.SampleRate, info.Channels)
		fmtp = fmt.Sprintf("streamtype=5;profile-level-id=1;mode=AAC-hbr;sizelength=13;indexlength=3;indexdeltalength=3;config=%X", cfg)
	case media.CodecJPEG:
		pt = jpegPT
	case media.CodecVP8, media.CodecVP9, media.CodecAV1:
		mapping = info.CodecID.Name() + "/90000"
	case media.CodecL16, media.CodecMP3, media.CodecMP2A:
		if info.SampleRate <= 0 || info.Channels <= 0 {
			return false
		}
		mapping = fmt.Sprintf("%s/%d/%d", info.CodecID.Name(), info.SampleRate, info.Channels)
	case media.CodecOpus:
		if info.SampleRate != opusClockRate || info.Channels != opusChannels {
			return false
		}
		mapping = fmt.Sprintf("opus/%d/%d", opusClockRate, opusChannels)
	default:
		return false
	}
	fmt.Fprintf(b, "m=%s 0 RTP/AVP %d\r\n", info.CodecID.TrackType().String(), pt)
	if kbps := bitrate >> 10; kbps > 0 {
		fmt.Fprintf(b, "b=AS:%d\r\n", kbps)
	}
	if mapping != "" {
		fmt.Fprintf(b, "a=rtpmap:%d %s\r\n", pt, mapping)
	}
	if fmtp != "" {
		fmt.Fprintf(b, "a=fmtp:%d %s\r\n", pt, fmtp)
	}
	fmt.Fprintf(b, "a=control:trackID=%d\r\n", index)
	return true
}

// NewEncoder 让播放和主动推送按同一个 SDP 选择打包器，同类型的其他编码帧不得混入。
// flush 不为空时可以把视频打包器里攒着的最后一个接入单元立刻发出（音频打包器不攒包，返回 nil）。
func (t *SDPTrack) NewEncoder(maker *rtp.Maker, opt rtp.VideoOptions) (func(media.Frame) []*rtp.Packet, func() []*rtp.Packet, error) {
	info, ok, err := t.TrackInfo()
	if err != nil {
		return nil, nil, err
	}
	if !ok {
		return nil, nil, errors.New("rtsp: 轨道配置无效")
	}
	var encode func(media.Frame) []*rtp.Packet
	var flush func() []*rtp.Packet
	switch info.CodecID {
	case media.CodecH264:
		video := rtp.NewH264Encoder(maker, opt)
		encode, flush = video.Input, video.Flush
	case media.CodecH265:
		video := rtp.NewH265Encoder(maker, opt)
		encode, flush = video.Input, video.Flush
	case media.CodecAAC:
		encode = rtp.NewAACEncoder(maker).Input
	case media.CodecOpus:
		encode = rtp.NewOpusEncoder(maker).Input
	case media.CodecG711A, media.CodecG711U:
		encode = rtp.NewG711Encoder(maker, info.SampleRate, info.Channels, info.SampleBit).Input
	default:
		encode = extraEncoder(info.CodecID, maker)
		if encode == nil {
			return nil, nil, errors.New("rtsp: 没有对应的 RTP 打包器")
		}
	}
	return func(f media.Frame) []*rtp.Packet {
		if f.Codec != info.CodecID || t.sourceIndex != 0 && f.TrackIndex() != t.sourceIndex {
			return nil
		}
		return encode(f)
	}, flush, nil
}

// extraEncoder 按扩展编码选择没有延迟帧的打包器，未知编码由调用方报告错误。
func extraEncoder(codec media.CodecID, maker *rtp.Maker) func(media.Frame) []*rtp.Packet {
	switch codec {
	case media.CodecL16:
		return rtp.NewL16Encoder(maker).Input
	case media.CodecMP3:
		return rtp.NewMP3Encoder(maker).Input
	case media.CodecMP2A:
		return rtp.NewMP2AEncoder(maker).Input
	case media.CodecVP8:
		return rtp.NewVP8Encoder(maker).Input
	case media.CodecVP9:
		return rtp.NewVP9Encoder(maker).Input
	case media.CodecAV1:
		return rtp.NewAV1Encoder(maker).Input
	case media.CodecJPEG:
		return rtp.NewJPEGEncoder(maker).Input
	}
	return nil
}
