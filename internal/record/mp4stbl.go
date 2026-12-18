package record

import "math"

// run 是一段连续相同取值的样本：count 个样本，值都是 value（时间增量或合成时间偏移）。
type run struct {
	count uint32
	value uint32
}

// chunk 是 mdat 里同一条轨道连续存放的一段样本：从第 first 个样本起共 count 个，文件位置 offset。
type chunk struct {
	first  int
	count  uint32
	offset uint64
}

// writeStbl 写样本表：stsd、stts、stss（仅视频）、ctts（有偏移时）、stsc、stsz、stco 或 co64。
// 顺序和官方一致。
func writeStbl(b *boxBuf, t *mp4Track) {
	start := b.begin("stbl")
	stsd := b.beginFull("stsd", 0, 0)
	b.u32(1)
	if t.info.video {
		writeVideoEntry(b, t)
	} else {
		writeAudioEntry(b, t)
	}
	b.end(stsd)
	writeRuns(b, "stts", 0, timeRuns(t.samples))
	if t.info.video && t.cfg.Width > 0 && t.cfg.Height > 0 {
		writeStss(b, t.samples)
	}
	if ctts, v1 := compositionRuns(t.samples); len(ctts) > 1 || (len(ctts) == 1 && ctts[0].value != 0) {
		version := uint8(0)
		if v1 {
			version = 1
		}
		writeRuns(b, "ctts", version, ctts)
	}
	chunks := sampleChunks(t.samples)
	writeStsc(b, chunks)
	writeStsz(b, t.samples)
	writeStco(b, t, chunks)
	b.end(start)
}

// writeRuns 写 stts、ctts 这类“个数 + 取值”的表。
func writeRuns(b *boxBuf, typ string, version uint8, runs []run) {
	start := b.beginFull(typ, version, 0)
	b.u32(uint32(len(runs)))
	for _, r := range runs {
		b.u32(r.count)
		b.u32(r.value)
	}
	b.end(start)
}

// timeRuns 把样本的 dts 变成“个数 + 时间增量”表。增量是到下一个样本的 dts 差，
// 差为 0 或负数时记 1；最后一个样本沿用前一段的增量（合并进前一段），和官方一致。
func timeRuns(s []sample) []run {
	var runs []run
	for i := range s {
		delta := uint32(1)
		if i+1 < len(s) && s[i+1].dts > s[i].dts {
			delta = uint32(s[i+1].dts - s[i].dts)
		}
		if n := len(runs); n > 0 && (delta == runs[n-1].value || i+1 == len(s)) {
			runs[n-1].count++
			continue
		}
		runs = append(runs, run{1, delta})
	}
	return runs
}

// compositionRuns 把每个样本的 pts-dts 变成“个数 + 偏移”表。只要有一个偏移是负数就返回 true，
// 这时 ctts 要写成版本 1（官方的规则）。
func compositionRuns(s []sample) (runs []run, negative bool) {
	for i := range s {
		off := uint32(s[i].pts - s[i].dts)
		if n := len(runs); i > 0 && off == runs[n-1].value {
			runs[n-1].count++
			continue
		}
		if s[i].pts < s[i].dts {
			negative = true
		}
		runs = append(runs, run{1, off})
	}
	return runs, negative
}

// writeStss 写同步样本表：所有关键帧的序号（从 1 开始）。
func writeStss(b *boxBuf, s []sample) {
	start := b.beginFull("stss", 0, 0)
	countAt := len(b.b)
	b.u32(0)
	var n uint32
	for i, smp := range s {
		if smp.key {
			n++
			b.u32(uint32(i + 1))
		}
	}
	b.patch32(countAt, n)
	b.end(start)
}

// sampleChunks 把紧挨着存放的样本归成块：下一个样本的文件位置正好接在上一个后面就属于同一块。
func sampleChunks(s []sample) []chunk {
	var chunks []chunk
	var next uint64
	for i, smp := range s {
		if n := len(chunks); n > 0 && smp.offset == next {
			chunks[n-1].count++
		} else {
			chunks = append(chunks, chunk{first: i, count: 1, offset: smp.offset})
		}
		next = smp.offset + uint64(smp.size)
	}
	return chunks
}

// writeStsc 写“样本到块”表：块里的样本数和上一条相同的块不再重复写。
func writeStsc(b *boxBuf, chunks []chunk) {
	start := b.beginFull("stsc", 0, 0)
	countAt := len(b.b)
	b.u32(0)
	var entries, last uint32
	for i, c := range chunks {
		if i > 0 && c.count == last {
			continue
		}
		entries++
		last = c.count
		b.u32(uint32(i + 1))
		b.u32(c.count)
		b.u32(1) // sample_description_index
	}
	b.patch32(countAt, entries)
	b.end(start)
}

// writeStsz 写样本大小表：所有样本一样大时只写一个公共大小，否则逐个写。
func writeStsz(b *boxBuf, s []sample) {
	start := b.beginFull("stsz", 0, 0)
	same := true
	for i := 1; i < len(s); i++ {
		if s[i].size != s[i-1].size {
			same = false
			break
		}
	}
	if len(s) == 0 {
		b.u32(0)
		b.u32(0)
	} else if same {
		b.u32(s[0].size)
		b.u32(uint32(len(s)))
	} else {
		b.u32(0)
		b.u32(uint32(len(s)))
		for _, smp := range s {
			b.u32(smp.size)
		}
	}
	b.end(start)
}

// writeStco 写块偏移表：最后一个样本的位置（加上 faststart 的后移量）超过 4GB 时改用 64 位的 co64。
func writeStco(b *boxBuf, t *mp4Track, chunks []chunk) {
	wide := len(t.samples) > 0 && t.samples[len(t.samples)-1].offset+t.shift > math.MaxUint32
	typ := "stco"
	if wide {
		typ = "co64"
	}
	start := b.beginFull(typ, 0, 0)
	b.u32(uint32(len(chunks)))
	for _, c := range chunks {
		if wide {
			b.u64(c.offset + t.shift)
		} else {
			b.u32(uint32(c.offset + t.shift))
		}
	}
	b.end(start)
}
