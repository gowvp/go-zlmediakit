package rtp

import "github.com/gowvp/go-zlmediakit/internal/media"

const (
	// aacAUHeaderSize 是 AAC 包前面的 AU-headers-length（2 字节）加一个 AU-header（2 字节）。
	aacAUHeaderSize = 4
	// aacAUHeadersBits 是 AU-headers-length 的值：一个 AU-header 共 16 位。
	aacAUHeadersBits = 16
	// aacSizeShift 是 AU-header 里长度字段（13 位）左边留给索引字段（3 位）的位数。
	aacSizeShift = 3
	// aacSizeLowMask 取出长度的低 5 位。
	aacSizeLowMask = 0x1f

	// g711MinDurMS 和 g711MaxDurMS 是 G.711 每包时长允许的范围（毫秒）。
	g711MinDurMS = 20
	g711MaxDurMS = 180
	// g711DefaultDurMS 是 G.711 每包的默认时长。
	g711DefaultDurMS = 20
	// g711Ratio 是 G.711 的压缩比：16 位采样压成 8 位。
	g711Ratio = 2
)

// AACEncoder 把 AAC 帧（mpeg4-generic，AAC-hbr）打成 RTP 包：每帧单独成包，
// 一帧超过 MTU 时拆成多个包，每个包都带同样的 AU-header（里面是整帧长度），只有最后一个包置 marker。
// 官方版不把多个 AU 合进一个包。时间戳用帧的 DTS。
type AACEncoder struct {
	maker *Maker
}

// NewAACEncoder 创建打包器。
func NewAACEncoder(m *Maker) *AACEncoder { return &AACEncoder{maker: m} }

// Input 打包一个 AAC 帧（Payload 是去掉 ADTS 头后的原始数据）。
func (e *AACEncoder) Input(f media.Frame) []*Packet {
	data := f.Payload()
	total := len(data)
	maxSize := e.maker.MaxSize() - aacAUHeaderSize
	var out []*Packet
	for len(data) > 0 {
		n := min(len(data), maxSize)
		prefix := []byte{0, aacAUHeadersBits, byte(total >> 5), byte(total&aacSizeLowMask) << aacSizeShift}
		out = append(out, e.maker.makeParts(media.TrackAudio, prefix, data[:n], n == len(data), f.DTS))
		data = data[n:]
	}
	return out
}

// G711Encoder 把 G.711 数据按固定时长（默认 20 毫秒）切成 RTP 包：先攒在缓冲里，
// 够一包就发，不足的留到下一帧；时间戳向上取整到包时长的整数倍；marker 一律为假。
type G711Encoder struct {
	maker    *Maker
	durMS    uint64
	pktBytes uint64
	rate     uint64
	channels uint64
	bits     uint64
	buf      []byte
	skip     uint64
}

// NewG711Encoder 创建打包器：sampleRate 是采样率（8000 等），channels 是声道数，sampleBit 是原始 PCM 位宽（16）。
func NewG711Encoder(m *Maker, sampleRate, channels, sampleBit int) *G711Encoder {
	return &G711Encoder{
		maker: m, durMS: g711DefaultDurMS,
		rate: uint64(sampleRate), channels: uint64(channels), bits: uint64(sampleBit),
	}
}

// SetPacketDuration 设置每包时长（毫秒）：不在 20 到 180 之间时忽略（返回 false），
// 否则向上取整到 20 的倍数。每包的字节数在收到第一帧时就定下来了，之后再改只影响时间戳的取整，和官方一致。
func (e *G711Encoder) SetPacketDuration(ms uint32) bool {
	if ms < g711MinDurMS || ms > g711MaxDurMS {
		return false
	}
	e.durMS = uint64((ms + g711MinDurMS - 1) / g711MinDurMS * g711MinDurMS)
	return true
}

// Input 输入一帧 G.711 数据，返回凑够整包的 RTP 包。
func (e *G711Encoder) Input(f media.Frame) []*Packet {
	data := f.Payload()
	var inPTS uint64
	if e.pktBytes == 0 {
		inPTS = framePTS(f)
		e.pktBytes = e.durMS * e.channels * (e.bits / 8) * e.rate / msPerSecond / g711Ratio
		if e.pktBytes == 0 {
			return nil
		}
		// 官方从源开始打包，按需接入时要跳过头一个不完整的包，不能从当前帧头重新切分。
		if rem := f.G711Offset % e.pktBytes; rem != 0 {
			e.skip = e.pktBytes - rem
		}
	} else {
		inPTS = framePTS(f) - uint64(len(e.buf))*e.durMS/e.pktBytes
	}
	if e.skip > 0 {
		n := min(e.skip, uint64(len(data)))
		e.skip -= n
		data = data[n:]
		inPTS += (n*e.durMS + e.pktBytes - 1) / e.pktBytes
	}
	e.buf = append(e.buf, data...)
	var out []*Packet
	for e.pktBytes > 0 && uint64(len(e.buf)) >= e.pktBytes {
		stamp := (inPTS + e.durMS - 1) / e.durMS * e.durMS
		out = append(out, e.maker.Make(media.TrackAudio, e.buf[:e.pktBytes], false, stamp))
		inPTS += e.durMS
		e.buf = e.buf[e.pktBytes:]
	}
	return out
}
