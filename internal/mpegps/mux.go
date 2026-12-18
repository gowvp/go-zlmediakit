package mpegps

import "errors"

// 复用器的固定参数，数值与官方版一致。
const (
	// maxPESPacket 是单个 PES 包的最大长度（0xFF80），比 64KB 略小，给海康设备留余量。
	maxPESPacket = 0xFF80
	// psmPeriod 是系统头和 PSM 的重发间隔（每 30 个输入帧一次，视频关键帧会立即重发）。
	psmPeriod = 30
	// muxRate 是 pack header 里固定写入的节目复用速率。
	muxRate = 6106
	// scrLead 是 pack header 里 SCR 比 dts 提前的量（3600 即 40ms@90kHz）。
	scrLead = 3600
	// rateBound 是系统头里的速率上限。
	rateBound = 26234
	// serviceID、serviceName 是 PSM 节目描述符里固定写入的服务标识。
	serviceID   = 0x71
	serviceName = "ireader/media-server"
)

// ErrUnknownStream 表示输入的流编号没有通过 AddStream 添加过。
var ErrUnknownStream = errors.New("mpegps: 未知的流编号")

// ErrUnsupportedCodec 表示这个流类型既不是视频也不是音频，PS 复用不支持。
var ErrUnsupportedCodec = errors.New("mpegps: 不支持的流类型")

// ErrTooManyStreams 表示视频流超过 15 路、音频流超过 31 路，或总流数超过 16 路。
var ErrTooManyStreams = errors.New("mpegps: 流数量超过上限")

// muxStream 是复用器里的一路流。
type muxStream struct {
	sid     uint8
	codecID uint8
	// bufferScale、bufferBound 是系统头里这一路流的缓冲区界限。
	bufferScale uint8
	bufferBound uint16
}

// Muxer 把基本流的帧打成 PS 包，供国标发送使用。同一个 Muxer 不能被多个 goroutine 同时使用。
type Muxer struct {
	streams    []muxStream
	videoBound int
	audioBound int
	ver        uint32
	period     uint32
}

// NewMuxer 创建复用器。
func NewMuxer() *Muxer { return &Muxer{} }

// isVideoCodec 判断流类型是不是视频。
func isVideoCodec(c uint8) bool {
	switch c {
	case StreamH264, StreamH265, StreamH266, StreamMPEG1, StreamMPEG2, StreamMPEG4, streamVC1,
		StreamSVACVideo, streamDirac, streamCAVS, streamAVS3, StreamVP8, StreamVP9, StreamAV1:
		return true
	}
	return false
}

// isAudioCodec 判断流类型是不是音频。
func isAudioCodec(c uint8) bool {
	switch c {
	case StreamAAC, StreamAAC4, StreamAACLATM, StreamAudioMP1, StreamMP3, StreamAC3, StreamDTS,
		StreamEAC3, StreamSVACAudio, StreamG711A, StreamG711U, StreamG722, StreamG723, StreamG729, StreamOpus:
		return true
	}
	return false
}

// AddStream 添加一路流并返回它的流编号：视频从 0xE0 起、音频从 0xC0 起依次分配。
// 添加后 PSM 版本加一，下一帧会立即重发系统头和 PSM。
func (m *Muxer) AddStream(codecID int) (int, error) {
	c := uint8(codecID)
	if len(m.streams) >= maxStreams {
		return 0, ErrTooManyStreams
	}
	s := muxStream{codecID: c}
	switch {
	case isVideoCodec(c):
		if m.videoBound+1 >= 16 {
			return 0, ErrTooManyStreams
		}
		s.sid = uint8(sidVideo + m.videoBound)
		s.bufferScale, s.bufferBound = 1, 400
		m.videoBound++
	case isAudioCodec(c):
		if m.audioBound+1 >= 32 {
			return 0, ErrTooManyStreams
		}
		s.sid = uint8(sidAudio + m.audioBound)
		s.bufferScale, s.bufferBound = 0, 32
		m.audioBound++
	default:
		return 0, ErrUnsupportedCodec
	}
	m.streams = append(m.streams, s)
	m.ver++
	m.period = 0
	return int(s.sid), nil
}

// findStream 按流编号找一路流。
func (m *Muxer) findStream(sid int) *muxStream {
	for i := range m.streams {
		if int(m.streams[i].sid) == sid {
			return &m.streams[i]
		}
	}
	return nil
}

// putTS 写 5 字节的 PES 时间戳，prefix 是高 4 位标记。
func putTS(b []byte, prefix byte, t int64) {
	b[0] = prefix | byte((t>>30)&0x07)<<1 | 0x01
	b[1] = byte(t >> 22)
	b[2] = byte(t>>14)&0xFE | 0x01
	b[3] = byte(t >> 7)
	b[4] = byte(t<<1)&0xFE | 0x01
}

// appendPackHeader 追加 14 字节的 pack header：SCR 取 dts 提前 40ms，复用速率固定。
func appendPackHeader(b []byte, dts int64) []byte {
	scr := int64(0)
	if dts >= scrLead {
		scr = dts - scrLead
	}
	return append(b, 0x00, 0x00, 0x01, sidPack,
		0x44|byte((scr>>30)&7)<<3|byte((scr>>28)&3),
		byte(scr>>20),
		0x04|byte((scr>>15)&0x1F)<<3|byte((scr>>13)&3),
		byte(scr>>5),
		0x04|byte(scr&0x1F)<<3,
		0x01,
		byte(muxRate>>14),
		byte(muxRate>>6),
		0x03|byte(muxRate&0x3F)<<2,
		0xF8)
}

// appendSystemHeader 追加系统头：速率上限、音视频路数、每路流的缓冲区界限。
func (m *Muxer) appendSystemHeader(b []byte) []byte {
	start := len(b)
	b = append(b, 0x00, 0x00, 0x01, sidSystem, 0, 0,
		0x80|byte(rateBound>>15)&0x7F,
		byte(rateBound>>7),
		0x01|byte(rateBound&0x7F)<<1,
		byte(m.audioBound&0x3F)<<2,
		0x20|byte(m.videoBound&0x1F),
		0x7F)
	for _, s := range m.streams {
		b = append(b, s.sid, 0xC0|s.bufferScale<<5|byte(s.bufferBound>>8)&0x1F, byte(s.bufferBound))
	}
	n := len(b) - start - 6
	b[start+4], b[start+5] = byte(n>>8), byte(n)
	return b
}

// appendPSM 追加节目流映射：版本、固定的服务描述符、每路流的类型和编号，最后是 CRC32。
func (m *Muxer) appendPSM(b []byte) []byte {
	start := len(b)
	ext := 2 + len(serviceName)
	b = append(b, 0x00, 0x00, 0x01, sidPSM, 0, 0, 0xC0|byte(m.ver&0x1F), 0x01, byte(ext>>8), byte(ext))
	b = append(b, serviceID, byte(len(serviceName)))
	b = append(b, serviceName...)
	b = append(b, 0, 0)
	mapAt := len(b) - 2
	for _, s := range m.streams {
		b = append(b, s.codecID, s.sid, 0, 0)
	}
	mapLen := len(b) - mapAt - 2
	b[mapAt], b[mapAt+1] = byte(mapLen>>8), byte(mapLen)
	total := len(b) - start - 6 + 4
	b[start+4], b[start+5] = byte(total>>8), byte(total)
	c := crc32(b[start:])
	return append(b, byte(c), byte(c>>8), byte(c>>16), byte(c>>24))
}

// appendPESHeader 追加 PES 头：只有第一个包带时间戳；视频流（stream_id 恰为 0xE0）的 dts 与 pts 不同
// 才写 dts，其他流要求 pts 等于 dts（不等时上游触发断言，这里返回 ErrAssert）。
func appendPESHeader(b []byte, sid uint8, align bool, pts, dts int64) ([]byte, error) {
	if dts != noValue && pts != dts && sid != sidVideo {
		return b, ErrAssert
	}
	flags, hdrLen := byte(0), 0
	if pts != noValue {
		flags |= 0x80
		hdrLen += 5
	}
	if dts != noValue && dts != pts {
		flags |= 0x40
		hdrLen += 5
	}
	b6 := byte(0x80)
	if align {
		b6 |= 0x04
	}
	b = append(b, 0x00, 0x00, 0x01, sid, 0, 0, b6, flags, byte(hdrLen))
	at := len(b)
	b = append(b, make([]byte, hdrLen)...)
	if flags&0x80 != 0 {
		putTS(b[at:], (flags>>2)&0x30, pts)
		at += 5
	}
	if flags&0x40 != 0 {
		putTS(b[at:], 0x10, dts)
	}
	return b, nil
}

// h26xAUD 返回 H.264/H.265/H.266 帧开头需要补的 AUD；帧自带 AUD 时不补。
func h26xAUD(codecID uint8, withAUD bool) []byte {
	if withAUD {
		return nil
	}
	switch codecID {
	case StreamH264:
		return []byte{0x00, 0x00, 0x00, 0x01, 0x09, 0xE0}
	case StreamH265:
		return []byte{0x00, 0x00, 0x00, 0x01, 0x46, 0x01, 0x50}
	case StreamH266:
		return []byte{0x00, 0x00, 0x00, 0x01, 0x00, 0xA1, 0x18}
	}
	return nil
}

// Input 把一帧基本流数据打成一个 PS 包返回：pack header（有需要时再加系统头和 PSM）加若干个 PES。
// flags 含 FlagIDR（视频关键帧，会立即重发 PSM）和 FlagWithAUD（H.26x 帧自带 AUD）。
// pts、dts 的单位是 90kHz。流编号未添加过时返回 ErrUnknownStream。
func (m *Muxer) Input(sid, flags int, pts, dts int64, data []byte) ([]byte, error) {
	s := m.findStream(sid)
	if s == nil {
		return nil, ErrUnknownStream
	}
	if flags&FlagIDR != 0 && isVideoCodec(s.codecID) {
		m.period = 0
	}
	out := make([]byte, 0, len(data)+1024+(len(data)/maxPESPacket+1)*64)
	out = appendPackHeader(out, dts)
	if m.period%psmPeriod == 0 {
		out = m.appendSystemHeader(out)
		out = m.appendPSM(out)
	}
	out, err := m.appendPESList(out, s, flags, pts, dts, data)
	if err != nil {
		return nil, err
	}
	m.period++
	return out, nil
}

// appendPESList 把一帧数据切成不超过 0xFF80 字节的 PES 依次追加；只有第一个 PES 带时间戳和 AUD。
func (m *Muxer) appendPESList(out []byte, s *muxStream, flags int, pts, dts int64, data []byte) ([]byte, error) {
	first := true
	align := flags&FlagIDR != 0
	var err error
	for len(data) > 0 {
		at := len(out)
		if out, err = appendPESHeader(out, s.sid, align, pts, dts); err != nil {
			return nil, err
		}
		pts, dts, align = noValue, noValue, false
		if first {
			out = append(out, h26xAUD(s.codecID, flags&FlagWithAUD != 0)...)
		}
		head := len(out) - at - 6
		n := min(len(data), maxPESPacket-head)
		out[at+4], out[at+5] = byte((head+n)>>8), byte(head+n)
		out = append(out, data[:n]...)
		data = data[n:]
		first = false
	}
	return out, nil
}
