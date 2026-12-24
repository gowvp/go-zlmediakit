package media

import "sync"

// minCompactFillerSize 是重复填充的空间收益阈值，而非NAL或GOP大小上限。
const minCompactFillerSize = 256

// fragmentedNAL 保存RTP不可变片段；读者需要连续NAL时只合并一次，随后释放片段引用。
// Preview和size不参与可变缓存，因此类型判断及统计不触发物化。
type fragmentedNAL struct {
	once      sync.Once
	header    [2]byte
	headerLen int
	size      int
	preview   [3]byte
	fillerRun bool // H264 type12，已验证为连续0xff及尾0x80，可无损恢复
	parts     [][]byte
	data      []byte
}

// NewFragmentedNAL 仅接收已转移、不再修改的RTP载荷片段。size包括NAL头，不包括Annex-B首码。
func NewFragmentedNAL(codec CodecID, pts uint64, header [2]byte, headerLen int, parts [][]byte, size int) Frame {
	n := &fragmentedNAL{header: header, headerLen: headerLen, size: size, parts: parts}
	pos := copy(n.preview[:], header[:headerLen])
	for _, p := range parts {
		pos += copy(n.preview[pos:], p)
		if pos == len(n.preview) {
			break
		}
	}
	if codec == CodecH264 && headerLen == 1 && header[0] == h264NALFiller &&
		size >= minCompactFillerSize && isH264FillerRun(parts, size-1) {
		n.fillerRun = true
		n.parts = nil
	}
	return Frame{Codec: codec, PTS: pts, Prefix: 4, fragmented: n}
}

// annexB 只在下游真正需要时合并不可变RTP片段，并释放原分片引用。
func (n *fragmentedNAL) annexB() []byte {
	n.once.Do(func() {
		if n.fillerRun {
			data := make([]byte, 4+n.size)
			copy(data, annexBStartCode)
			data[4] = n.header[0]
			for i := 5; i < len(data)-1; i++ {
				data[i] = 0xff
			}
			data[len(data)-1] = 0x80
			n.data = data
			return
		}
		data := make([]byte, 0, 4+n.size)
		data = append(data, annexBStartCode...)
		data = append(data, n.header[:n.headerLen]...)
		for _, p := range n.parts {
			data = append(data, p...)
		}
		n.data = data
		n.parts = nil
	})
	return n.data
}

// isH264FillerRun 仅识别标准filler_data_rbsp：任意数量0xff加一个0x80尾字节。
// 非标准内容（包括额外零字节）、不完整或大小不符均沿用原存储。
func isH264FillerRun(parts [][]byte, size int) bool {
	if size < 1 {
		return false
	}
	pos := 0
	for _, part := range parts {
		for _, b := range part {
			pos++
			if pos == size {
				if b != 0x80 {
					return false
				}
			} else if pos > size || b != 0xff {
				return false
			}
		}
	}
	return pos == size
}

// CompactH264Filler 从已拥有的连续单NAL识别长标准填充。
// 返回的帧不再引用原始存储，按需恢复完整内容。
func CompactH264Filler(pts uint64, nal []byte) (Frame, bool) {
	if len(nal) < minCompactFillerSize || nal[0] != h264NALFiller {
		return Frame{}, false
	}
	parts := [][]byte{nal[1:]}
	if !isH264FillerRun(parts, len(nal)-1) {
		return Frame{}, false
	}
	return Frame{Codec: CodecH264, PTS: pts, Prefix: 4, fragmented: &fragmentedNAL{header: [2]byte{nal[0]}, headerLen: 1, size: len(nal), preview: [3]byte{nal[0], 0xff, 0xff}, fillerRun: true}}, true
}

// Size 返回完整帧字节长度，不触发分片NAL物化。
func (f Frame) Size() int {
	if f.fragmented != nil {
		return 4 + f.fragmented.size
	}
	return len(f.Data)
}
