package rtp

import (
	"github.com/gowvp/go-zlmediakit/internal/media"
)

// MP2AEncoder 给 MP2 音频打 RTP 包；一次输入里可能有多帧，会按 sync word 拆开各自打包。
type MP2AEncoder struct {
	inner *MPEG12Encoder
}

// NewMP2AEncoder 创建 MP2 音频 RTP 打包器。
func NewMP2AEncoder(m *Maker) *MP2AEncoder {
	return &MP2AEncoder{inner: NewMPEG12Encoder(m)}
}

// Input 输入一帧或一段 PES 负载，按 MPEG 音频帧边界分别打成 RTP。
func (e *MP2AEncoder) Input(f media.Frame) []*Packet {
	data := f.Payload()
	var out []*Packet
	pos := 0
	frameIdx := 0
	for pos+4 <= len(data) {
		if data[pos] != 0xFF || data[pos+1]&0xE0 != 0xE0 {
			pos++
			continue
		}
		info, ok := media.ParseMPEGAudioFrame(data[pos:])
		if !ok || info.FrameSize <= 0 {
			pos++
			continue
		}
		end := pos + info.FrameSize
		if end > len(data) {
			end = len(data)
		}
		chunk := data[pos:end]
		stamp := f.DTS
		if frameIdx > 0 && info.SampleRate > 0 {
			stamp += uint64(frameIdx) * uint64(info.SamplesPerFrame) * msPerSecond / uint64(info.SampleRate)
		}
		out = append(out, e.inner.Input(media.Frame{Codec: media.CodecMP2A, DTS: stamp, Data: chunk})...)
		pos = end
		frameIdx++
	}
	return out
}

// MP2ADecoder 解 RFC 2250 封装的 MP2 音频 RTP。
type MP2ADecoder struct{ inner *MPEG12Decoder }

// NewMP2ADecoder 创建 MP2 解包器。
func NewMP2ADecoder() *MP2ADecoder {
	return &MP2ADecoder{inner: NewMPEG12Decoder(media.CodecMP2A)}
}

// Input 输入 RTP 包，返回拼好的 MP2 帧。
func (d *MP2ADecoder) Input(p *Packet) []media.Frame { return d.inner.Input(p) }
