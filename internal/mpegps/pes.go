package mpegps

// packet 是一路流里正在累积的输出包：同一个 dts 的多个 PES 载荷合在一起，
// H.264/H.265 则按接入单元切分后再输出。
type packet struct {
	sid     uint8
	codecID uint8
	flags   int
	pts     int64
	dts     int64
	data    []byte
	// small 只在异常大AU晋升期间保留上一常态工作区，消费后复用，不留大型空闲背板。
	small []byte
	vcl   int
}

// pesInfo 是一路流（一个 stream_id）的解析状态：PSM 给的类型、当前 PES 头的字段和累积的包。
type pesInfo struct {
	pid     uint16
	sid     uint8
	codecID uint8
	// length 是当前 PES 里载荷的字节数（已扣掉头部）；为 0 表示长度未知（海康流）。
	length uint32
	// dataAlignment 是 PES 头里的数据对齐标志，上游用它当作关键帧标志。
	dataAlignment bool
	pts, dts      int64
	flags         int
	pkt           packet
}

// readTS 读 PES 头里 5 字节的 33 位时间戳（首字节已读出为 first）。
func readTS(r *reader, first byte) int64 {
	hi := (uint64(first) >> 1 & 0x07) << 30
	return int64(hi | uint64(r.read30()))
}

// readPESHeader 读 MPEG-2 的 PES 头（起始码和 stream_id 已读完）。
// 返回 parseOK、needMore（数据不够）或 invalid（头里的长度自相矛盾，丢弃这个包）。
func readPESHeader(p *pesInfo, r *reader) int {
	p.length = uint32(r.read16())
	p.dataAlignment = (r.read8()>>2)&1 != 0
	v := r.read8()
	ptsDts, escr, esRate := (v>>6)&3, (v>>5)&1 != 0, (v>>4)&1 != 0
	hdrLen := uint32(r.read8())
	if p.length > 0 && p.length < hdrLen+3 {
		return invalid
	}
	end := r.tell() + int(hdrLen)
	if r.bad || end > r.length() {
		return needMore
	}
	if ptsDts&2 != 0 {
		p.pts = readTS(r, r.read8())
	}
	if ptsDts&1 != 0 {
		p.dts = readTS(r, r.read8())
	} else if ptsDts&2 != 0 {
		p.dts = p.pts
	}
	if escr {
		r.read32()
		r.read16()
	}
	if esRate {
		r.read8()
		r.read15()
	}
	if p.length > 0 {
		if p.length < hdrLen+3 {
			return invalid
		}
		p.length -= hdrLen + 3
	}
	r.seek(end)
	must(!r.bad)
	return parseOK
}

// readPESHeaderMPEG1 读 MPEG-1 的 PES 头（只有 PTS/DTS、没有 PES 扩展）。
// 注意：只有 PTS 时 dts 保持上一次的值，这是上游的行为。
func readPESHeaderMPEG1(p *pesInfo, r *reader) int {
	p.length = uint32(r.read16())
	start := r.tell()
	v := r.read8()
	for !r.bad && v == 0xFF {
		v = r.read8()
	}
	if v&0xC0 == 0x40 {
		r.skip(2) // STD_buffer_scale / STD_buffer_size
		v = r.read8()
	}
	switch {
	case v&0xF0 == 0x20:
		p.pts = readTS(r, v)
	case v&0xF0 == 0x30:
		p.pts = readTS(r, v)
		p.dts = readTS(r, r.read8())
	default:
		must(v == 0x0F)
	}
	if r.bad {
		return needMore
	}
	used := uint32(r.tell() - start)
	if p.length > 0 {
		if p.length < used {
			return invalid
		}
		p.length -= used
	}
	must(!r.bad)
	return parseOK
}

// handler 是输出包的回调。data 只在回调期间有效。
type handler func(stream uint16, codecID uint8, flags int, pts, dts int64, data []byte)

// isH26x 判断编码类型是不是 H.264/H.265/H.266。
func isH26x(c uint8) bool { return c == StreamH264 || c == StreamH265 || c == StreamH266 }

// packetSteadyCap 是常态解复用工作区阈值，不限制AU/PS大小；大包仍支持原10MB上限。
const packetSteadyCap = 16 << 10

// appendPacket 把载荷追加到累积包里，超过 10MB（或长度回绕）返回 ErrInvalid。
func appendPacket(pkt *packet, data []byte) error {
	if len(pkt.data)+len(data) > packetMax {
		return ErrInvalid
	}
	old := pkt.data
	pkt.data = append(pkt.data, data...)
	if cap(old) > 0 && cap(old) <= packetSteadyCap && cap(pkt.data) > packetSteadyCap {
		pkt.small = old[:0]
	}
	return nil
}

// consumePrefix 在所有回调已返回后移除已消费的前缀；常态仅原地移动，大包不继续常驻。
// 尾部仍超过阈值时保留晋升背板，直到必要数据消费完，完整未解析字节不会丢失。
func (pkt *packet) consumePrefix(n int) {
	tail := pkt.data[n:]
	if cap(pkt.data) <= packetSteadyCap || len(tail) > packetSteadyCap {
		pkt.data = pkt.data[:copy(pkt.data, tail)]
		return
	}
	if cap(pkt.small) < len(tail) {
		pkt.small = make([]byte, len(tail))
	}
	pkt.data = pkt.small[:len(tail)]
	copy(pkt.data, tail)
	pkt.small = nil
}

// h26xFilter 把一个完整的接入单元交给回调（stream 是这一路流的编号）：先跳过开头的 AUD，再从起始码开始输出。
func h26xFilter(stream uint16, pkt *packet, data []byte, h handler) {
	off, i := 0, 0
	for off < len(data) {
		var leading int
		leading, i = findNalu(data[off:])
		must(i >= 0)
		t := data[off+i]
		isAUD := (pkt.codecID == StreamH264 && t&0x1F == 9) || (pkt.codecID != StreamH264 && (t>>1)&0x3F == 35)
		if isAUD {
			off += i + 1
			continue
		}
		i -= leading // 退回到 00 00 00 01 的开头
		break
	}
	// 全部都是 AUD 时 off 已经越过数据末尾，上游此时会越界读取；这里按越界处理为断言失败。
	must(off+i >= 0 && off+i <= len(data))
	h(stream, pkt.codecID, pkt.flags, pkt.pts, pkt.dts, data[off+i:])
}

// h26xPacket 处理 H.264/H.265/H.266 的累积包：在新追加的数据附近找新接入单元的边界，
// 每找到一个就把前面完整的一帧输出，剩下的留到下次。size 是本次需要检查的新增字节数，
// *consume 是本次追加的数据里实际算作已用掉的字节数。
// 允许超长：这是一个紧贴官方状态机的整体判断，拆开会让边界条件散落在多处，更难逐行对照。
func h26xPacket(pkt *packet, p *pesInfo, size int, consume *int, h handler) {
	n := 5
	if p.codecID == StreamH264 {
		n = 4
	}
	end := len(pkt.data)
	start := 0
	if len(pkt.data)-size >= n {
		start = end - size - n
	}
	if pkt.codecID == 0 {
		pkt.pts, pkt.dts, pkt.sid, pkt.codecID, pkt.flags = p.pts, p.dts, p.sid, p.codecID, p.flags
	}
	kind := &kindH266
	switch pkt.codecID {
	case StreamH264:
		kind = &kindH264
	case StreamH265:
		kind = &kindH265
	}
	data := 0
	for {
		at := findNewAccessUnit(kind, pkt.data[start:end], &pkt.vcl)
		if at < 0 {
			break
		}
		must(pkt.vcl > 0)
		if pkt.vcl == vclCorrupt {
			// 视频数据里夹着 00 00 01 BA：前面的包多半丢了数据，丢弃已累积的内容。
			r := (start + at) - (len(pkt.data) - *consume)
			must(r >= 0 && r <= *consume)
			if r >= 0 && r <= *consume {
				*consume = r
			}
			pkt.flags |= FlagPacketCorrupt
			pkt.consumePrefix(len(pkt.data))
			pkt.vcl = 0
			return
		}
		start += at
		pkt.flags &^= FlagIDR
		if pkt.vcl == vclIDR {
			pkt.flags |= FlagIDR
		}
		h26xFilter(p.pid, pkt, pkt.data[data:start], h)
		data = start
		pkt.vcl = 0
	}
	pkt.pts, pkt.dts, pkt.sid, pkt.flags = p.pts, p.dts, p.sid, p.flags
	pkt.codecID = p.codecID
	if data != 0 {
		pkt.consumePrefix(data)
	}
}

// verifyPacket 在一个包累积完整后校正流的编码类型：
// PSM 缺失或标成保留类型的视频流按内容推断 H.264/H.265；
// 大华设备把 ADTS 的 AAC 装在 G711 里，ADTS 长度链能首尾相接就改成 AAC。
func verifyPacket(p *pesInfo, pkt *packet) {
	if p.codecID == StreamReserved {
		if codec, ok := verifyCodec(pkt.data); ok {
			scCodec := [...]uint8{StreamReserved, StreamH264, StreamH265, StreamH266, StreamMPEG4}
			pkt.codecID = scCodec[codec]
			p.codecID = pkt.codecID
		}
	}
	if (p.codecID == StreamG711A || p.codecID == StreamG711U) && len(pkt.data) > 7 &&
		pkt.data[0] == 0xFF && pkt.data[1]&0xF0 == 0xF0 {
		n, i := 7, 0
		for i+7 < len(pkt.data) && n >= 7 {
			n = int(pkt.data[i+3]&0x03)<<11 | int(pkt.data[i+4])<<3 | int(pkt.data[i+5]>>5)&0x07
			i += n
		}
		if i == len(pkt.data) {
			pkt.codecID = StreamAAC
			p.codecID = StreamAAC
		}
	}
}

// pesPacket 接收一段 PES 载荷：时间戳变了（或新的 pack 开始）就先输出累积的包，
// 再把新载荷并入；音频等非 H.26x 的流在载荷收齐时立即输出。返回 ErrInvalid 表示累积超限。
// *consume 返回本次数据里算作已用掉的字节数（通常等于 len(data)）。
func pesPacket(p *pesInfo, data []byte, consume *int, start bool, h handler) error {
	pkt := &p.pkt
	total := len(data)
	*consume = len(data)
	if len(pkt.data) > 0 && (pkt.dts != p.dts || start) && !isH26x(pkt.codecID) {
		if p.codecID == 0 {
			verifyPacket(p, pkt)
		}
		if !isH26x(p.codecID) {
			h(p.pid, pkt.codecID, pkt.flags, pkt.pts, pkt.dts, pkt.data)
			pkt.consumePrefix(len(pkt.data))
		} else {
			must(pkt.codecID == 0)
			pkt.codecID = p.codecID
			total += len(pkt.data)
		}
	}
	if err := appendPacket(pkt, data); err != nil {
		return err
	}
	if isH26x(p.codecID) {
		h26xPacket(pkt, p, total, consume, h)
		return nil
	}
	pkt.pts, pkt.dts, pkt.sid, pkt.codecID, pkt.flags = p.pts, p.dts, p.sid, p.codecID, p.flags
	if p.sid != sidVideo && p.length > 0 && uint32(len(pkt.data)) >= p.length {
		verifyPacket(p, pkt)
		if isH26x(p.codecID) {
			h26xPacket(pkt, p, len(data), consume, h)
			return nil
		}
		must(uint32(len(pkt.data)) == p.length || pkt.flags&FlagPacketCorrupt != 0)
		h(p.pid, pkt.codecID, pkt.flags, pkt.pts, pkt.dts, pkt.data[:p.length])
		pkt.consumePrefix(len(pkt.data))
	}
	return nil
}
