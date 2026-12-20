// Package vod 从 MP4 的样本表按需读取音视频，用已有的媒体发布链路输出各协议。
package vod

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	mp4 "github.com/abema/go-mp4"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/mp4/codecs"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/pmp4"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

const (
	// FLV 编码号和帧类型直接对应包头，MP4 样本本身已经是长度前缀格式。
	avc        = 7
	hevc       = 12
	aac        = 10
	keyFrame   = 0x10
	interFrame = 0x20
	aacHeader  = 0xaf
	// 单个样本不能超过 RTMP 消息的三字节长度上限。
	maxPayload = (1 << 24) - 1 - 5
)

type movie struct {
	file     *os.File
	extra    []*os.File
	duration uint64
	meta     rtmp.Object
	headers  []*rtmp.Packet
	samples  []sample
	keys     []int
}

type sample struct {
	*pmp4.Sample
	codec byte
	dts   time.Duration
	cts   int32
}

// openFile 按官方的读写方式打开文件，只读取索引，播放期间才逐帧读取载荷。
func openFile(path string) (*movie, error) {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return nil, fmt.Errorf("打开文件失败:%s", path)
	}
	return readMovie(f)
}

// readMovie 接管已打开的文件，拒绝无效索引并及时释放句柄。
func readMovie(f *os.File) (*movie, error) {
	m := &movie{file: f, meta: rtmp.Object{}}
	if err := m.index(); err != nil {
		_ = f.Close() // 尽力清理：索引无效时不保留文件句柄
		if errors.Is(err, errNoInit) || errors.Is(err, errShortMovie) {
			return nil, err
		}
		return nil, fmt.Errorf("该mp4文件没有有效的track:%s", f.Name())
	}
	return m, nil
}

// index 用电影头读取展示时长，按 DTS 稳定合并各轨的样本索引，时间 O(n log n)，空间 O(n)。
func (m *movie) index() error {
	if err := m.readTracks(); err != nil {
		return err
	}
	m.meta["duration"] = float64(m.duration) / 1000
	if len(m.samples) == 0 {
		return errors.New("缺少音视频样本")
	}
	slices.SortStableFunc(m.samples, func(a, b sample) int { return cmp.Compare(a.dts, b.dts) })
	for i, s := range m.samples {
		if s.codec != aac && !s.IsNonSyncSample {
			m.keys = append(m.keys, i)
		}
	}
	return nil
}

// trackConfig 沿用媒体层的参数集编码器，音频保留原文件中的采样率和声道。
func trackConfig(tr *pmp4.Track) (byte, []byte, error) {
	switch c := tr.Codec.(type) {
	case *codecs.H264:
		b, err := media.AVCConfig(c.SPS, c.PPS)
		return avc, b, err
	case *codecs.H265:
		b, err := media.HEVCConfig(c.VPS, c.SPS, c.PPS)
		return hevc, b, err
	case *codecs.MPEG4Audio:
		b, err := c.Config.Marshal()
		return aac, b, err
	}
	return 0, nil, nil
}

// addTrack 每种媒体选第一条能播放的轨道，把时基换算放在建索引时完成，避免逐帧取整造成累计偏差。耗时 O(n)。
func (m *movie) addTrack(tr *pmp4.Track, ticks int64) error {
	codec, data, err := trackConfig(tr)
	if err != nil || codec == 0 || tr.TimeScale == 0 || len(tr.Samples) == 0 {
		return err
	}
	field, typ, prefix := "videocodecid", byte(rtmp.TypeVideo), []byte{keyFrame | codec, 0, 0, 0, 0}
	if codec == aac {
		field, typ, prefix = "audiocodecid", rtmp.TypeAudio, []byte{aacHeader, 0}
	}
	if m.meta[field] != nil {
		return nil
	}
	m.meta[field] = float64(codec)
	m.headers = append(m.headers, rtmp.NewForwardedPacket(typ, append(prefix, data...), 0))
	for _, s := range tr.Samples {
		if s.GetPayload == nil || s.PayloadSize > maxPayload {
			return errors.New("无效样本")
		}
		dts := time.Duration(max(ticks, 0)) * time.Second / time.Duration(tr.TimeScale)
		cts := int32(int64(s.PTSOffset) * 1000 / int64(tr.TimeScale))
		m.samples = append(m.samples, sample{s, codec, dts, cts})
		ticks += int64(s.Duration)
	}
	return nil
}

// packet 按原样本的同步标记和有符号合成时间偏移封包，B 帧保留独立的 PTS。
func (s sample) packet() (*rtmp.Packet, error) {
	data, err := s.GetPayload()
	if err != nil {
		return nil, err
	}
	ts := uint32(s.dts.Milliseconds())
	if s.codec == aac {
		return rtmp.NewForwardedPacket(rtmp.TypeAudio, append([]byte{aacHeader, 1}, data...), ts), nil
	}
	kind := byte(keyFrame)
	if s.IsNonSyncSample {
		kind = interFrame
	}
	h := []byte{kind | s.codec, 1, byte(s.cts >> 16), byte(s.cts >> 8), byte(s.cts)}
	return rtmp.NewForwardedPacket(rtmp.TypeVideo, append(h, data...), ts), nil
}

// readTracks 共用电影头识别普通和分片索引，缺少初始化段的单片不能独立播放。
func (m *movie) readTracks() error {
	boxes, err := mp4.ExtractBoxes(m.file, nil, []mp4.BoxPath{{mp4.BoxTypeMoov()}, {mp4.BoxTypeMoof()}})
	if err != nil || len(boxes) == 0 {
		return errors.New("缺少电影头")
	}
	if boxes[0].Type == mp4.BoxTypeMoof() {
		return errNoInit
	}
	info, err := m.file.Stat()
	if err != nil {
		return err
	}
	if boxes[0].Size > uint64(info.Size())-boxes[0].Offset {
		return errShortMovie
	}
	headers, err := mp4.ExtractBoxWithPayload(m.file, boxes[0], mp4.BoxPath{mp4.BoxTypeMvhd()})
	if err != nil || len(headers) != 1 {
		return errors.New("缺少电影头")
	}
	header := headers[0].Payload.(*mp4.Mvhd)
	if header.Timescale == 0 {
		return errors.New("无效时间基")
	}
	m.duration = header.GetDuration() * 1000 / uint64(header.Timescale)
	if len(boxes) > 1 {
		return m.readFragments(boxes[1:], info.Size())
	}
	var p pmp4.Presentation
	if err = p.Unmarshal(m.file); err != nil {
		return err
	}
	for _, tr := range p.Tracks {
		if err = m.addTrack(tr, int64(tr.TimeOffset)); err != nil {
			return err
		}
	}
	return nil
}
