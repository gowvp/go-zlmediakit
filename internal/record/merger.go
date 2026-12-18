package record

import (
	"encoding/binary"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// maxMergeCache 是帧合并缓存最多容纳的帧数，超过就强制输出，防止内存无限增长（官方 kMaxFrameCacheSize）。
const maxMergeCache = 100

// mergedFrame 是合并后的一帧：NAL 长度前缀格式的数据，时间戳取缓存里最后一个 NAL 的，key 表示含关键帧。
type mergedFrame struct {
	dts, pts uint64
	data     []byte
	key      bool
}

// nalMerger 把视频的多个 NAL（SPS、PPS、SEI、IDR 切片……）合成 MP4 里的一个样本：
// 时间戳相同的 NAL 放一起，每个 NAL 前面加 4 字节长度。遇到新的可解码帧、配置帧或时间戳变化就输出前面缓存的内容。
// 规则对应官方 FrameMerger 的 mp4_nal_size 模式。
type nalMerger struct {
	cache      []media.Frame
	haveDecode bool
}

// input 放入一帧，返回因它到来而需要输出的上一个样本（没有则返回 nil）。
// 调用方不能在 input 返回后修改 f.Data，缓存里直接引用它。
func (m *nalMerger) input(f media.Frame) *mergedFrame {
	var out *mergedFrame
	if m.willFlush(&f) {
		out = m.flush()
	}
	if f.Decodable() {
		m.haveDecode = true
	}
	m.cache = append(m.cache, f)
	return out
}

// willFlush 判断收到新帧 f 之前是否要先输出缓存：缓存里没有能解码的帧时只在过长时输出；
// 否则时间戳变了、f 是新的可解码帧或配置帧都要输出。
func (m *nalMerger) willFlush(f *media.Frame) bool {
	if len(m.cache) == 0 {
		return false
	}
	if !m.haveDecode {
		return len(m.cache) > maxMergeCache
	}
	if m.cache[len(m.cache)-1].DTS != f.DTS || f.Decodable() || f.IsConfig() {
		return true
	}
	return len(m.cache) > maxMergeCache
}

// flush 把缓存合成一个样本并清空缓存；缓存为空返回 nil。
func (m *nalMerger) flush() *mergedFrame {
	if len(m.cache) == 0 {
		return nil
	}
	back := m.cache[len(m.cache)-1]
	out := &mergedFrame{dts: back.DTS, pts: back.PTS}
	for _, f := range m.cache {
		payload := f.Payload()
		out.data = binary.BigEndian.AppendUint32(out.data, uint32(len(payload)))
		out.data = append(out.data, payload...)
		out.key = out.key || f.IsKey()
	}
	m.cache = m.cache[:0]
	m.haveDecode = false
	return out
}
