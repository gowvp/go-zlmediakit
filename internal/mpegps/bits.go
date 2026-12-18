package mpegps

// assertFailure 是上游 assert 失败的标记：官方版把 assert 变成异常，
// 解复用器遇到后丢弃当前这一块输入，内部状态保持异常发生时的样子。
type assertFailure struct{}

// must 等价于上游的 assert：条件不成立时中止当前这一次 Input。
func must(ok bool) {
	if !ok {
		panic(assertFailure{})
	}
}

// reader 把“暂存缓冲 + 新数据”两段当作一段连续数据读取，
// 读越界后错误标志一直保留，与上游 mpeg_bits_t 一致。
type reader struct {
	seg   [2][]byte
	total int
	off   int
	bad   bool
}

// newReader 用两段数据创建读取器。
func newReader(a, b []byte) *reader {
	return &reader{seg: [2][]byte{a, b}, total: len(a) + len(b)}
}

// length 返回总长度。
func (r *reader) length() int { return r.total }

// tell 返回当前偏移。
func (r *reader) tell() int { return r.off }

// seek 跳到绝对偏移，超出总长度时置错误标志。
func (r *reader) seek(n int) {
	r.off = n
	if n > r.total {
		r.bad = true
	}
}

// skip 向后跳 n 字节，超出总长度时置错误标志。
func (r *reader) skip(n int) {
	r.off += n
	if r.off > r.total {
		r.bad = true
	}
}

// read8 读一个字节；已出错或没有数据时置错误标志并返回 0。
func (r *reader) read8() byte {
	if !r.bad {
		at := r.off
		for _, s := range r.seg {
			if at < len(s) {
				r.off++
				return s[at]
			}
			at -= len(s)
		}
	}
	r.bad = true
	return 0
}

// read16 读大端 16 位。
func (r *reader) read16() uint16 {
	v := uint16(r.read8()) << 8
	return v | uint16(r.read8())
}

// read32 读大端 32 位。
func (r *reader) read32() uint32 {
	v := uint32(r.read16()) << 16
	return v | uint32(r.read16())
}

// read64 读大端 64 位。
func (r *reader) read64() uint64 {
	v := uint64(r.read32()) << 32
	return v | uint64(r.read32())
}

// tryRead 预读 n 个字节（最多 8 个）但不移动位置；数据不够或已出错时返回 0。
func (r *reader) tryRead(n int) uint64 {
	if r.bad || r.off+n > r.total {
		return 0
	}
	start := r.off
	var v uint64
	for i := 0; i < n && i < 8; i++ {
		v = v<<8 | uint64(r.read8())
	}
	r.seek(start)
	return v
}

// read15 读 PS 里“15 位数据 + 1 位标记”的两字节。
func (r *reader) read15() uint16 {
	v := uint16(r.read8()) << 7
	return v | uint16(r.read8()>>1)&0x7F
}

// read30 读两组 15 位。
func (r *reader) read30() uint32 {
	v := uint32(r.read15()) << 15
	return v | uint32(r.read15())
}

// read45 读三组 15 位。
func (r *reader) read45() uint64 {
	v := uint64(r.read15()) << 30
	v |= uint64(r.read15()) << 15
	return v | uint64(r.read15())
}
