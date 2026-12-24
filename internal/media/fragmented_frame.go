package media

import (
	"slices"
	"sync"
)

// minCompactFillerSize 是重复填充的空间收益阈值，而非NAL或GOP大小上限。
const minCompactFillerSize = 256

// fragmentedNAL 保存RTP不可变片段；读者需要连续NAL时只合并一次，随后释放片段引用。
// Preview和size不参与可变缓存，因此类型判断及统计不触发物化。
type fragmentedNAL struct {
	once       sync.Once
	mu         sync.Mutex // 防止直接写入片段时并发物化释放引用。
	header     [2]byte
	headerLen  int
	size       int
	payloadLen int // 实际字节数，保留声明长度异常时原有写入行为。
	preview    [3]byte
	fillerRun  bool // H264 type12，已验证为连续0xff及尾0x80，可无损恢复
	parts      [][]byte
	data       []byte
}

// NewFragmentedNAL 仅接收已转移、不再修改的RTP载荷片段。size包括NAL头，不包括Annex-B首码。
func NewFragmentedNAL(codec CodecID, pts uint64, header [2]byte, headerLen int, parts [][]byte, size int) Frame {
	n := &fragmentedNAL{header: header, headerLen: headerLen, size: size, payloadLen: headerLen, parts: parts}
	for _, p := range parts {
		n.payloadLen += len(p)
	}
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
		n.mu.Lock()
		defer n.mu.Unlock()
		data := make([]byte, 0, 4+n.size)
		data = append(data, annexBStartCode...)
		n.data = n.appendUnmaterialized(data)
		n.parts = nil
	})
	return n.data
}

// appendPayload 将不可变片段或已有连续视图复制到消费者自己的目标缓冲，不生成历史帧第二份连续载荷。
func (n *fragmentedNAL) appendPayload(dst []byte) []byte {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.data != nil {
		return append(dst, n.data[4:]...)
	}
	return n.appendUnmaterialized(dst)
}

// fillerPayloadBlock 是只读的标准填充内容，分段输出时无需为每条视频帧自行分配。
var fillerPayloadBlock = func() [4096]byte {
	var b [4096]byte
	for i := range b {
		b[i] = 0xff
	}
	return b
}()
var fillerPayloadEnd = [1]byte{0x80}

// appendPayloadSpans 追加不可变载荷切片头。物化释放片段列表不会使已借出的载荷失效。
func (n *fragmentedNAL) appendPayloadSpans(dst [][]byte, headerSpace []byte) [][]byte {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.data != nil {
		return append(dst, n.data[4:])
	}
	// 头部拷入消费者的短头区，避免头切片延长整个NAL对象（及其未来AnnexB物化）的生命周期。
	copy(headerSpace, n.header[:n.headerLen])
	dst = append(dst, headerSpace[:n.headerLen])
	if !n.fillerRun {
		return append(dst, n.parts...)
	}
	for remain := n.size - n.headerLen - 1; remain > 0; {
		num := min(remain, len(fillerPayloadBlock))
		dst = append(dst, fillerPayloadBlock[:num])
		remain -= num
	}
	return append(dst, fillerPayloadEnd[:])
}

// appendUnmaterialized 直接恢复分片NAL及无损填充；调用者持有 mu。
func (n *fragmentedNAL) appendUnmaterialized(dst []byte) []byte {
	if n.fillerRun {
		off := len(dst)
		dst = slices.Grow(dst, n.size)
		dst = dst[:off+n.size]
		dst[off] = n.header[0]
		for i := off + 1; i < len(dst)-1; i++ {
			dst[i] = 0xff
		}
		dst[len(dst)-1] = 0x80
		return dst
	}
	dst = append(dst, n.header[:n.headerLen]...)
	for _, p := range n.parts {
		dst = append(dst, p...)
	}
	return dst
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
	return Frame{Codec: CodecH264, PTS: pts, Prefix: 4, fragmented: &fragmentedNAL{header: [2]byte{nal[0]}, headerLen: 1, size: len(nal), payloadLen: len(nal), preview: [3]byte{nal[0], 0xff, 0xff}, fillerRun: true}}, true
}

// Size 返回完整帧字节长度，不触发分片NAL物化。
func (f Frame) Size() int {
	if f.fragmented != nil {
		return 4 + f.fragmented.size
	}
	return len(f.Data)
}
