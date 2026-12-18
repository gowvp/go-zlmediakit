package hls

import "github.com/gowvp/go-zlmediakit/internal/media"

// 各编码访问单元分隔符（AUD）的 NAL 类型和补写的内容，数值来自标准和官方封装库。
const (
	h264NALAUD = 9
	h265NALAUD = 35
	h266NALAUD = 20
	// opusControlPrefix 是 Opus 控制头的前 11 位全 1（0x3FF）占的两个字节。
	opusControlPrefix0 = 0x7F
	opusControlPrefix1 = 0xE0
	// opusControlMask 取第二个字节的高 3 位，用来判断是不是已经带了控制头。
	opusControlMask = 0xE0
	// opusSizeStep 是 Opus 控制头里长度字段每个 0xFF 代表的字节数。
	opusSizeStep = 255
)

// 补写的 AUD 内容：起始码加 NAL 头加一个「任意片类型」的负载。
var (
	aud264 = []byte{0, 0, 0, 1, 0x09, 0xF0}
	aud265 = []byte{0, 0, 0, 1, 0x46, 0x01, 0x50}
	aud266 = []byte{0, 0, 0, 1, 0x00, 0xA1, 0x28}
)

// putAUD 按编码在 PES 头后补写访问单元分隔符，返回写入的字节数。
// H264、H265、H266 的访问单元第一个 NAL 不是 AUD 时补一个；Opus 没有控制头时补控制头；其余编码什么也不写。
func putAUD(b []byte, c media.CodecID, payload []byte) int {
	switch c {
	case media.CodecH264:
		if !startsWithNAL(payload, func(p []byte) bool { return p[0]&0x1F == h264NALAUD }, true) {
			return copy(b, aud264)
		}
	case media.CodecH265:
		if !startsWithNAL(payload, func(p []byte) bool { return p[0]>>1&0x3F == h265NALAUD }, false) {
			return copy(b, aud265)
		}
	case media.CodecH266:
		if !startsWithNAL(payload, func(p []byte) bool { return p[1]>>3&0x1F == h266NALAUD }, false) {
			return copy(b, aud266)
		}
	case media.CodecOpus:
		if len(payload) < 3 || payload[0] != opusControlPrefix0 || payload[1]&opusControlMask != opusControlPrefix1 {
			return putOpusControl(b, len(payload))
		}
	}
	return 0
}

// putOpusControl 写 Opus 控制头：固定前缀加用 0xFF 累加的长度（ETSI TS 103 491）。
func putOpusControl(b []byte, size int) int {
	b[0], b[1] = opusControlPrefix0, opusControlPrefix1
	n := 2
	for size >= opusSizeStep {
		b[n] = 0xFF
		n++
		size -= opusSizeStep
	}
	b[n] = byte(size)
	return n + 1
}

// findNALU 找第一个起始码（至少两个 0 加一个 1）并返回它后面第一个字节的位置，没有返回 -1。
// 起始码之后至少还要有两个字节才算找到，和官方封装库一致。
func findNALU(p []byte) int {
	zeros := 0
	for i := 0; i+2 < len(p); i++ {
		if p[i] == 1 && zeros >= 2 {
			return i + 1
		}
		if p[i] == 0 {
			zeros++
		} else {
			zeros = 0
		}
	}
	return -1
}

// startsWithNAL 判断访问单元的第一个 NAL 是不是 is 认可的那种（用来找 AUD）。
// skipZero 为真时跳过类型为 0 的 NAL 继续往后找（H264 的写法，对应 00 00 00 01 00 这种前导）。
func startsWithNAL(p []byte, is func([]byte) bool, skipZero bool) bool {
	for off := 0; off < len(p); {
		i := findNALU(p[off:])
		if i < 0 {
			return false
		}
		nal := p[off+i:]
		if skipZero && nal[0]&0x1F == 0 {
			off += i
			continue
		}
		return len(nal) >= 2 && is(nal)
	}
	return false
}
