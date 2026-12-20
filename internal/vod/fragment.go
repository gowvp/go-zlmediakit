package vod

import (
	"encoding/binary"
	"errors"
	"io"
	"os"

	mp4 "github.com/abema/go-mp4"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/pmp4"
)

const (
	// 这些错误文本来自固定版 libmov，管理接口直接返回原文。
	readerLocation = "function mov_reader_box, file /opt/media/ZLMediaKit/3rdpart/media-server/libmov/source/mov-reader.c, line "
	// trun 标记决定哪些字段按样本覆盖 tfhd 的默认值，第一帧还能单独指定关键帧标记。
	dataOffsetPresent = 0x1
	firstFlagsPresent = 0x4
	durationPresent   = 0x100
	sizePresent       = 0x200
	flagsPresent      = 0x400
	nonSyncSample     = 0x10000
	// 沿用 mediacommon 对单个 trun 的数量限制，避免畸形计数造成无界分配。
	maxRunSamples = 120 * 160
)

var (
	errNoInit     = errors.New("Assertion failed: (0 == r || mov_buffer_error(&mov->io)), " + readerLocation + "342.")
	errShortMovie = errors.New("Assertion failed: (pos2 - pos == box.size), " + readerLocation + "345.")
)

type fragmentTrack struct {
	pmp4.Track
	first, last uint64
}

// initialView 让普通样本表读取器看到原始文件偏移，不复制媒体数据，也不修改源文件。
type initialView struct {
	io.ReaderAt
	mvex int64
}

// ReadAt 只在首段视图里把 mvex 类型标记为 free，避免 pmp4 拒绝已经单独处理的分片索引。
func (v initialView) ReadAt(p []byte, off int64) (int, error) {
	n, err := v.ReaderAt.ReadAt(p, off)
	for i := max(off, v.mvex); i < min(off+int64(n), v.mvex+4); i++ {
		p[i-off] = "free"[i-v.mvex]
	}
	return n, err
}

// initialSamples 首个 moof 前有 mdat 时按轨道合并普通样本表，并记住最后一个 DTS 供后续分片接续，耗时 O(首段样本数)。
func (m *movie) initialSamples(end int64, tracks map[uint32]*fragmentTrack) error {
	prefix := io.NewSectionReader(m.file, 0, end)
	boxes, err := mp4.ExtractBoxes(prefix, nil, []mp4.BoxPath{{mp4.BoxTypeMdat()}, {mp4.BoxTypeMoov(), mp4.BoxTypeMvex()}})
	if err != nil {
		return err
	}
	var hasData bool
	for _, box := range boxes {
		if box.Type == mp4.BoxTypeMdat() {
			hasData = true
		} else {
			prefix = io.NewSectionReader(initialView{m.file, int64(box.Offset) + 4}, 0, end)
		}
	}
	if !hasData {
		return nil
	}
	var p pmp4.Presentation
	if err = p.Unmarshal(prefix); err != nil {
		return err
	}
	for _, base := range p.Tracks {
		tr := tracks[uint32(base.ID)]
		if tr == nil || len(base.Samples) == 0 {
			continue
		}
		tr.Samples = base.Samples
		tr.first = uint64(max(base.TimeOffset, 0))
		tr.last = tr.first
		for _, s := range tr.Samples[:len(tr.Samples)-1] {
			tr.last += uint64(s.Duration)
		}
	}
	return nil
}

// readFragments 只读取初始化段和各片索引，避免整段录像常驻内存，耗时 O(分片数 + 样本数)。
func (m *movie) readFragments(boxes []*mp4.BoxInfo, size int64) error {
	var init fmp4.Init
	if err := init.Unmarshal(m.file); err != nil {
		return err
	}
	tracks := make(map[uint32]*fragmentTrack, len(init.Tracks))
	for _, tr := range init.Tracks {
		tracks[uint32(tr.ID)] = &fragmentTrack{Track: pmp4.Track{ID: tr.ID, TimeScale: tr.TimeScale, Codec: tr.Codec}}
	}
	if err := m.initialSamples(int64(boxes[0].Offset), tracks); err != nil {
		return err
	}
	for _, moof := range boxes {
		trafs, err := mp4.ExtractBox(m.file, moof, mp4.BoxPath{mp4.BoxTypeTraf()})
		if err != nil {
			return err
		}
		for _, traf := range trafs {
			if err = m.readTrackFragment(traf, tracks, int64(moof.Offset), size); err != nil {
				return err
			}
		}
	}
	emptyHeader := m.duration == 0
	for _, track := range init.Tracks {
		tr := tracks[uint32(track.ID)]
		if tr.TimeScale == 0 {
			return errors.New("无效时间基")
		}
		// 官方 libmov 在空电影头下以各轨最后和最初的 DTS 差计算时长。
		if emptyHeader {
			m.duration = max(m.duration, (tr.last-tr.first)*1000/uint64(tr.TimeScale))
		}
		if err := m.addTrack(&tr.Track, int64(tr.first)); err != nil {
			return err
		}
	}
	return nil
}

// fragmentPayload 只解码索引需要的盒子，读取样本表前先校验数量，防止按非法长度分配内存。
func (m *movie) fragmentPayload(h *mp4.ReadHandle) (mp4.IBox, error) {
	switch h.BoxInfo.Type {
	case mp4.BoxTypeTrun():
		var count [4]byte
		if _, err := m.file.ReadAt(count[:], int64(h.BoxInfo.Offset+h.BoxInfo.HeaderSize+4)); err != nil || binary.BigEndian.Uint32(count[:]) > maxRunSamples {
			return nil, errShortMovie
		}
	case mp4.BoxTypeTfhd(), mp4.BoxTypeTfdt():
	default:
		return nil, nil
	}
	box, _, err := h.ReadPayload()
	return box, err
}

// readTrackFragment 保留文件中的绝对基地址或相对 moof 偏移，多段 trun 按记录顺序接续，耗时 O(样本数)。
func (m *movie) readTrackFragment(traf *mp4.BoxInfo, tracks map[uint32]*fragmentTrack, base, size int64) error {
	var header *mp4.Tfhd
	var track *fragmentTrack
	var pos int64
	_, err := mp4.ReadBoxStructureFromInternal(m.file, traf, func(h *mp4.ReadHandle) (any, error) {
		if h.BoxInfo.Type == mp4.BoxTypeTraf() {
			return h.Expand()
		}
		box, err := m.fragmentPayload(h)
		if err != nil {
			return nil, err
		}
		switch b := box.(type) {
		case *mp4.Tfhd:
			header, track = b, tracks[b.TrackID]
			if b.CheckFlag(mp4.TfhdBaseDataOffsetPresent) {
				base = int64(b.BaseDataOffset)
			}
			pos = base
		case *mp4.Tfdt:
			if track != nil {
				return nil, track.seek(b.GetBaseMediaDecodeTime())
			}
		case *mp4.Trun:
			if header == nil {
				return nil, errShortMovie
			}
			if track == nil {
				return nil, nil
			}
			if b.CheckFlag(dataOffsetPresent) {
				pos = base + int64(b.DataOffset)
			}
			return nil, track.addRun(m.file, header, b, &pos, size)
		}
		return nil, nil
	})
	return err
}

// seek 按片头给出的解码时刻接续上一片，保留片段间的时间间隔。
func (tr *fragmentTrack) seek(dts uint64) error {
	if len(tr.Samples) == 0 {
		tr.first = dts
	} else {
		if dts < tr.last || dts-tr.last > 1<<32-1 {
			return errShortMovie
		}
		tr.Samples[len(tr.Samples)-1].Duration = uint32(dts - tr.last)
	}
	return nil
}

// addRun 按样本覆盖默认时长、大小和关键帧标记，校验范围后只保留按需读取的闭包，耗时 O(n)。
func (tr *fragmentTrack) addRun(file *os.File, h *mp4.Tfhd, run *mp4.Trun, pos *int64, size int64) error {
	for i, e := range run.Entries {
		duration, length, flags := h.DefaultSampleDuration, h.DefaultSampleSize, h.DefaultSampleFlags
		if run.CheckFlag(durationPresent) {
			duration = e.SampleDuration
		}
		if run.CheckFlag(sizePresent) {
			length = e.SampleSize
		}
		if run.CheckFlag(flagsPresent) {
			flags = e.SampleFlags
		}
		if i == 0 && run.CheckFlag(firstFlagsPresent) {
			flags = run.FirstSampleFlags
		}
		offset := *pos
		if length == 0 || length > maxPayload || offset < 0 || offset > size-int64(length) {
			return errShortMovie
		}
		if n := len(tr.Samples); n == 0 {
			tr.last = tr.first
		} else {
			tr.last += uint64(tr.Samples[n-1].Duration)
		}
		tr.Samples = append(tr.Samples, &pmp4.Sample{
			Duration: duration, PTSOffset: int32(run.GetSampleCompositionTimeOffset(i)),
			IsNonSyncSample: flags&nonSyncSample != 0, PayloadSize: length,
			GetPayload: func() ([]byte, error) {
				data := make([]byte, length)
				_, err := file.ReadAt(data, offset)
				return data, err
			},
		})
		*pos += int64(length)
	}
	return nil
}
