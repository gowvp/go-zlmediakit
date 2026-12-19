package rtp

import "github.com/gowvp/go-zlmediakit/internal/media"

// CommonEncoder 把一整帧按 MTU 切成多个 RTP 包，只有最后一个包置 marker。
// Opus、L16 等没有专用 RTP 封装的音频编码走这条路，行为和官方 CommonRtpEncoder 一致。
type CommonEncoder struct {
	maker *Maker
	typ   media.TrackType
}

// NewCommonEncoder 创建通用音频或应用轨打包器。
func NewCommonEncoder(m *Maker, typ media.TrackType) *CommonEncoder {
	return &CommonEncoder{maker: m, typ: typ}
}

// NewOpusEncoder 创建 Opus RTP 打包器。
func NewOpusEncoder(m *Maker) *CommonEncoder {
	return NewCommonEncoder(m, media.TrackAudio)
}

// NewL16Encoder 创建 L16（PCM）RTP 打包器。
func NewL16Encoder(m *Maker) *CommonEncoder {
	return NewCommonEncoder(m, media.TrackAudio)
}

// Input 输入一帧，返回切分后的 RTP 包列表。
func (e *CommonEncoder) Input(f media.Frame) []*Packet {
	data := f.Payload()
	total := len(data)
	if total == 0 {
		return nil
	}
	max := e.maker.MaxSize()
	var out []*Packet
	off := 0
	for off < total {
		n := min(total-off, max)
		mark := off+n >= total
		out = append(out, e.maker.Make(e.typ, data[off:off+n], mark, framePTS(f)))
		off += n
	}
	return out
}
