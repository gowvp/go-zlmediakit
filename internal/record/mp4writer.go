package record

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// MP4 写入器用到的固定值，都是官方文件里能看到的内容。
const (
	// movieTimescale 是电影和所有轨道的时间刻度：1000，也就是毫秒。
	movieTimescale = 1000
	// mp4AppName 写在文件末尾 free 盒子里，官方文件的结尾标记。
	mp4AppName = "ireader/media-server"
	// macEpochOffset 把 1970 年起算的秒数换成 1904 年起算（MP4 的时间起点）。
	macEpochOffset = 0x7C25B080
	// mdhdLanguage 是媒体语言码 und。
	mdhdLanguage = 0x55c4
	// tkhdFlagsEnabled 是轨道标志：启用且在电影里（0x1 | 0x2）。
	tkhdFlagsEnabled = 3
	// mdatHeaderLen 是普通 mdat 盒子头的长度，64 位大小的 mdat 用 free 盒子占的 8 字节再往前扩 8 字节。
	mdatHeaderLen = 8
	// moveChunk 是 faststart 搬移 mdat 时每次读写的字节数。
	moveChunk = 1 << 20
	// writeBufSize 是顺序写文件的缓冲大小。
	writeBufSize = 256 << 10
)

// TrackConfig 是加一条轨道需要的参数。SampleBits 是官方传入的“采样位数 × 声道数”。
// Extra 按编码是 avcC、hvcC、AudioSpecificConfig 或 OpusHead 的内容，G711 为空。
type TrackConfig struct {
	Codec      media.CodecID
	Width      int
	Height     int
	Channels   int
	SampleBits int
	SampleRate int
	Extra      []byte
}

// sample 是已经写进 mdat 的一个样本：文件位置、大小和以毫秒计的时间戳。
type sample struct {
	offset    uint64
	size      uint32
	mp2vStamp uint32 // 仅 MP2V 记录 90kHz 原始刻度，供收尾时复原显示顺序。
	pts       int64
	dts       int64
	key       bool
	mp2vType  byte // 仅有 RTP 原始刻度时填写。0 表示没有可用的图像类型。
}

// mp4Track 是文件里的一条轨道。
type mp4Track struct {
	id      uint32
	cfg     TrackConfig
	info    codecInfo
	samples []sample
	// shift 是 faststart 下 moov 插到 mdat 前面造成的数据整体后移量，写 stco 时加上。
	shift uint64
	// mdhdDuration 是收尾时按官方公式算出的轨道时长（毫秒）。
	mdhdDuration uint64
}

// MP4Writer 把样本顺序写进 MP4 文件：先写 ftyp、free、mdat 头，样本数据直接追加到 mdat，
// 关闭时补写 mdat 大小、moov 和结尾的 free 盒子。排列和字段取值与官方录制的 MP4 文件一致。
type MP4Writer struct {
	file      io.ReadWriteSeeker
	out       *bufio.Writer
	fastStart bool
	movie
	pos        uint64
	mdatOffset uint64
	mdatSize   uint64
	err        error
}

// NewMP4Writer 在 file 上开始写一个 MP4。fastStart 为真时关闭时把 moov 挪到 mdat 前面（官方 record.fastStart）。
// file 需要支持回写和读，*os.File 满足。
func NewMP4Writer(file io.ReadWriteSeeker, fastStart bool) (*MP4Writer, error) {
	w := &MP4Writer{
		file:      file,
		out:       bufio.NewWriterSize(file, writeBufSize),
		fastStart: fastStart,
		movie:     movie{created: uint32(time.Now().Unix() + macEpochOffset)},
	}
	var b boxBuf
	start := b.begin("ftyp")
	b.str("isom")
	b.u32(0x200)
	for _, brand := range []string{"isom", "iso2", "avc1", "mp41"} {
		b.str(brand)
	}
	b.end(start)
	b.u32(8) // 预留给 64 位 mdat 的 free 盒子
	b.str("free")
	w.mdatOffset = uint64(len(b.b))
	b.u32(0) // mdat 大小，关闭时回填
	b.str("mdat")
	if err := w.write(b.b); err != nil {
		return nil, err
	}
	return w, nil
}

// write 顺序追加字节，并记住第一个错误。
func (w *MP4Writer) write(p []byte) error {
	if w.err != nil {
		return w.err
	}
	if _, err := w.out.Write(p); err != nil {
		w.err = err
		return err
	}
	w.pos += uint64(len(p))
	return nil
}

// AddTrack 加一条轨道，返回轨道序号（从 0 开始），写样本时用。
// 编码不支持返回 ErrUnsupportedCodec。轨道要在写任何样本之前加好。
func (w *MP4Writer) AddTrack(cfg TrackConfig) (int, error) {
	info, err := codecInfoFor(cfg.Codec, cfg.SampleRate)
	if err != nil {
		return -1, err
	}
	w.tracks = append(w.tracks, &mp4Track{id: uint32(len(w.tracks) + 1), cfg: cfg, info: info})
	return len(w.tracks) - 1, nil
}

// WriteSample 把一个样本的数据追加进 mdat。pts、dts 单位是毫秒，key 表示关键帧。
func (w *MP4Writer) WriteSample(track int, data []byte, pts, dts int64, key bool) error {
	if track < 0 || track >= len(w.tracks) {
		return fmt.Errorf("轨道 %d 不存在", track)
	}
	if uint64(len(data)) >= math.MaxUint32 {
		return errors.New("样本太大")
	}
	t := w.tracks[track]
	t.samples = append(t.samples, sample{offset: w.pos, size: uint32(len(data)), pts: pts, dts: dts, key: key})
	if err := w.write(data); err != nil {
		return err
	}
	w.mdatSize += uint64(len(data))
	return nil
}

// Close 收尾：回填 mdat 大小，写 moov（faststart 时挪到 mdat 前），最后写 free 盒子。写入器之后不能再用。
func (w *MP4Writer) Close() error {
	if w.err != nil {
		return w.err
	}
	if err := w.out.Flush(); err != nil {
		return err
	}
	if err := w.finishMdat(); err != nil {
		return err
	}
	w.computeDurations()
	var err error
	if w.fastStart {
		err = w.placeMoovFirst()
	} else {
		err = w.appendMoov()
	}
	if err != nil {
		return err
	}
	return w.writeTail()
}

// appendMoov 把 moov 接在 mdat 后面。
func (w *MP4Writer) appendMoov() error {
	moov := w.buildMoov()
	if err := w.seekWrite(int64(w.pos), moov); err != nil {
		return err
	}
	w.pos += uint64(len(moov))
	return nil
}

// seekWrite 定位到 at 并写入 p。
func (w *MP4Writer) seekWrite(at int64, p []byte) error {
	if _, err := w.file.Seek(at, io.SeekStart); err != nil {
		return err
	}
	_, err := w.file.Write(p)
	return err
}

// finishMdat 回填 mdat 盒子的大小。超过 4GB 时用前面预留的 free 盒子位置，把 mdat 头改成 64 位大小。
func (w *MP4Writer) finishMdat() error {
	if w.mdatSize+mdatHeaderLen <= math.MaxUint32 {
		return w.seekWrite(int64(w.mdatOffset), binary.BigEndian.AppendUint32(nil, uint32(w.mdatSize+mdatHeaderLen)))
	}
	w.mdatOffset -= mdatHeaderLen
	var b boxBuf
	b.u32(1)
	b.str("mdat")
	b.u64(w.mdatSize + 2*mdatHeaderLen)
	return w.seekWrite(int64(w.mdatOffset), b.b)
}

// computeDurations 按官方公式算每条轨道的时长：首尾 dts 之差，再加上 3/4 个平均帧间隔和 1/4 个最后帧间隔，
// 目的是把最后一帧自己的显示时长也算进去。
func (w *MP4Writer) computeDurations() {
	for _, t := range w.tracks {
		n := len(t.samples)
		if n < 1 {
			continue
		}
		if t.restoreMP2VClock() {
			continue
		}
		d := uint64(t.samples[n-1].dts - t.samples[0].dts)
		if n > 1 {
			last := uint64(t.samples[n-1].dts - t.samples[n-2].dts)
			d += d*3/uint64(n-1)/4 + last/4
		}
		t.mdhdDuration = d
	}
}

// placeMoovFirst 把 moov 放到 mdat 之前：先算出 moov 的长度（stco 变 co64 会让它变长，所以迭代到稳定），
// 把 mdat 整体往后搬，再写 moov。
func (w *MP4Writer) placeMoovFirst() error {
	size := uint64(len(w.buildMoov()))
	for {
		w.setShift(size)
		next := uint64(len(w.buildMoov()))
		if next == size {
			break
		}
		size = next
	}
	if err := w.moveForward(size); err != nil {
		return err
	}
	if err := w.seekWrite(int64(w.mdatOffset), w.buildMoov()); err != nil {
		return err
	}
	w.pos += size
	return nil
}

// setShift 给所有轨道设置数据后移量。
func (w *MP4Writer) setShift(n uint64) {
	for _, t := range w.tracks {
		t.shift = n
	}
}

// moveForward 把文件里 mdat 起点到当前末尾的内容整体往后搬 n 字节，从后往前分块搬，避免覆盖未读的数据。
func (w *MP4Writer) moveForward(n uint64) error {
	buf := make([]byte, moveChunk)
	for end := w.pos; end > w.mdatOffset; {
		start := max(w.mdatOffset, end-min(end-w.mdatOffset, moveChunk))
		part := buf[:end-start]
		if _, err := w.file.Seek(int64(start), io.SeekStart); err != nil {
			return err
		}
		if _, err := io.ReadFull(w.file, part); err != nil {
			return err
		}
		if err := w.seekWrite(int64(start+n), part); err != nil {
			return err
		}
		end = start
	}
	return nil
}

// writeTail 在文件末尾写 free 盒子（内容是 mp4AppName），并 Flush 到文件。
func (w *MP4Writer) writeTail() error {
	var b boxBuf
	b.u32(uint32(8 + len(mp4AppName)))
	b.str("free")
	b.str(mp4AppName)
	return w.seekWrite(int64(w.pos), b.b)
}
