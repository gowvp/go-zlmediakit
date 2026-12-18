package mpegps

// 本文件解析 PS 里不带媒体数据的几种头：pack header、系统头、节目流目录（PSD）、
// 节目流映射（PSM）。这些头里的大部分字段解复用并不使用，仍然按顺序读出来，
// 因为读越界会让上游报错，行为要一致。

// packHeader 记录最近一个 pack header 的类型；解复用只关心是 MPEG-1 还是 MPEG-2。
type packHeader struct {
	mpeg2 bool
}

// readPackHeader 读 pack header（起始码 00 00 01 BA 已读完）。
// MPEG-1 的第一个字节高两位是 00；MPEG-2 带 10 字节固定内容和最多 7 字节填充。
func readPackHeader(h *packHeader, r *reader) int {
	v := r.read8()
	if v&0xC0 == 0 {
		h.mpeg2 = false
		r.read30() // SCR 的低 30 位
		r.read8()  // mux_rate 的高 7 位
		r.read15()
	} else {
		h.mpeg2 = true
		r.read64()
		stuffing := int(r.read8() & 0x07)
		r.skip(stuffing)
	}
	if r.bad {
		return needMore
	}
	return parseOK
}

// readSystemHeader 读系统头（起始码已读完）：长度、速率界限、各路流的缓冲区界限。
func readSystemHeader(r *reader) int {
	n := int(r.read16())
	end := r.tell() + n
	if r.bad || end > r.length() {
		return needMore
	}
	r.read8()
	r.read15()
	r.read8()
	r.read8()
	r.read8()
	for i := 0; !r.bad && r.tell()+1 < end && i < maxStreams; i++ {
		v := r.read8()
		if v&0x80 != 0x80 {
			break
		}
		if v == sidExtension {
			must(r.read8() == 0xC0)
			r.read8()
			must(r.read8() == 0xB6)
		}
		r.read16()
	}
	must(!r.bad)
	r.seek(end)
	return parseOK
}

// readPSD 读节目流目录（起始码已读完）。目录内容解复用不使用，只做长度和格式检查。
func readPSD(r *reader) int {
	n := int(r.read16())
	end := r.tell() + n
	if r.bad || end > r.length() {
		return needMore
	}
	units := int(r.read15())
	must(units <= 16)
	r.read45()
	r.read45()
	for i := 0; !r.bad && r.tell()+18 <= end && i < units && i < 16; i++ {
		id := r.read8()
		r.read45()
		r.read16()
		v := r.read8()
		if id != sidExtend {
			must(v&0x70 == 0)
		}
		r.read30()
		r.read15()
		r.read8()
		v = r.read8()
		if id != sidExtend {
			must(v&0x0F == 0)
		}
	}
	must(!r.bad)
	must(end == r.tell())
	return parseOK
}

// descriptorMinLen 是各种基本流描述符（PSM 里每路流后面的附加信息）标签对应的最小长度，
// 长度不足时上游会触发断言。描述符的其他字段解复用不使用，这里不展开。
var descriptorMinLen = map[byte]byte{
	2: 1, 3: 1, 4: 4, 5: 4, 11: 2, 27: 1, 28: 1, 37: 5, 38: 5, 40: 4, 42: 2,
	43: 3, 48: 13, 49: 8, 56: 13, 57: 6, 58: 6, 0x40: 9,
}

// readDescriptor 读一个基本流描述符：标签、长度、内容，读完后跳到描述符末尾。
func readDescriptor(r *reader) {
	tag := r.read8()
	n := r.read8()
	if r.bad {
		return
	}
	start := r.tell()
	if lim, ok := descriptorMinLen[tag]; ok {
		must(n >= lim)
	}
	r.seek(start + int(n))
}

// psm 是节目流映射：版本号和各路流的类型。
type psm struct {
	ver     uint32
	streams [maxStreams]pesInfo
	count   int
}

// fetch 找到 sid 对应的流，没有就占用一个新位置；位置用完返回 nil。
func (m *psm) fetch(sid uint8) *pesInfo {
	for i := range m.count {
		if m.streams[i].sid == sid {
			return &m.streams[i]
		}
	}
	if m.count >= maxStreams {
		must(false)
		return nil
	}
	m.count++
	return &m.streams[m.count-1]
}

// readPSM 读节目流映射（起始码已读完），把流类型记入 m。
// 流信息区的长度以 PSM 总长度为准，不信任中间那个长度字段（与官方一致）。
func readPSM(m *psm, r *reader) int {
	mapLen := r.read16()
	end := r.tell() + int(mapLen)
	if r.bad || end > r.length() {
		return needMore
	}
	v := r.read8()
	singleExt := (v>>6)&1 != 0
	m.ver = uint32(v & 0x1F)
	r.read8()
	infoLen := r.read16()
	if uint32(infoLen)+4+2 > uint32(mapLen) {
		return invalid
	}
	r.skip(int(infoLen))
	r.read16()
	mapSize := mapLen - infoLen - 10 // 16 位无符号运算，可能回绕，与官方一致
	end = r.tell() + int(mapSize)
	if readPSMStreams(m, r, end, singleExt) == invalid {
		return invalid
	}
	r.read32() // CRC32
	must(!r.bad)
	must(end+4 == r.tell())
	return parseOK
}

// readPSMStreams 读 PSM 里每一路流的（流类型、流编号、描述符）三元组，读到 end 或流数量达到上限为止。
// 单独拆出是为了让 readPSM 保持在 40 行以内；长度对不上时返回 invalid，否则返回 parseOK。
func readPSMStreams(m *psm, r *reader, end int, singleExt bool) int {
	for !r.bad && r.tell()+4 <= end && m.count < maxStreams {
		cid := r.read8()
		sid := r.read8()
		esLen := int(r.read16())
		if r.tell()+esLen > end {
			return invalid
		}
		s := m.fetch(sid)
		if s == nil {
			continue
		}
		s.codecID, s.sid, s.pid = cid, sid, uint16(sid)
		off := r.tell()
		if sid == sidExtend && !singleExt {
			if esLen < 3 {
				return invalid
			}
			r.skip(3)
		}
		for !r.bad && r.tell() < off+esLen {
			readDescriptor(r)
		}
		must(r.tell() == off+esLen)
		r.seek(off + esLen)
	}
	return parseOK
}
