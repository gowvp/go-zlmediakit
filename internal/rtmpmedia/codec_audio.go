package rtmpmedia

import (
	"encoding/binary"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// aacDecoder 解码 AAC RTMP 包。
type aacDecoder struct {
	track *media.AACTrack
	emit  func(media.Frame) error
}

// newAACDecoder 创建 AAC RTMP 解包器并附带轨道。
func newAACDecoder(emit func(media.Frame) error, now func() time.Time) (*aacDecoder, error) {
	t, err := media.NewAACTrack(nil, now)
	if err != nil {
		return nil, err
	}
	return &aacDecoder{track: t, emit: emit}, nil
}

// Track 返回关联轨道。
func (d *aacDecoder) Track() media.Track { return d.track }

// Input 处理一条 AAC RTMP 包并输出帧。
func (d *aacDecoder) Input(pkt *rtmp.Packet) error {
	p := pkt.PayloadBytes()
	if len(p) < 2 {
		return nil
	}
	if isConfigPayload(rtmp.TypeAudio, p) {
		d.track.SetExtraData(p[2:])
		return nil
	}
	raw := p[2:]
	fr := media.Frame{Codec: media.CodecAAC, DTS: uint64(pkt.Timestamp), Data: raw, Prefix: 0}
	out, err := d.track.Input(fr)
	if err != nil {
		return err
	}
	for _, f := range out {
		if err := d.emit(f); err != nil {
			return err
		}
	}
	return nil
}

// aacEncoder 编码 AAC 帧。
type aacEncoder struct {
	track *media.AACTrack
	flags byte
	out   func(*rtmp.Packet)
}

// newAACEncoder 创建 AAC RTMP 封包器。
func newAACEncoder(t *media.AACTrack, out func(*rtmp.Packet)) *aacEncoder {
	return &aacEncoder{track: t, flags: audioRtmpFlags(t), out: out}
}

// Track 返回编码轨道。
func (e *aacEncoder) Track() media.Track { return e.track }

// MakeConfig 输出 AAC 序列头 RTMP 包。
func (e *aacEncoder) MakeConfig() {
	cfg := e.track.ExtraData()
	if len(cfg) == 0 {
		return
	}
	body := append([]byte{e.flags, rtmpAACConfigHdr}, cfg...)
	e.out(rtmp.NewForwardedPacket(rtmp.TypeAudio, body, 0))
}

// RemakeConfig 在收到新的配置帧后重新输出序列头。
func (e *aacEncoder) RemakeConfig() {
	e.MakeConfig()
}

// Input 把一帧 AAC 封装成 RTMP 音频包。
func (e *aacEncoder) Input(f media.Frame) error {
	payload := f.Payload()
	body := append([]byte{e.flags, rtmpAACRaw}, payload...)
	e.out(rtmp.NewForwardedPacket(rtmp.TypeAudio, body, uint32(f.DTS)))
	return nil
}

// rawAudioDecoder 解码 G.711 和 MP3 的传统单字节头音频包。
type rawAudioDecoder struct {
	g711Bytes uint64
	track     media.Track
	emit      func(media.Frame) error
}

// newG711Decoder 创建 G.711 RTMP 解包器。
func newG711Decoder(codec media.CodecID, emit func(media.Frame) error, now func() time.Time) (*rawAudioDecoder, error) {
	t, err := media.NewG711Track(codec, now)
	if err != nil {
		return nil, err
	}
	return &rawAudioDecoder{track: t, emit: emit}, nil
}

// Track 返回关联轨道。
func (d *rawAudioDecoder) Track() media.Track { return d.track }

// Input 处理 G.711 和 MP3 的单字节头音频包。
func (d *rawAudioDecoder) Input(pkt *rtmp.Packet) error {
	p := pkt.PayloadBytes()
	if len(p) < 2 {
		return nil
	}
	raw := p[1:]
	fr := media.Frame{Codec: d.track.Codec(), DTS: uint64(pkt.Timestamp), Data: raw, Prefix: 0}
	if fr.Codec == media.CodecG711A || fr.Codec == media.CodecG711U {
		fr.G711Offset = d.g711Bytes
		d.g711Bytes += uint64(len(raw))
	}
	out, err := d.track.Input(fr)
	if err != nil {
		return err
	}
	for _, f := range out {
		if err := d.emit(f); err != nil {
			return err
		}
	}
	return nil
}

// rawAudioEncoder 编码共用单字节头的 G.711 和 MP3。
type rawAudioEncoder struct {
	track media.Track
	flags byte
	out   func(*rtmp.Packet)
}

// newRawAudioEncoder 按轨道创建单字节头封包器，保留音频采样参数。
func newRawAudioEncoder(t media.Track, out func(*rtmp.Packet)) *rawAudioEncoder {
	return &rawAudioEncoder{track: t, flags: audioRtmpFlags(t), out: out}
}

// Track 返回编码轨道。
func (e *rawAudioEncoder) Track() media.Track { return e.track }

// MakeConfig G.711 和 MP3 无序列头，空操作。
func (e *rawAudioEncoder) MakeConfig() {}

// RemakeConfig G.711 和 MP3 无序列头，空操作。
func (e *rawAudioEncoder) RemakeConfig() {}

// Input 把 G.711 或 MP3 帧用传统单字节头封成 RTMP 音频包。
func (e *rawAudioEncoder) Input(f media.Frame) error {
	payload := f.Payload()
	body := append([]byte{e.flags}, payload...)
	e.out(rtmp.NewForwardedPacket(rtmp.TypeAudio, body, uint32(f.DTS)))
	return nil
}

// opusDecoder 解码 Opus（Enhanced 或国内扩展）。
type opusDecoder struct {
	track    *media.OpusTrack
	emit     func(media.Frame) error
	enhanced bool
}

// newOpusDecoder 创建 Opus RTMP 解包器。
func newOpusDecoder(emit func(media.Frame) error, now func() time.Time) *opusDecoder {
	return &opusDecoder{track: media.NewOpusTrack(now), emit: emit}
}

// Track 返回关联轨道。
func (d *opusDecoder) Track() media.Track { return d.track }

// Input 处理 Opus RTMP 包（Enhanced 或国内扩展）。
// 允许超长：需分支处理 Enhanced FourCC 与国内 AAC 头包装两条路径。
func (d *opusDecoder) Input(pkt *rtmp.Packet) error {
	p := pkt.PayloadBytes()
	if len(p) < 1 {
		return nil
	}
	codec := p[0] >> 4
	typ := p[0] & 0x0f
	data := p[1:]
	if codec == rtmpCodecExAudio {
		if len(data) < 4 {
			return nil
		}
		fourcc := binary.BigEndian.Uint32(data)
		data = data[4:]
		if fourcc != fourccOpus {
			return nil
		}
		d.enhanced = true
		if typ == rtmpPktSeqStart {
			if len(data) > 0 {
				d.track.SetExtraData(data)
			}
			return nil
		}
		if len(data) == 0 {
			return nil
		}
		return d.emitPayload(data, pkt.Timestamp)
	}
	if codec == rtmpCodecAAC {
		if len(data) < 1 {
			return nil
		}
		if data[0] == rtmpAACConfigHdr {
			if len(data) > 1 {
				d.track.SetExtraData(data[1:])
			}
			return nil
		}
		data = data[1:]
	}
	if len(data) == 0 {
		return nil
	}
	return d.emitPayload(data, pkt.Timestamp)
}

// emitPayload 把裸 Opus 负载写入轨道并向下游发帧。
func (d *opusDecoder) emitPayload(data []byte, ts uint32) error {
	fr := media.Frame{Codec: media.CodecOpus, DTS: uint64(ts), PTS: uint64(ts), Data: data, Prefix: 0}
	out, err := d.track.Input(fr)
	if err != nil {
		return err
	}
	for _, f := range out {
		if err := d.emit(f); err != nil {
			return err
		}
	}
	return nil
}

// opusEncoder 编码 Opus。
type opusEncoder struct {
	track    *media.OpusTrack
	enhanced bool
	flags    byte
	out      func(*rtmp.Packet)
}

// newOpusEncoder 创建 Opus RTMP 封包器。
func newOpusEncoder(t *media.OpusTrack, enhanced bool, out func(*rtmp.Packet)) *opusEncoder {
	return &opusEncoder{track: t, enhanced: enhanced, flags: audioRtmpFlags(t), out: out}
}

// Track 返回编码轨道。
func (e *opusEncoder) Track() media.Track { return e.track }

// MakeConfig 在 Enhanced 模式下输出 Opus 序列头。
func (e *opusEncoder) MakeConfig() {
	extra := e.track.ExtraData()
	if len(extra) == 0 {
		return
	}
	var body []byte
	if e.enhanced {
		body = appendFourCC([]byte{rtmpCodecExAudio<<4 | rtmpPktSeqStart}, fourccOpus)
		body = append(body, extra...)
	} else {
		return // 国内扩展无 Opus 序列头
	}
	e.out(rtmp.NewForwardedPacket(rtmp.TypeAudio, body, 0))
}

// RemakeConfig 重新生成 Enhanced Opus 序列头。
func (e *opusEncoder) RemakeConfig() {
	e.MakeConfig()
}

// Input 把 Opus 帧封装成 RTMP 音频包。
func (e *opusEncoder) Input(f media.Frame) error {
	payload := f.Data
	var body []byte
	if e.enhanced {
		body = appendFourCC([]byte{rtmpCodecExAudio<<4 | rtmpPktCoded}, fourccOpus)
		body = append(body, payload...)
	} else {
		body = append([]byte{e.flags}, payload...)
	}
	e.out(rtmp.NewForwardedPacket(rtmp.TypeAudio, body, uint32(f.DTS)))
	return nil
}
