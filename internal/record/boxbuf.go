// Package record 实现录制和切片用的 MP4、fMP4 封装：把媒体帧写成和官方 ZLMediaKit 一致的文件和切片。
// 盒子的排列、字段取值和时间戳折算都对照官方版实际录出的文件，由 conformance 的金样保证。
package record

import (
	"encoding/binary"
)

// boxBuf 是写盒子用的字节缓冲：先写 4 字节占位的大小，写完内容再回填，
// 这样嵌套的盒子不用提前算长度。所有整数都是大端。
type boxBuf struct {
	b []byte
}

// u8 追加一个字节。
func (w *boxBuf) u8(v uint8) { w.b = append(w.b, v) }

// u16 追加 2 字节大端整数。
func (w *boxBuf) u16(v uint16) { w.b = binary.BigEndian.AppendUint16(w.b, v) }

// u24 追加 3 字节大端整数。
func (w *boxBuf) u24(v uint32) { w.b = append(w.b, byte(v>>16), byte(v>>8), byte(v)) }

// u32 追加 4 字节大端整数。
func (w *boxBuf) u32(v uint32) { w.b = binary.BigEndian.AppendUint32(w.b, v) }

// u64 追加 8 字节大端整数。
func (w *boxBuf) u64(v uint64) { w.b = binary.BigEndian.AppendUint64(w.b, v) }

// str 追加原样的字符串字节（盒子类型、品牌码等）。
func (w *boxBuf) str(s string) { w.b = append(w.b, s...) }

// raw 追加原样的字节。
func (w *boxBuf) raw(p []byte) { w.b = append(w.b, p...) }

// zero 追加 n 个 0 字节。
func (w *boxBuf) zero(n int) {
	for range n {
		w.b = append(w.b, 0)
	}
}

// begin 开始一个盒子：写占位的大小和类型，返回盒子起点，写完内容后交给 end 回填大小。
func (w *boxBuf) begin(typ string) int {
	start := len(w.b)
	w.u32(0)
	w.str(typ)
	return start
}

// beginFull 开始一个带版本和标志位的盒子（FullBox）。
func (w *boxBuf) beginFull(typ string, version uint8, flags uint32) int {
	start := w.begin(typ)
	w.u8(version)
	w.u24(flags)
	return start
}

// end 把 begin 返回的起点处的大小回填成盒子当前的总长度。
func (w *boxBuf) end(start int) {
	binary.BigEndian.PutUint32(w.b[start:], uint32(len(w.b)-start))
}

// patch32 把已写位置 at 处的 4 个字节改成 v，用来回填条目个数。
func (w *boxBuf) patch32(at int, v uint32) {
	binary.BigEndian.PutUint32(w.b[at:], v)
}
