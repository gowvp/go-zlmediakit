package rtp

// nalFragments 只保存拥有独立生命周期的Packet payload；不再反复扩容和复制整个NAL。
type nalFragments struct {
	header    [2]byte
	headerLen int
	size      int
	parts     [][]byte
}

// preview 保留NAL头及首个必要载荷字节，供关键帧与配置判断使用。
func (f *nalFragments) preview() [7]byte {
	p := [7]byte{0, 0, 0, 1}
	n := 4 + copy(p[4:], f.header[:f.headerLen])
	for _, part := range f.parts {
		n += copy(p[n:], part)
		if n == len(p) {
			break
		}
	}
	return p
}

// beginFU 初始化新的FU分片或旧连续组装状态，丢弃上一条未完成NAL。
func (d *videoDepacketizer) beginFU(header [2]byte, headerLen int) {
	if d.shareFragments {
		d.buf = nil
		d.fragments = &nalFragments{header: header, headerLen: headerLen, size: headerLen}
		return
	}
	d.buf = append(append(d.buf[:0], annexBPrefix...), header[:headerLen]...)
}

// clearFU 在分片缺口处清除未完成NAL，防止后续分片混入。
func (d *videoDepacketizer) clearFU() {
	d.fragments = nil
	d.buf = d.buf[:0]
}

// appendFU 保留不可变RTP载荷片段；碎小片段或大NAL沿用连续组装。
func (d *videoDepacketizer) appendFU(data []byte) {
	f := d.fragments
	if f == nil {
		d.buf = append(d.buf, data...)
		return
	}
	// 片段过碎或特别大的NAL沿用原连续组装，不限制合法报文大小。
	if len(data) < 32 || f.size+len(data) > 8*1024*1024 {
		d.buf = make([]byte, 0, 4+f.size+len(data))
		d.buf = append(d.buf, annexBPrefix...)
		d.buf = append(d.buf, f.header[:f.headerLen]...)
		for _, p := range f.parts {
			d.buf = append(d.buf, p...)
		}
		d.fragments = nil
		d.buf = append(d.buf, data...)
		return
	}
	f.parts = append(f.parts, data[:len(data):len(data)])
	f.size += len(data)
}
