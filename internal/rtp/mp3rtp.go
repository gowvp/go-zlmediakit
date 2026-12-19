package rtp

import "github.com/gowvp/go-zlmediakit/internal/media"

// MP3Encoder 是 MPEG12Encoder 的别名封装，时钟频率用音频采样率。
type MP3Encoder struct{ inner *MPEG12Encoder }

// NewMP3Encoder 创建 MP3 RTP 打包器。
func NewMP3Encoder(m *Maker) *MP3Encoder {
	return &MP3Encoder{inner: NewMPEG12Encoder(m)}
}

// Input 打包一帧 MP3 数据。
func (e *MP3Encoder) Input(f media.Frame) []*Packet { return e.inner.Input(f) }

// MP3Decoder 解 RFC 2250 封装的 MP3 RTP。
type MP3Decoder struct{ inner *MPEG12Decoder }

// NewMP3Decoder 创建 MP3 解包器。
func NewMP3Decoder() *MP3Decoder {
	return &MP3Decoder{inner: NewMPEG12Decoder(media.CodecMP3)}
}

// Input 输入 RTP 包，返回拼好的 MP3 帧。
func (d *MP3Decoder) Input(p *Packet) []media.Frame { return d.inner.Input(p) }
