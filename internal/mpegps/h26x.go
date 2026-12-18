package mpegps

// 本文件里的函数在 H.264/H.265/H.266 的码流里找起始码、判断一帧的边界和推断编码类型，
// 行为与官方版使用的 libmpeg 一致（包括只认 00 00 01 起始码、前导零最多算 3 个）。

// findNalu 在 p 里找下一个起始码（00 00 01），返回起始码的字节数和 NAL 头所在的下标
// （最多 4：00 00 00 01）。起始码后面至少要有 2 个字节才算找到；找不到返回 -1。
// 这样设计是为了和官方一致：只剩 1 个字节的 NAL 不会被认出来。
func findNalu(p []byte) (leading, idx int) {
	zeros := 0
	for i := 0; i+2 < len(p); i++ {
		if p[i] == 0x01 && zeros >= 2 {
			return min(zeros, 3) + 1, i + 1
		}
		if p[i] != 0 {
			zeros = 0
		} else {
			zeros++
		}
	}
	return 0, -1
}

// h264IsNewAccessUnit 判断这个 NAL 是不是一个新接入单元（新的一帧）的开头。
func h264IsNewAccessUnit(nalu []byte) bool {
	if len(nalu) < 2 {
		return false
	}
	t := nalu[0] & 0x1F
	switch {
	case t == 9 || t == 7 || t == 8 || t == 6 || (t >= 14 && t <= 18):
		return true
	case t == 1 || t == 2 || t == 5:
		return nalu[1]&0x80 != 0 // first_mb_in_slice 为 0 的 slice 才是新帧
	}
	return false
}

// h265IsNewAccessUnit 判断 H.265 的 NAL 是不是新接入单元的开头。
func h265IsNewAccessUnit(nalu []byte) bool {
	if len(nalu) < 3 {
		return false
	}
	t := (nalu[0] >> 1) & 0x3F
	layer := (nalu[0]&0x01)<<5 | (nalu[1]>>3)&0x1F
	if t == 32 || t == 33 || t == 34 ||
		(layer == 0 && (t == 35 || t == 39 || (t >= 41 && t <= 44) || (t >= 48 && t <= 55))) {
		return true
	}
	if t < 32 {
		return nalu[2]&0x80 != 0
	}
	return false
}

// h266IsNewAccessUnit 判断 H.266 的 NAL 是不是新接入单元的开头。
func h266IsNewAccessUnit(nalu []byte) bool {
	if len(nalu) < 3 {
		return false
	}
	t := (nalu[1] >> 3) & 0x1F
	layer := nalu[0] & 0x3F
	if t == 20 || t == 12 || t == 13 || t == 14 || t == 15 || t == 16 ||
		(layer == 0 && (t == 17 || t == 19 || t == 23 || t == 26 || (t >= 28 && t <= 29))) {
		return true
	}
	if t < 12 {
		return nalu[2]&0x80 != 0
	}
	return false
}

// nalKind 描述三种视频编码在“找新接入单元”时的差异：怎么取 NAL 类型、
// 怎么判断新帧、哪些类型算视频编码层、哪些算关键帧。
type nalKind struct {
	nalType    func(p []byte, n int) byte
	isNewAU    func(nalu []byte) bool
	isVCL      func(t byte) bool
	isIDR      func(t byte) bool
	minNaluIdx int // 起始码后的 NAL 头下标必须不小于它（H.266 要求至少 1）
}

var (
	kindH264 = nalKind{
		nalType: func(p []byte, n int) byte { return p[n] & 0x1F },
		isNewAU: h264IsNewAccessUnit,
		isVCL:   func(t byte) bool { return t > 0 && t < 6 },
		isIDR:   func(t byte) bool { return t == 5 },
	}
	kindH265 = nalKind{
		nalType: func(p []byte, n int) byte { return (p[n] >> 1) & 0x3F },
		isNewAU: h265IsNewAccessUnit,
		isVCL:   func(t byte) bool { return t < 32 },
		isIDR:   func(t byte) bool { return t >= 16 && t <= 23 },
	}
	kindH266 = nalKind{
		nalType:    func(p []byte, n int) byte { return (p[n+1] >> 3) & 0x1F },
		isNewAU:    h266IsNewAccessUnit,
		isVCL:      func(t byte) bool { return t < 12 },
		isIDR:      func(t byte) bool { return t >= 7 && t <= 11 },
		minNaluIdx: 1,
	}
)

// findNewAccessUnit 在 data 里找下一个新接入单元的起始码位置并返回，找不到返回 -1。
// 走过的 VCL NAL 会更新 *vcl（关键帧或普通帧）；如果在视频数据里撞上 00 00 01 BA
// （pack 起始码），把 *vcl 置为“损坏”并返回该起始码的位置。
func findNewAccessUnit(k *nalKind, data []byte, vcl *int) int {
	off := 0
	for off < len(data) {
		leading, n := findNalu(data[off:])
		if n < k.minNaluIdx {
			return -1
		}
		t := k.nalType(data[off:], n)
		switch {
		case *vcl > 0 && k.isNewAU(data[off+n:]):
			return off + n - leading
		case k.isVCL(t):
			if k.isIDR(t) {
				*vcl = vclIDR
			} else {
				*vcl = vclP
			}
		case data[off+n] == sidPack:
			*vcl = vclCorrupt
			return off + n - min(leading, 3)
		}
		off += n
	}
	return -1
}

// verifyCodec 按码流里前 10 个 NAL 的类型推断编码：
// 1=H.264（有 SPS、PPS、IDR），2=H.265（有 VPS、SPS、PPS），3=H.266，4=MPEG-4；不确定返回 0, false。
// 用于 PSM 缺失或把视频标成保留类型的设备。
func verifyCodec(data []byte) (int, bool) {
	var types [5][10]byte
	count := 0
	for off := 0; off < len(data) && count < 10; {
		_, n := findNalu(data[off:])
		if n < 0 || off+n+1 > len(data) {
			break
		}
		types[0][count] = data[off+n] & 0x1F
		types[1][count] = (data[off+n] >> 1) & 0x3F
		types[2][count] = (data[off+n+1] >> 3) & 0x1F
		types[3][count] = data[off+n]
		types[4][count] = data[off+n+1]
		count++
		off += n
	}
	h264 := uint32(0x01A0)
	h265 := uint64(0x700000000)
	h266 := uint32(0xC000)
	for i := range count {
		h264 &^= 1 << types[0][i]
		h265 &^= 1 << types[1][i]
		h266 &^= 1 << types[2][i]
	}
	switch {
	case h264 == 0 && h265 != 0 && h266 != 0:
		return 1, true
	case h265 == 0 && h264 != 0 && h266 != 0:
		return 2, true
	case h266 == 0 && h264 != 0 && h265 != 0:
		return 3, true
	case count > 0 && types[3][0] == 0xB0 && types[4][0]&0x30 == 0:
		return 4, true
	}
	return 0, false
}
