package media

// maxParameterSetSize 是 SPS、VPS 允许的最大字节数（1 MiB），超过直接判为无效，和官方一致。
const maxParameterSetSize = 1024 * 1024

// maxExpGolombZeros 是指数哥伦布编码允许的前导零个数上限；读到第 32 个前导零就判为溢出，
// 因为读取结果只有 32 位，和官方一致。
const maxExpGolombZeros = 32

// rbspFromNALU 去掉字节流里的防竞争字节：把 00 00 03 还原成 00 00。
// 只在后面还有至少 3 个字节时才识别，这点和官方一致（结尾的 00 00 03 保持原样）。
func rbspFromNALU(data []byte) []byte {
	out := make([]byte, 0, len(data))
	for i := 0; i < len(data); {
		if i+2 < len(data) && data[i] == 0 && data[i+1] == 0 && data[i+2] == 3 {
			out = append(out, 0, 0)
			i += 3
			continue
		}
		out = append(out, data[i])
		i++
	}
	return out
}

// bitReader 按位读取 RBSP。官方用异常中断解析，这里用「失败标志」代替：
// 一旦越界，failed 置位，之后所有读取都返回 0，解析函数在收尾处统一检查 failed。
type bitReader struct {
	buf    []byte
	pos    int
	failed bool
}

// newBitReader 创建读取器。
func newBitReader(buf []byte) *bitReader {
	return &bitReader{buf: buf}
}

// eof 判断是否已经读到末尾。
func (b *bitReader) eof() bool {
	return b.pos >= len(b.buf)*8
}

// bitsLeft 返回剩余位数。
func (b *bitReader) bitsLeft() int {
	return len(b.buf)*8 - b.pos
}

// readBits 读 n 位（0 到 32），越界时置失败标志并返回 0。
func (b *bitReader) readBits(n int) uint32 {
	if b.failed {
		return 0
	}
	if n < 0 || n > 32 || n > b.bitsLeft() {
		b.failed = true
		return 0
	}
	var v uint32
	for range n {
		v = v<<1 | uint32(b.buf[b.pos/8]>>(7-b.pos%8))&1
		b.pos++
	}
	return v
}

// skipBits 跳过 n 位，越界时置失败标志。
func (b *bitReader) skipBits(n int) {
	if b.failed {
		return
	}
	if n < 0 || n > b.bitsLeft() {
		b.failed = true
		return
	}
	b.pos += n
}

// readUE 读无符号指数哥伦布编码。前导零达到 32 个，或者还没读到停止位就到了末尾，都算失败。
func (b *bitReader) readUE() uint32 {
	zeros := 0
	for {
		if b.failed || b.eof() {
			b.failed = true
			return 0
		}
		if b.readBits(1) != 0 {
			break
		}
		zeros++
		if zeros >= maxExpGolombZeros {
			b.failed = true
			return 0
		}
	}
	if zeros == 0 {
		return 0
	}
	// 用 uint32 回绕运算，和官方的 (1u << zeros) - 1 + read_bits(zeros) 逐位一致。
	return uint32(1)<<zeros - 1 + b.readBits(zeros)
}

// readSE 读有符号指数哥伦布编码，映射规则和官方 read_se 一致（包括 uint32 回绕）。
func (b *bitReader) readSE() int32 {
	v := b.readUE()
	if v&1 != 0 {
		return int32((v + 1) >> 1)
	}
	return -int32(v >> 1)
}

// VideoInfo 是从参数集解析出来的视频参数。
type VideoInfo struct {
	Width  int
	Height int
	// FPS 是 float32，和官方的 float 一致；没有时序信息时为 0。
	FPS float32
}
