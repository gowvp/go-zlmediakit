package rtp

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// RTCP 报文类型。
const (
	RTCPTypeSR    = 200
	RTCPTypeRR    = 201
	RTCPTypeSDES  = 202
	RTCPTypeBYE   = 203
	RTCPTypeRTPFB = 205
	RTCPTypePSFB  = 206
	RTCPTypeXR    = 207
)

// XR 块类型。
const (
	// XRBlockRRTR 是接收端参考时间块。
	XRBlockRRTR = 4
	// XRBlockDLRR 是接收端回复的 DLRR 块。
	XRBlockDLRR = 5
	// XRBlockTargetBitrate 是目标码率块（浏览器录屏推流时会发）。
	XRBlockTargetBitrate = 42
)

const (
	rtcpHeaderSize      = 4
	srMinSize           = rtcpHeaderSize + 24
	rrMinSize           = rtcpHeaderSize + 4
	reportItemSize      = 24
	sdesChunkMinSize    = 7
	fbMinSize           = 12
	xrCommonHeaderSize  = 12
	xrRRTRSize          = 20
	dlrrItemSize        = 12
	targetBitrateItemSz = 4
	// ntpUnixOffset 是 1900 年到 1970 年的秒数，NTP 时间戳的秒部分要加上它。
	ntpUnixOffset = 0x83AA7E80
)

// ErrRTCPShort 表示这个 RTCP 包比这种类型要求的最小长度还短。
var ErrRTCPShort = errors.New("rtp: rtcp packet too short")

// ReportItem 是 SR、RR 里的一个接收报告块。
type ReportItem struct {
	SSRC             uint32
	Fraction         uint8
	Cumulative       uint32
	SeqCycles        uint16
	SeqMax           uint16
	Jitter           uint32
	LastSR           uint32
	DelaySinceLastSR uint32
}

// SdesChunk 是 SDES 里的一个块。Text 在块的长度超出报文时为 nil。
type SdesChunk struct {
	SSRC   uint32
	Type   uint8
	TxtLen uint8
	Text   []byte
}

// DLRRItem 是 XR DLRR 块里的一项。
type DLRRItem struct{ SSRC, LRR, DLRR uint32 }

// TargetBitrateItem 是 XR 目标码率块里的一项。
type TargetBitrateItem struct {
	Spatial, Temporal uint8
	Bitrate           uint32
}

// RTCPPacket 是解析出的一个 RTCP 包。Count 是按实际内容修正后的数量。
// 各类型的字段只在对应类型下有意义，其余为零值。
type RTCPPacket struct {
	Version, Padding, Count, PT uint8
	// Size 是头部声明的长度（含 RTCP 头）。
	Size int

	// SSRC 是 SR、RR、反馈包、XR 里发送者的 SSRC。
	SSRC uint32

	// SR 独有。
	NtpMSW, NtpLSW, RTPStamp, PacketCount, OctetCount uint32

	// SR、RR 的接收报告块。
	Items []ReportItem

	// SDES 的块。
	Chunks []SdesChunk

	// 反馈包（RTPFB、PSFB）。FCIInvalid 表示填充长度大到装不下 FCI 之外的固定部分。
	MediaSSRC  uint32
	FCI        []byte
	FCIInvalid bool

	// BYE。
	ByeSSRCs []uint32
	Reason   string

	// XR。
	XRBlockType   uint8
	XRBlockLength uint16
	DLRR          []DLRRItem
	TargetBitrate []TargetBitrateItem
}

// ParseRTCP 解析一个 RTCP 复合包，规则和官方一致：
// 声明长度超过剩余数据就停止；单个包解析失败只忽略这个包，继续解析后面的；
// 数量字段和实际内容不符时按实际内容修正；XR 块的 block_length 与包长交叉校验，越界的拒绝。
// 返回的字节切片（Text、FCI）引用 data，调用者要保留时自己拷贝。
func ParseRTCP(data []byte) []*RTCPPacket {
	var out []*RTCPPacket
	// 官方的循环条件是「剩余长度大于 4」，刚好 4 字节的头不会被解析。
	for remain := len(data); remain > rtcpHeaderSize; {
		size := (1 + int(binary.BigEndian.Uint16(data[2:]))) << 2
		if remain < size {
			break
		}
		if p, err := parseRTCPPacket(data[:size]); err == nil {
			out = append(out, p)
		}
		data = data[size:]
		remain -= size
	}
	return out
}

// parseRTCPPacket 解析一个已经确定长度的 RTCP 包，按类型分发。
func parseRTCPPacket(b []byte) (*RTCPPacket, error) {
	p := &RTCPPacket{Version: b[0] >> 6, Padding: b[0] >> 5 & 1, Count: b[0] & 0x1F, PT: b[1], Size: len(b)}
	var err error
	switch p.PT {
	case RTCPTypeSR:
		err = p.parseSR(b)
	case RTCPTypeRR:
		err = p.parseRR(b)
	case RTCPTypeSDES:
		p.parseSDES(b)
	case RTCPTypeRTPFB, RTCPTypePSFB:
		err = p.parseFB(b)
	case RTCPTypeBYE:
		p.parseBye(b)
	case RTCPTypeXR:
		err = p.parseXR(b)
	default:
		err = fmt.Errorf("rtp: unsupported rtcp type %d", p.PT)
	}
	if err != nil {
		return nil, err
	}
	return p, nil
}

// parseItems 从 b 的 start 处读取最多 Count 个接收报告块，Count 修正为实际读到的个数。
func (p *RTCPPacket) parseItems(b []byte, start int) {
	n := 0
	for off := start; n < int(p.Count) && off+reportItemSize <= len(b); off += reportItemSize {
		p.Items = append(p.Items, ReportItem{
			SSRC:             binary.BigEndian.Uint32(b[off:]),
			Fraction:         b[off+4],
			Cumulative:       uint32(b[off+5])<<16 | uint32(b[off+6])<<8 | uint32(b[off+7]),
			SeqCycles:        binary.BigEndian.Uint16(b[off+8:]),
			SeqMax:           binary.BigEndian.Uint16(b[off+10:]),
			Jitter:           binary.BigEndian.Uint32(b[off+12:]),
			LastSR:           binary.BigEndian.Uint32(b[off+16:]),
			DelaySinceLastSR: binary.BigEndian.Uint32(b[off+20:]),
		})
		n++
	}
	p.Count = uint8(n)
}

// parseSR 解析发送者报告。
func (p *RTCPPacket) parseSR(b []byte) error {
	if len(b) < srMinSize {
		return ErrRTCPShort
	}
	p.SSRC = binary.BigEndian.Uint32(b[4:])
	p.NtpMSW = binary.BigEndian.Uint32(b[8:])
	p.NtpLSW = binary.BigEndian.Uint32(b[12:])
	p.RTPStamp = binary.BigEndian.Uint32(b[16:])
	p.PacketCount = binary.BigEndian.Uint32(b[20:])
	p.OctetCount = binary.BigEndian.Uint32(b[24:])
	p.parseItems(b, srMinSize)
	return nil
}

// parseRR 解析接收者报告。
func (p *RTCPPacket) parseRR(b []byte) error {
	if len(b) < rrMinSize {
		return ErrRTCPShort
	}
	p.SSRC = binary.BigEndian.Uint32(b[4:])
	p.parseItems(b, rrMinSize)
	return nil
}

// parseSDES 解析源描述：块按 4 字节对齐依次排列，块长度超出报文时只记录头部，不取文本。
func (p *RTCPPacket) parseSDES(b []byte) {
	n, off := 0, rtcpHeaderSize
	for n < int(p.Count) && off+sdesChunkMinSize <= len(b) {
		c := SdesChunk{SSRC: binary.BigEndian.Uint32(b[off:]), Type: b[off+4], TxtLen: b[off+5]}
		// 文本后面还要有 1 字节的结束符才算完整地落在报文内。
		if off+sdesChunkMinSize+int(c.TxtLen) <= len(b) {
			c.Text = b[off+6 : off+6+int(c.TxtLen)]
		}
		p.Chunks = append(p.Chunks, c)
		off += (sdesChunkMinSize + int(c.TxtLen) + 3) &^ 3
		n++
	}
	p.Count = uint8(n)
}

// parseFB 解析反馈包（NACK、PLI、FIR、REMB 等）：固定 12 字节头，其余是 FCI，扣掉末尾填充。
func (p *RTCPPacket) parseFB(b []byte) error {
	if len(b) < fbMinSize {
		return ErrRTCPShort
	}
	p.SSRC = binary.BigEndian.Uint32(b[4:])
	p.MediaSSRC = binary.BigEndian.Uint32(b[8:])
	padding := 0
	if p.Padding != 0 {
		padding = int(b[len(b)-1])
	}
	if len(b) < padding+fbMinSize {
		p.FCIInvalid = true
		return nil
	}
	p.FCI = b[fbMinSize : len(b)-padding]
	return nil
}

// parseBye 解析再见包：先读 SSRC 列表，再读可选的原因；原因长度超出报文时按报文剩余长度截断。
func (p *RTCPPacket) parseBye(b []byte) {
	off, n := rtcpHeaderSize, 0
	for n < int(p.Count) && off+4 <= len(b) {
		p.ByeSSRCs = append(p.ByeSSRCs, binary.BigEndian.Uint32(b[off:]))
		off += 4
		n++
	}
	p.Count = uint8(n)
	if off+1 >= len(b) {
		return
	}
	end := min(off+1+int(b[off]), len(b))
	p.Reason = string(b[off+1 : end])
}

// parseXR 解析扩展报告。公共头至少 12 字节；RRTR 必须正好 20 字节；
// DLRR 和目标码率块的 block_length 不能超过包内实际放得下的项数，block_length 会被修正为实际可用的值。
func (p *RTCPPacket) parseXR(b []byte) error {
	if len(b) < xrCommonHeaderSize {
		return fmt.Errorf("rtp: rtcp xr packet too short: %d", len(b))
	}
	p.SSRC = binary.BigEndian.Uint32(b[4:])
	p.XRBlockType = b[8]
	p.XRBlockLength = binary.BigEndian.Uint16(b[10:])
	switch p.XRBlockType {
	case XRBlockRRTR:
		if len(b) != xrRRTRSize {
			return fmt.Errorf("rtp: rtcp xr rrtr must be %d bytes, got %d", xrRRTRSize, len(b))
		}
		p.NtpMSW = binary.BigEndian.Uint32(b[12:])
		p.NtpLSW = binary.BigEndian.Uint32(b[16:])
	case XRBlockDLRR:
		return p.parseDLRR(b)
	case XRBlockTargetBitrate:
		return p.parseTargetBitrate(b)
	default:
		return fmt.Errorf("rtp: rtcp xr bt %d not support", p.XRBlockType)
	}
	return nil
}

// parseDLRR 解析 DLRR 块，每项 3 个 32 位字。
func (p *RTCPPacket) parseDLRR(b []byte) error {
	count := int(p.XRBlockLength) / 3
	if count > (len(b)-xrCommonHeaderSize)/dlrrItemSize {
		return fmt.Errorf("rtp: rtcp xr dlrr block_length exceeds packet size: %d", p.XRBlockLength)
	}
	p.XRBlockLength = uint16(count * 3)
	for i := range count {
		off := xrCommonHeaderSize + i*dlrrItemSize
		p.DLRR = append(p.DLRR, DLRRItem{
			SSRC: binary.BigEndian.Uint32(b[off:]),
			LRR:  binary.BigEndian.Uint32(b[off+4:]),
			DLRR: binary.BigEndian.Uint32(b[off+8:]),
		})
	}
	return nil
}

// parseTargetBitrate 解析目标码率块，每项 4 字节：1 字节层号（高 4 位空间层、低 4 位时间层）加 24 位码率。
func (p *RTCPPacket) parseTargetBitrate(b []byte) error {
	count := int(p.XRBlockLength)
	if count > (len(b)-xrCommonHeaderSize)/targetBitrateItemSz {
		return fmt.Errorf("rtp: rtcp xr target bitrate block_length exceeds packet size: %d", p.XRBlockLength)
	}
	for i := range count {
		off := xrCommonHeaderSize + i*targetBitrateItemSz
		p.TargetBitrate = append(p.TargetBitrate, TargetBitrateItem{
			Spatial:  b[off] >> 4,
			Temporal: b[off] & 0x0F,
			Bitrate:  uint32(b[off+1])<<16 | uint32(b[off+2])<<8 | uint32(b[off+3]),
		})
	}
	return nil
}

// rtcpHeader 返回一个 RTCP 头（版本 2、无填充），size 是整个包的字节数（4 的倍数）。
func rtcpHeader(pt byte, count int, size int) []byte {
	b := make([]byte, size)
	b[0] = rtpVersion<<6 | byte(count&0x1F)
	b[1] = pt
	binary.BigEndian.PutUint16(b[2:], uint16(size/4-1))
	return b
}

// setNtp 把 Unix 毫秒时间写成 NTP 时间戳（高 32 位秒，低 32 位小数），算法和官方一致。
func setNtp(b []byte, unixMS uint64) {
	sec := unixMS / 1000
	usec := (unixMS % 1000) * 1000
	binary.BigEndian.PutUint32(b[0:], uint32(sec+ntpUnixOffset))
	binary.BigEndian.PutUint32(b[4:], uint32(float64(usec)*float64(uint64(1)<<32)*1.0e-6))
}

// NtpUnixMS 将 SR 的秒和 32 位小数还原为毫秒，让接收轨道能按发送端时钟对齐音视频。
func (p *RTCPPacket) NtpUnixMS() uint64 {
	if p.NtpMSW < ntpUnixOffset {
		return 0
	}
	return uint64(p.NtpMSW-ntpUnixOffset)*1000 + (uint64(p.NtpLSW) * 1000 >> 32)
}
