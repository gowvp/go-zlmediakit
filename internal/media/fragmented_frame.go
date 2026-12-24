package media

import "sync"

// fragmentedNAL 保存RTP不可变片段；读者需要连续NAL时只合并一次，随后释放片段引用。
// Preview和size不参与可变缓存，因此类型判断及统计不触发物化。
type fragmentedNAL struct {
	once      sync.Once
	header    [2]byte
	headerLen int
	size      int
	preview   [3]byte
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
	return Frame{Codec: codec, PTS: pts, Prefix: 4, fragmented: n}
}

// annexB 只在下游真正需要时合并不可变RTP片段，并释放原分片引用。
func (n *fragmentedNAL) annexB() []byte {
	n.once.Do(func() {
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

// Size 返回完整帧字节长度，不触发分片NAL物化。
func (f Frame) Size() int {
	if f.fragmented != nil {
		return 4 + f.fragmented.size
	}
	return len(f.Data)
}
