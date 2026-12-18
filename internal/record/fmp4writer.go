package record

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"time"
)

// fMP4 写入器用到的固定值，都对照官方输出的 fMP4 文件和切片。
const (
	// sidxBoxSize 是 sidx 盒子的固定长度，分片模式下每条轨道一个。
	sidxBoxSize = 52
	// sidxRefSizeAt 是 sidx 盒子里 referenced_size 字段距盒子起点的字节数，写完 moof 和 mdat 才知道大小，要回填。
	sidxRefSizeAt = 40
	// tfdtWideLimit 是 tfdt 的时间超过它就改用 64 位版本。
	tfdtWideLimit = math.MaxInt32
	// mfroBoxSize 是 mfro 盒子长度。
	mfroBoxSize = 16
	// tfraEntrySize 是 tfra 盒子里每个条目的字节数。
	tfraEntrySize = 19
	// trexFlagDependsOnI 表示样本依赖于 I 帧（音频样本和关键帧的标志）。
	trexFlagDependsOnI = 0x02000000
	// trexFlagDependsOnNotI 表示样本依赖于非 I 帧。
	trexFlagDependsOnNotI = 0x01000000
	// trexFlagNoSync 表示样本不是同步样本。
	trexFlagNoSync = 0x00010000
)

// tfhd 与 trun 的标志位。
const (
	tfhdSampleDescIndex = 0x000002
	tfhdDefaultDuration = 0x000008
	tfhdDefaultSize     = 0x000010
	tfhdDefaultFlags    = 0x000020
	tfhdDefaultBaseMoof = 0x020000
	trunDataOffset      = 0x0001
	trunFirstFlags      = 0x0004
	trunDuration        = 0x0100
	trunSize            = 0x0200
	trunCompOffset      = 0x0800
)

// fragTrack 是一条轨道在当前分片里攒着的样本，以及跨分片要记住的时间信息。
type fragTrack struct {
	samples []sample
	data    [][]byte
	// started 表示这条轨道已经写过样本，startDTS 是它第一个样本的 dts，tfdt 以它为零点。
	started  bool
	startDTS int64
	lastDTS  int64
	// lastDuration 是最近一次写入时算出的“和上一个样本的 dts 差”，分片里最后一个样本的时长取它。
	lastDuration int64
}

// fragEntry 是文件模式下 mfra 里记的一个分片入口：这条轨道在该分片的第一个 dts 和 moof 的文件位置。
type fragEntry struct {
	time   uint64
	offset uint64
}

// FMP4Writer 把样本写成 fMP4。样本先攒着，遇到视频关键帧、SaveSegment 或 Close 时作为一个分片输出。
//   - 文件模式（segment 为假）：第一个分片前写 ftyp、free、moov，每个分片是 moof+mdat，Close 时写 mfra。
//   - 分片模式（segment 为真）：用 InitSegment 取初始化段，每个分片前面是 styp、sidx，没有 mfra。
type FMP4Writer struct {
	movie
	out        io.Writer
	segment    bool
	frags      []*fragTrack
	entries    [][]fragEntry
	mdatSize   uint64
	hasMoov    bool
	fragmentID uint32
	pos        uint64
	err        error
}

// ErrWriterClosed 表示写入器已经因为写失败或关闭而不能再用。
var ErrWriterClosed = errors.New("写入器已不可用")

// NewFMP4Writer 创建 fMP4 写入器，输出到 out。segment 为真时是分片模式（用于 HLS-fMP4、http-fmp4）。
func NewFMP4Writer(out io.Writer, segment bool) *FMP4Writer {
	return &FMP4Writer{
		movie:   movie{created: uint32(time.Now().Unix() + macEpochOffset)},
		out:     out,
		segment: segment,
	}
}

// AddTrack 加一条轨道，返回轨道序号。编码不支持返回 ErrUnsupportedCodec。要在写任何样本之前加好。
func (w *FMP4Writer) AddTrack(cfg TrackConfig) (int, error) {
	info, err := codecInfoFor(cfg.Codec, cfg.SampleRate)
	if err != nil {
		return -1, err
	}
	w.tracks = append(w.tracks, &mp4Track{id: uint32(len(w.tracks) + 1), cfg: cfg, info: info})
	w.frags = append(w.frags, &fragTrack{})
	w.entries = append(w.entries, nil)
	return len(w.tracks) - 1, nil
}

// WriteSample 加入一个样本，pts、dts 是毫秒。视频关键帧到来时先把攒着的样本输出成一个分片，
// 这样每个分片都从关键帧开始。
func (w *FMP4Writer) WriteSample(track int, data []byte, pts, dts int64, key bool) error {
	if w.err != nil {
		return w.err
	}
	if track < 0 || track >= len(w.tracks) {
		return fmt.Errorf("轨道 %d 不存在", track)
	}
	if uint64(len(data)) >= math.MaxUint32 {
		return errors.New("样本太大")
	}
	f := w.frags[track]
	f.lastDuration = 0
	if f.started && dts > f.lastDTS {
		f.lastDuration = dts - f.lastDTS
	}
	if key && w.tracks[track].info.video {
		if err := w.flush(); err != nil {
			return err
		}
	}
	if !f.started {
		f.started, f.startDTS = true, dts
	}
	f.samples = append(f.samples, sample{offset: w.mdatSize, size: uint32(len(data)), pts: pts, dts: dts, key: key})
	f.data = append(f.data, append([]byte(nil), data...))
	f.lastDTS = dts
	w.mdatSize += uint64(len(data))
	return nil
}

// SaveSegment 把攒着的样本输出成一个分片，没有样本时什么也不做。
func (w *FMP4Writer) SaveSegment() error {
	if w.err != nil {
		return w.err
	}
	return w.flush()
}

// InitSegment 输出初始化段：ftyp 加不含样本的 moov（带 mvex）。分片模式下取它作为 init 段。
func (w *FMP4Writer) InitSegment() error {
	if w.err != nil {
		return w.err
	}
	var b boxBuf
	w.writeFtyp(&b, "ftyp")
	w.writeMoov(&b)
	w.hasMoov = true
	return w.emit(b.b)
}

// Close 输出最后一个分片；文件模式再写 mfra。写入器之后不能再用。
func (w *FMP4Writer) Close() error {
	if err := w.SaveSegment(); err != nil {
		return err
	}
	if w.segment {
		return nil
	}
	return w.emit(w.buildMfra())
}

// emit 把字节写到输出，记住位置和第一个错误。
func (w *FMP4Writer) emit(p []byte) error {
	if _, err := w.out.Write(p); err != nil {
		w.err = err
		return err
	}
	w.pos += uint64(len(p))
	return nil
}

// flush 输出一个分片：文件模式第一次先写 ftyp、free、moov；分片模式先写 styp 和每条轨道一个 sidx；
// 然后是 moof（两遍：第一遍量出长度，第二遍写入正确的数据偏移）和 mdat。
func (w *FMP4Writer) flush() error {
	if w.mdatSize < 1 {
		return nil
	}
	var b boxBuf
	if w.segment {
		w.writeFtyp(&b, "styp")
		for i := range w.tracks {
			w.writeSidx(&b, i)
		}
	} else if !w.hasMoov {
		w.writeFtyp(&b, "ftyp")
		writeFreeApp(&b)
		w.writeMoov(&b)
		w.hasMoov = true
	}
	moofAt := len(b.b)
	w.fragmentID++
	w.assignOffsets()
	refSize := uint64(len(w.buildMoof(0)))
	b.raw(w.buildMoof(uint32(refSize) + 8))
	refSize += w.mdatSize + 8
	w.recordEntries(w.pos + uint64(moofAt))
	w.patchSidx(&b, moofAt, refSize)
	w.writeMdat(&b)
	w.resetFragment()
	return w.emit(b.b)
}

// assignOffsets 把样本在 mdat 里的位置改成按轨道依次排列：先放第一条轨道的全部样本，再放第二条的，
// 这样每条轨道只需要一个 trun。
func (w *FMP4Writer) assignOffsets() {
	var n uint64
	for _, f := range w.frags {
		for i := range f.samples {
			f.samples[i].offset = n
			n += uint64(f.samples[i].size)
		}
	}
}

// recordEntries 文件模式下给每条有样本的轨道记一个 mfra 入口。
func (w *FMP4Writer) recordEntries(moofPos uint64) {
	if w.segment {
		return
	}
	for i, f := range w.frags {
		if len(f.samples) > 0 {
			w.entries[i] = append(w.entries[i], fragEntry{time: uint64(f.samples[0].dts), offset: moofPos})
		}
	}
}

// patchSidx 回填分片模式下各 sidx 的 referenced_size：它们在 moof 前面，每个 52 字节。
func (w *FMP4Writer) patchSidx(b *boxBuf, moofAt int, refSize uint64) {
	if !w.segment {
		return
	}
	for i := range w.tracks {
		at := moofAt - sidxBoxSize*(len(w.tracks)-i) + sidxRefSizeAt
		binary.BigEndian.PutUint32(b.b[at:], uint32(refSize&0x7fffffff))
	}
}

// writeMdat 写 mdat：大小放得下 32 位就用普通头，否则用 64 位大小；后面按轨道顺序放样本数据。
func (w *FMP4Writer) writeMdat(b *boxBuf) {
	if w.mdatSize+8 <= math.MaxUint32 {
		b.u32(uint32(w.mdatSize + 8))
		b.str("mdat")
	} else {
		b.u32(1)
		b.str("mdat")
		b.u64(w.mdatSize + 16)
	}
	for _, f := range w.frags {
		for _, d := range f.data {
			b.raw(d)
		}
	}
}

// resetFragment 输出一个分片后清空攒着的样本。
func (w *FMP4Writer) resetFragment() {
	for _, f := range w.frags {
		f.samples, f.data = nil, nil
	}
	w.mdatSize = 0
}

// writeFtyp 写 ftyp 或 styp（两者内容一样）。分片模式是 msdh 系列品牌，文件模式是 isom 系列品牌。
func (w *FMP4Writer) writeFtyp(b *boxBuf, typ string) {
	major, minor, brands := "isom", uint32(1), []string{"isom", "mp42", "avc1", "dash", "iso5"}
	if w.segment {
		major, minor, brands = "msdh", 0, []string{"isom", "mp42", "msdh", "msix", "iso5", "iso6"}
	}
	start := b.begin(typ)
	b.str(major)
	b.u32(minor)
	for _, br := range brands {
		b.str(br)
	}
	b.end(start)
}

// writeFreeApp 写文件开头的 free 盒子，内容是 mp4AppName。
func writeFreeApp(b *boxBuf) {
	b.u32(uint32(8 + len(mp4AppName)))
	b.str("free")
	b.str(mp4AppName)
}

// writeMoov 写初始化用的 moov：mvhd、每条轨道（没有样本）、mvex。
func (w *FMP4Writer) writeMoov(b *boxBuf) {
	start := b.begin("moov")
	w.writeMvhd(b)
	for _, t := range w.tracks {
		w.writeTrak(b, t)
	}
	mvex := b.begin("mvex")
	b.u32(20) // mehd：电影总时长未知，写 0
	b.str("mehd")
	b.u32(1 << 24)
	b.u64(0)
	for _, t := range w.tracks {
		b.u32(32)
		b.str("trex")
		b.u32(0)
		b.u32(t.id)
		b.u32(1) // default_sample_description_index
		b.zero(12)
	}
	b.end(mvex)
	b.end(start)
}

// writeSidx 写第 i 条轨道的 sidx：时间刻度、起始显示时间、分片时长。first_offset 让它指向 moof，
// 排在后面的 sidx 离 moof 更近。referenced_size 先写 0，等 moof 和 mdat 的大小定了再回填。
func (w *FMP4Writer) writeSidx(b *boxBuf, i int) {
	f := w.frags[i]
	var ept uint64
	var duration uint32
	if n := len(f.samples); n > 0 {
		ept = uint64(f.samples[0].pts)
		duration = uint32(f.samples[n-1].dts-f.samples[0].dts) + uint32(f.lastDuration)
	}
	b.u32(sidxBoxSize)
	b.str("sidx")
	b.u32(1 << 24)
	b.u32(w.tracks[i].id)
	b.u32(movieTimescale)
	b.u64(ept)
	b.u64(sidxBoxSize * uint64(len(w.tracks)-i-1))
	b.u16(0)
	b.u16(1)
	b.u32(0)
	b.u32(duration)
	b.u32(1<<31 | 1<<28)
}

// buildMoof 生成 moof：mfhd 加每条有样本的轨道的 traf。dataBase 是 moof 的长度加 mdat 头的 8 字节，
// 第一遍传 0 只为量出长度。
func (w *FMP4Writer) buildMoof(dataBase uint32) []byte {
	var b boxBuf
	start := b.begin("moof")
	b.u32(16)
	b.str("mfhd")
	b.u32(0)
	b.u32(w.fragmentID)
	for i, f := range w.frags {
		if len(f.samples) > 0 {
			w.writeTraf(&b, i, dataBase)
		}
	}
	b.end(start)
	return b.b
}

// writeTraf 写一条轨道的分片：tfhd（带默认时长、大小和标志）、tfdt、trun。
func (w *FMP4Writer) writeTraf(b *boxBuf, i int, dataBase uint32) {
	f := w.frags[i]
	start := b.begin("traf")
	defDur := uint32(f.lastDuration)
	if len(f.samples) > 1 {
		defDur = uint32(f.samples[1].dts - f.samples[0].dts)
	}
	defSize := f.samples[0].size
	flags := uint32(trexFlagDependsOnI)
	if w.tracks[i].info.video {
		flags = trexFlagNoSync | trexFlagDependsOnNotI
	}
	b.u32(32)
	b.str("tfhd")
	b.u32(tfhdDefaultFlags | tfhdSampleDescIndex | tfhdDefaultBaseMoof | tfhdDefaultDuration | tfhdDefaultSize)
	b.u32(w.tracks[i].id)
	b.u32(1)
	b.u32(defDur)
	b.u32(defSize)
	b.u32(flags)
	writeTfdt(b, f.samples[0].dts-f.startDTS)
	w.writeTrun(b, i, dataBase, defDur, defSize)
	b.end(start)
}

// writeTfdt 写这个分片第一个样本的解码时间（以轨道第一个样本为零点），超过 31 位时用 64 位版本。
func writeTfdt(b *boxBuf, base int64) {
	if base > tfdtWideLimit {
		b.u32(20)
		b.str("tfdt")
		b.u32(1 << 24)
		b.u64(uint64(base))
		return
	}
	b.u32(16)
	b.str("tfdt")
	b.u32(0)
	b.u32(uint32(base))
}

// trunFlags 算出 trun 的标志位和每个样本的时长：只有和 tfhd 默认值不同的字段才写，
// 有合成偏移才带偏移，第一个样本是关键帧时单独给它的标志。
func trunFlags(f *fragTrack, defDur, defSize uint32) (flags uint32, durations []uint32) {
	n := len(f.samples)
	durations = make([]uint32, n)
	flags = trunDataOffset
	if f.samples[0].key {
		flags |= trunFirstFlags
	}
	for k, s := range f.samples {
		durations[k] = uint32(f.lastDuration)
		if k+1 < n {
			durations[k] = uint32(f.samples[k+1].dts - s.dts)
		}
		if s.size != defSize {
			flags |= trunSize
		}
		if durations[k] != defDur {
			flags |= trunDuration
		}
		if s.pts != s.dts {
			flags |= trunCompOffset
		}
	}
	return flags, durations
}

// writeTrun 写一条轨道在这个分片里的样本表。
func (w *FMP4Writer) writeTrun(b *boxBuf, i int, dataBase, defDur, defSize uint32) {
	f := w.frags[i]
	flags, durations := trunFlags(f, defDur, defSize)
	start := b.beginFull("trun", 1, flags)
	b.u32(uint32(len(f.samples)))
	b.u32(dataBase + uint32(f.samples[0].offset))
	if flags&trunFirstFlags != 0 {
		b.u32(trexFlagDependsOnI)
	}
	for k, s := range f.samples {
		if flags&trunDuration != 0 {
			b.u32(durations[k])
		}
		if flags&trunSize != 0 {
			b.u32(s.size)
		}
		if flags&trunCompOffset != 0 {
			b.u32(uint32(int32(s.pts - s.dts)))
		}
	}
	b.end(start)
}

// buildMfra 生成文件末尾的随机访问表：每条轨道一个 tfra 列出各分片入口，最后是指回 mfra 起点的 mfro。
func (w *FMP4Writer) buildMfra() []byte {
	var b boxBuf
	start := b.begin("mfra")
	for i, t := range w.tracks {
		b.u32(uint32(24 + len(w.entries[i])*tfraEntrySize))
		b.str("tfra")
		b.u32(1 << 24)
		b.u32(t.id)
		b.u32(0)
		b.u32(uint32(len(w.entries[i])))
		for _, e := range w.entries[i] {
			b.u64(e.time)
			b.u64(e.offset)
			b.raw([]byte{1, 1, 1})
		}
	}
	total := uint32(len(b.b) - start + mfroBoxSize)
	b.u32(mfroBoxSize)
	b.str("mfro")
	b.u32(0)
	b.u32(total)
	b.end(start)
	return b.b
}
