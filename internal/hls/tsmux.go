package hls

import (
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/mpegps"
)

// TS 封装用到的固定数值，来自 MPEG-2 系统标准和官方使用的封装库，改动会直接改变输出字节。
const (
	// tsPacketSize 是一个 TS 包的长度。
	tsPacketSize = 188
	// tsSyncByte 是每个 TS 包的第一个字节。
	tsSyncByte = 0x47
	// pidPAT、pidSDT 是 PAT 表和 SDT 表固定的 PID。
	pidPAT = 0x00
	pidSDT = 0x11
	// firstPID 是第一个动态 PID：先给节目的 PMT，之后依次给各条流。
	firstPID = 0x100
	// noPCRPID 表示还没有确定 PCR 所在的 PID。
	noPCRPID = 0x1FFF
	// patPeriod 是 PAT/PMT 的最长重发间隔，单位 90kHz（400 毫秒）。
	patPeriod = 400 * 90
	// patCycle 是每写这么多帧也要重发一次 PAT/PMT。
	patCycle = 50
	// tsUnitStart 是 TS 头第二个字节里的「负载单元起始」标志。
	tsUnitStart = 0x40
	// afFlagPCR、afFlagRandomAccess 是适配字段标志：带 PCR、随机访问点。
	afFlagPCR          = 0x10
	afFlagRandomAccess = 0x40
	// pcrClockRatio 把 90kHz 的时间换算成 PCR 用的 27MHz。
	pcrClockRatio = 300
	// pesHeaderLen 是 PES 头固定的 6 个字节（起始码、流编号、长度）。
	pesHeaderLen = 6
	// pesMaxLen 是 PES 长度字段能表示的最大值，超过时写 0 表示不限长。
	pesMaxLen = 0xFFFF
	// 各类 PES 流编号：视频、音频、私有流 1。
	sidVideo    = 0xE0
	sidAudio    = 0xC0
	sidPrivate1 = 0xBD
	// 表的编号：PAT、PMT、SDT。
	tableIDPAT = 0x00
	tableIDPMT = 0x02
	tableIDSDT = 0x42
	// maxStreams 是一个节目最多能放的流数，和官方封装库的数组长度一致。
	maxStreams = 4
	// serviceName 是 SDT 里写的服务名；提供者名取它的前 7 个字节（官方封装库的写法）。
	serviceName     = "ireader/media-server"
	serviceProvider = len("encoder")
	// opusTag 是 Opus 的扩展描述符标记；opusDefaultChannels 是没有额外信息时写的声道数。
	opusTag             = 0x80
	opusDefaultChannels = 2
)

// tsStream 是节目里的一条流。
type tsStream struct {
	codec      media.CodecID
	streamType uint8
	pid        uint16
	sid        uint8
	cc         uint8
}

// tsMuxer 把帧封成 MPEG-TS 包，输出字节和官方使用的封装库一致：同样的 PID 分配、PAT/PMT/SDT 内容与重发节奏、
// PCR 位置、PES 头和填充方式。一个实例只有一个节目，连续计数器在整个实例生命周期里一直累加。
type tsMuxer struct {
	streams   []*tsStream
	pmtVer    uint8
	pcrPID    uint16
	patCC     uint8 // PAT 与 SDT 共用这个计数器（官方封装库如此）
	pmtCC     uint8
	patTime   int64 // 上次写 PAT 时的时间（90kHz），0 表示需要马上写
	patCount  int
	sdtTime   int64 // 写过 SDT 时的时间，为 0 表示还要写
	nextPID   uint16
	out       []byte
	pmtPID    uint16
	hasTables bool
}

// newTSMuxer 创建空的封装器；第一条流加入时才分配节目的 PMT PID。
func newTSMuxer() *tsMuxer {
	return &tsMuxer{pcrPID: noPCRPID, nextPID: firstPID}
}

// streamTypeOf 返回编码对应的 TS 流类型，0 表示 TS 不支持这种编码。对应表来自官方的编码表。
func streamTypeOf(c media.CodecID) uint8 {
	switch c {
	case media.CodecH264:
		return mpegps.StreamH264
	case media.CodecH265:
		return mpegps.StreamH265
	case media.CodecH266:
		return mpegps.StreamH266
	case media.CodecAAC:
		return mpegps.StreamAAC
	case media.CodecG711A:
		return mpegps.StreamG711A
	case media.CodecG711U:
		return mpegps.StreamG711U
	case media.CodecOpus:
		return mpegps.StreamOpus
	case media.CodecVP8:
		return mpegps.StreamVP8
	case media.CodecVP9:
		return mpegps.StreamVP9
	case media.CodecAV1:
		return mpegps.StreamAV1
	case media.CodecJPEG:
		return 0x21
	case media.CodecMP3:
		return mpegps.StreamMP3
	default:
		return streamTypeOfOther(c)
	}
}

// streamTypeOfOther 补齐 streamTypeOf 里放不下的几种国标编码。
func streamTypeOfOther(c media.CodecID) uint8 {
	switch c {
	case media.CodecSVACV:
		return mpegps.StreamSVACVideo
	case media.CodecSVACA:
		return mpegps.StreamSVACAudio
	case media.CodecG722:
		return mpegps.StreamG722
	case media.CodecG723:
		return mpegps.StreamG723
	case media.CodecG729:
		return mpegps.StreamG729
	case media.CodecMP2V:
		return mpegps.StreamMPEG2
	case media.CodecMP2A:
		return mpegps.StreamAudioMP1
	default:
		return 0
	}
}

// sidOfType 按流类型决定 PES 的流编号：视频 0xE0、音频 0xC0，其余用私有流 1。
func sidOfType(t uint8) uint8 {
	switch t {
	case mpegps.StreamH264, mpegps.StreamH265, mpegps.StreamH266, mpegps.StreamMPEG1, mpegps.StreamMPEG2,
		mpegps.StreamMPEG4, 0xEA, mpegps.StreamSVACVideo, 0xD1, 0x42, 0xD4,
		mpegps.StreamVP8, mpegps.StreamVP9, mpegps.StreamAV1:
		return sidVideo
	case mpegps.StreamAAC, mpegps.StreamAAC4, mpegps.StreamAACLATM, mpegps.StreamAudioMP1, mpegps.StreamMP3,
		mpegps.StreamAC3, mpegps.StreamDTS, mpegps.StreamEAC3, mpegps.StreamSVACAudio, mpegps.StreamG711A,
		mpegps.StreamG711U, mpegps.StreamG722, mpegps.StreamG723, mpegps.StreamG729, mpegps.StreamOpus:
		return sidAudio
	default:
		return sidPrivate1
	}
}

// addStream 加入一条流并返回它的序号；编码不受 TS 支持、或流数超过上限时返回 false。
// 第一条流加入时同时建立节目（占用第一个动态 PID 作 PMT PID），之后每加一条流 PMT 版本加一并要求马上重发 PAT/PMT。
func (m *tsMuxer) addStream(c media.CodecID) (int, bool) {
	t := streamTypeOf(c)
	if t == 0 || len(m.streams) >= maxStreams {
		return 0, false
	}
	if !m.hasTables {
		m.pmtPID, m.nextPID, m.hasTables = m.nextPID, m.nextPID+1, true
	}
	s := &tsStream{codec: c, streamType: t, pid: m.nextPID, sid: sidOfType(t)}
	m.nextPID++
	m.streams = append(m.streams, s)
	m.pmtVer = (m.pmtVer + 1) % 32
	m.patTime, m.patCount = 0, 0
	return len(m.streams) - 1, true
}

// mpegCRC32 计算 PSI 表用的 CRC-32（多项式 0x04C11DB7，初值全 1，不反转，不取反）。
func mpegCRC32(data []byte) uint32 {
	crc := uint32(0xFFFFFFFF)
	for _, b := range data {
		crc ^= uint32(b) << 24
		for range 8 {
			if crc&0x80000000 != 0 {
				crc = crc<<1 ^ 0x04C11DB7
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}

// putCRC 在表的末尾追加 CRC，高字节在前。
func putCRC(sec []byte) []byte {
	crc := mpegCRC32(sec)
	return append(sec, byte(crc>>24), byte(crc>>16), byte(crc>>8), byte(crc))
}

// patSection 生成 PAT 表：一个节目，指向 PMT 所在的 PID。
func (m *tsMuxer) patSection() []byte {
	sec := []byte{tableIDPAT, 0xB0, 13, 0, 1, 0xC1, 0, 0, 0, 1, 0xE0 | byte(m.pmtPID>>8), byte(m.pmtPID)}
	return putCRC(sec)
}

// pmtSection 生成 PMT 表：PCR 所在 PID 和每条流的类型与 PID，Opus 带两个描述符。
func (m *tsMuxer) pmtSection() []byte {
	sec := []byte{
		tableIDPMT, 0, 0, 0, 1, 0xC1 | m.pmtVer<<1, 0, 0,
		0xE0 | byte(m.pcrPID>>8), byte(m.pcrPID), 0xF0, 0,
	}
	for _, s := range m.streams {
		desc := pmtDescriptor(s)
		typ := s.streamType
		if typ == mpegps.StreamOpus {
			typ = 0x06 // 私有数据，真正的编码由描述符说明
		}
		sec = append(sec, typ, 0xE0|byte(s.pid>>8), byte(s.pid), 0xF0|byte(len(desc)>>8), byte(len(desc)))
		sec = append(sec, desc...)
	}
	n := len(sec) + 4 - 3
	sec[1], sec[2] = 0xB0|byte(n>>8), byte(n)
	return putCRC(sec)
}

// pmtDescriptor 返回一条流在 PMT 里的描述符：只有 Opus 需要（注册描述符加扩展描述符），其余为空。
func pmtDescriptor(s *tsStream) []byte {
	if s.streamType != mpegps.StreamOpus {
		return nil
	}
	return []byte{0x05, 4, 'O', 'p', 'u', 's', 0x7F, 2, opusTag, opusDefaultChannels}
}

// sdtSection 生成 SDT 表：一个服务，提供者名和服务名都取官方封装库里写死的文字。
func (m *tsMuxer) sdtSection() []byte {
	svc := []byte(serviceName)
	n1, v1 := serviceProvider, len(svc)
	s1 := 3 + 1 + n1 + 1 + v1
	length := 3 + s1 + 5 + 5 + 4
	sec := []byte{tableIDSDT, 0xF0 | byte(length>>8), byte(length), 0, 1, 0xC1, 0, 0, 0, 1, 0xFF}
	sec = append(sec, 0, 1, 0xFC, 0x80|byte(s1>>8), byte(s1), 0x48, byte(3+n1+v1), 1, byte(n1))
	sec = append(sec, svc[:n1]...)
	sec = append(sec, byte(v1))
	sec = append(sec, svc...)
	return putCRC(sec)
}

// appendSection 把一张表放进一个单独的 TS 包：负载起始、指针字段为 0，余下用 0xFF 填满。
func (m *tsMuxer) appendSection(pid uint16, cc *uint8, sec []byte) {
	var p [tsPacketSize]byte
	p[0] = tsSyncByte
	p[1] = tsUnitStart | byte(pid>>8)&0x1F
	p[2] = byte(pid)
	p[3] = 0x10 | *cc&0x0F
	*cc = (*cc + 1) % 16
	n := copy(p[5:], sec)
	for i := 5 + n; i < tsPacketSize; i++ {
		p[i] = 0xFF
	}
	m.out = append(m.out, p[:]...)
}

// isVideoSid 判断流编号是不是视频（高三位都是 1）。
func isVideoSid(sid uint8) bool { return sid&sidVideo == sidVideo }

// write 把一帧封成 TS 包并返回字节（只在下次调用前有效）。idr 表示这一帧是关键帧；
// pts、dts 单位 90kHz。需要时先写 SDT、PAT、PMT，再写这一帧的 PES。
func (m *tsMuxer) write(idx int, idr bool, pts, dts int64, payload []byte) []byte {
	s := m.streams[idx]
	m.out = m.out[:0]
	if m.pcrPID == noPCRPID || (isVideoSid(s.sid) && m.pcrPID != s.pid) {
		m.pcrPID, m.patTime, m.patCount = s.pid, 0, 0
	}
	m.patCount++
	if m.patCount%patCycle == 0 || m.patTime == 0 || m.patTime+patPeriod <= dts || (isVideoSid(s.sid) && idr) {
		m.patCount, m.patTime = 0, dts
		if m.sdtTime == 0 {
			m.sdtTime = dts
			m.appendSection(pidSDT, &m.patCC, m.sdtSection())
		}
		m.appendSection(pidPAT, &m.patCC, m.patSection())
		m.appendSection(m.pmtPID, &m.pmtCC, m.pmtSection())
	}
	m.writePES(s, idr, pts, dts, payload)
	return m.out
}

// writePES 把一帧数据切成一个或多个 TS 包，第一个包带 PES 头。
func (m *tsMuxer) writePES(s *tsStream, idr bool, pts, dts int64, payload []byte) {
	for first := true; len(payload) > 0; first = false {
		var pkt [tsPacketSize]byte
		n := m.fillPacket(&pkt, s, first, idr, pts, dts, payload)
		payload = payload[n:]
		m.out = append(m.out, pkt[:]...)
	}
}

// fillPacket 填好一个 TS 包并返回消耗的负载字节数。
// 包头之后依次是：适配字段（第一个包按需带 PCR 和随机访问标志）、PES 头（只有第一个包）、
// 视频访问单元分隔符（缺失时补）、负载；负载不够填满时用适配字段的填充字节补齐。
// 这个函数照官方封装库的包装顺序一步步写，拆开反而会打乱偏移的对应关系，所以略长。
func (m *tsMuxer) fillPacket(pkt *[tsPacketSize]byte, s *tsStream, first, idr bool, pts, dts int64, payload []byte) int {
	pkt[0] = tsSyncByte
	pkt[1] = byte(s.pid>>8) & 0x1F
	pkt[2] = byte(s.pid)
	pkt[3] = 0x10 | s.cc&0x0F
	s.cc = (s.cc + 1) % 16
	if first && s.pid == m.pcrPID {
		pkt[3] |= 0x20
		pkt[5] |= afFlagPCR
	}
	if first && idr {
		pkt[3] |= 0x20
		pkt[5] |= afFlagRandomAccess
	}
	header := 4
	if pkt[3]&0x20 != 0 {
		pkt[4] = 1
		if pkt[5]&afFlagPCR != 0 {
			putPCR(pkt[6:12], dts*pcrClockRatio)
			pkt[4] += 6
		}
		header = 4 + 1 + int(pkt[4])
	}
	p := header
	if first {
		pkt[1] |= tsUnitStart
		p += putPESHeader(pkt[header:], s.sid, idr, pts, dts)
		p += putAUD(pkt[p:], s.codec, payload)
		length := p - header - pesHeaderLen + len(payload)
		if length > pesMaxLen {
			length = 0
		}
		pkt[header+4], pkt[header+5] = byte(length>>8), byte(length)
	}
	return placePayload(pkt, header, p, payload)
}

// placePayload 把负载放进包里并返回放入的字节数：包放不满时先把 PES 头挪到靠后的位置，
// 再用适配字段的 0xFF 把前面补齐（没有适配字段就新建一个）。header 是 PES 头起点，p 是头结束的位置。
func placePayload(pkt *[tsPacketSize]byte, header, p int, payload []byte) int {
	if p+len(payload) >= tsPacketSize {
		return copy(pkt[p:], payload)
	}
	stuff := tsPacketSize - (p + len(payload))
	hdrLen := p - header
	if hdrLen > 0 {
		copy(pkt[tsPacketSize-len(payload)-hdrLen:], pkt[header:p])
	}
	if pkt[3]&0x20 != 0 {
		for i := range stuff {
			pkt[4+1+int(pkt[4])+i] = 0xFF
		}
		pkt[4] += byte(stuff)
	} else {
		pkt[3] |= 0x20
		pkt[4] = byte(stuff - 1)
		if pkt[4] > 0 {
			pkt[5] = 0
		}
		for i := 6; i < 6+stuff-2; i++ {
			pkt[i] = 0xFF
		}
	}
	return copy(pkt[5+int(pkt[4])+hdrLen:], payload)
}

// putPCR 写 6 字节的 PCR：33 位基数加 9 位扩展，中间 6 位保留位全 1。v 的单位是 27MHz。
func putPCR(b []byte, v int64) {
	base, ext := v/pcrClockRatio, v%pcrClockRatio
	b[0] = byte(base >> 25)
	b[1] = byte(base >> 17)
	b[2] = byte(base >> 9)
	b[3] = byte(base >> 1)
	b[4] = byte(base&1)<<7 | 0x7E | byte(ext>>8)&1
	b[5] = byte(ext)
}

// putPESHeader 写 PES 头（长度字段先空着，由调用者回填）并返回头的长度：
// 流编号、数据对齐标志（关键帧）、PTS，以及 DTS 与 PTS 不同时的 DTS。
func putPESHeader(b []byte, sid uint8, idr bool, pts, dts int64) int {
	b[0], b[1], b[2], b[3] = 0, 0, 1, sid
	b[6] = 0x80
	if idr {
		b[6] |= 0x04
	}
	flags, n := byte(0x80), 5
	if dts != pts {
		flags |= 0x40
		n += 5
	}
	b[7], b[8] = flags, byte(n)
	p := 9
	p += putTimestamp(b[p:], flags>>2&0x30, pts)
	if dts != pts {
		p += putTimestamp(b[p:], 0x10, dts)
	}
	return p
}

// putTimestamp 写 5 字节的时间戳字段，prefix 是高 4 位的标记（只有 PTS 时 0x2，PTS 加 DTS 时 0x3，DTS 是 0x1）。
func putTimestamp(b []byte, prefix byte, v int64) int {
	b[0] = prefix | byte(v>>30&0x07)<<1 | 1
	b[1] = byte(v >> 22)
	b[2] = byte(v>>14)&0xFE | 1
	b[3] = byte(v >> 7)
	b[4] = byte(v<<1)&0xFE | 1
	return 5
}
