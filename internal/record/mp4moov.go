package record

import (
	"math"
)

// moov 里用到的固定值。
const (
	// 下面这几个是定长盒子的字节数，直接写在盒子头里。
	mvhdBoxSize = 108
	tkhdBoxSize = 92
	mdhdBoxSize = 32
	vmhdBoxSize = 20
	smhdBoxSize = 16
	drefBoxSize = 28
	// matrixOne、matrixLast 是 mvhd、tkhd 里单位变换矩阵的两种非零取值。
	matrixOne  = 0x00010000
	matrixLast = 0x40000000
	// audioVolume 是音频轨的音量 1.0（8.8 定点数）。
	audioVolume = 0x0100
)

// movie 是 moov 盒子用到的公共信息：创建时间和全部轨道。MP4 与 fMP4 写入器共用它来写 mvhd 和 trak。
type movie struct {
	created uint32
	tracks  []*mp4Track
}

// buildMoov 生成 moov 盒子：mvhd 加每条有样本的轨道（没有样本的轨道不写）。
func (w *MP4Writer) buildMoov() []byte {
	var b boxBuf
	start := b.begin("moov")
	w.writeMvhd(&b)
	for _, t := range w.tracks {
		if len(t.samples) > 0 {
			w.writeTrak(&b, t)
		}
	}
	b.end(start)
	return b.b
}

// writeMvhd 写电影头：时间刻度 1000，时长取各轨道最大值。
func (w *movie) writeMvhd(b *boxBuf) {
	var duration uint64
	for _, t := range w.tracks {
		duration = max(duration, t.mdhdDuration)
	}
	b.u32(mvhdBoxSize)
	b.str("mvhd")
	b.u32(0)
	b.u32(w.created)
	b.u32(w.created)
	b.u32(movieTimescale)
	b.u32(uint32(duration))
	b.u32(0x00010000) // 播放速率 1.0
	b.u16(0x0100)     // 音量 1.0
	b.zero(10)
	writeMatrix(b)
	b.zero(24)
	b.u32(uint32(len(w.tracks) + 1)) // next_track_ID
}

// writeMatrix 写单位变换矩阵。
func writeMatrix(b *boxBuf) {
	for _, v := range [9]uint32{matrixOne, 0, 0, 0, matrixOne, 0, 0, 0, matrixLast} {
		b.u32(v)
	}
}

// writeTrak 写一条轨道：tkhd、edts、mdia。
func (w *movie) writeTrak(b *boxBuf, t *mp4Track) {
	start := b.begin("trak")
	w.writeTkhd(b, t)
	if len(t.samples) > 0 { // fMP4 的 moov 里轨道没有样本，也就没有编辑列表
		w.writeEdts(b, t)
	}
	w.writeMdia(b, t)
	b.end(start)
}

// writeTkhd 写轨道头；视频的宽高是 16.16 定点数，音频带音量。
func (w *movie) writeTkhd(b *boxBuf, t *mp4Track) {
	b.u32(tkhdBoxSize)
	b.str("tkhd")
	b.u8(0)
	b.u24(tkhdFlagsEnabled)
	b.u32(w.created)
	b.u32(w.created)
	b.u32(t.id)
	b.u32(0)
	b.u32(uint32(t.mdhdDuration))
	b.zero(8)
	b.u16(0) // layer
	b.u16(0) // alternate_group
	var width, height, volume uint32
	if t.info.video {
		width, height = uint32(t.cfg.Width)<<16, uint32(t.cfg.Height)<<16
	} else {
		volume = audioVolume
	}
	b.u16(uint16(volume))
	b.u16(0)
	writeMatrix(b)
	b.u32(width)
	b.u32(height)
}

// writeEdts 写编辑列表：第一个样本的 pts 大于 0 时，先放一段等长的空编辑，让轨道从这个时刻才开始播放。
func (w *movie) writeEdts(b *boxBuf, t *mp4Track) {
	first := t.samples[0]
	start := b.begin("edts")
	duration := t.mdhdDuration
	delay := first.pts
	version := uint8(0)
	if duration > math.MaxUint32 || delay > math.MaxUint32 {
		version = 1
	}
	mediaTime := max(first.pts-first.dts, 0)
	entries := uint32(1)
	if delay > 0 {
		entries = 2
	}
	elst := b.beginFull("elst", version, 0)
	b.u32(entries)
	if delay > 0 {
		writeElstEntry(b, version, uint64(delay), math.MaxUint64)
	}
	writeElstEntry(b, version, duration, uint64(mediaTime))
	b.end(elst)
	b.end(start)
}

// writeElstEntry 写一条编辑：片段时长、媒体起点（空编辑是 -1）、速率 1.0。版本 1 用 64 位字段。
func writeElstEntry(b *boxBuf, version uint8, duration, mediaTime uint64) {
	if version == 1 {
		b.u64(duration)
		b.u64(mediaTime)
	} else {
		b.u32(uint32(duration))
		b.u32(uint32(mediaTime))
	}
	b.u16(1)
	b.u16(0)
}

// writeMdia 写媒体盒子：mdhd、hdlr、minf。
func (w *movie) writeMdia(b *boxBuf, t *mp4Track) {
	start := b.begin("mdia")
	b.u32(mdhdBoxSize)
	b.str("mdhd")
	b.u32(0)
	b.u32(w.created)
	b.u32(w.created)
	b.u32(movieTimescale)
	b.u32(uint32(t.mdhdDuration))
	b.u16(mdhdLanguage)
	b.u16(0)
	writeHdlr(b, t)
	w.writeMinf(b, t)
	b.end(start)
}

// writeHdlr 写处理器类型：视频是 vide，音频是 soun，名字以 0 结尾。
func writeHdlr(b *boxBuf, t *mp4Track) {
	handler, name := "soun", "SoundHandler"
	if t.info.video {
		handler, name = "vide", "VideoHandler"
	}
	b.u32(uint32(33 + len(name)))
	b.str("hdlr")
	b.u32(0)
	b.u32(0)
	b.str(handler)
	b.zero(12)
	b.str(name)
	b.u8(0)
}

// writeMinf 写媒体信息：vmhd 或 smhd、dinf、stbl。
func (w *movie) writeMinf(b *boxBuf, t *mp4Track) {
	start := b.begin("minf")
	if t.info.video {
		b.u32(vmhdBoxSize)
		b.str("vmhd")
		b.u32(1)
		b.u64(0)
	} else {
		b.u32(smhdBoxSize)
		b.str("smhd")
		b.zero(8)
	}
	dinf := b.begin("dinf")
	b.u32(drefBoxSize)
	b.str("dref")
	b.u32(0)
	b.u32(1)
	b.u32(12)
	b.str("url ")
	b.u32(1)
	b.end(dinf)
	writeStbl(b, t)
	b.end(start)
}
