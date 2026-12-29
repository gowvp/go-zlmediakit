package record

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// ErrNotFMP4 表示对非 fMP4 封装器调用了 fMP4 专用的方法。
var ErrNotFMP4 = errors.New("不是 fMP4 封装器")

// ErrTrackNotReady 表示轨道的编码参数还没有齐全，不能写进文件。
var ErrTrackNotReady = errors.New("轨道参数未就绪")

// muxTrack 是封装器里的一条轨道：对应的写入器轨道序号、时间戳修正器，视频还带 NAL 合并器。
type muxTrack struct {
	typ    media.TrackType
	index  int
	source int // 来源轨道编号和文件内的连续编号互相独立。
	stamp  *media.Stamp
	merger *nalMerger
}

// maxNonKeyVideoRun 是 fMP4 封装时连续非关键帧的上限：超过它就强制输出一个分片，防止没有关键帧时内存一直涨。
const maxNonKeyVideoRun = 200

// sampleWriter 是封装器需要的写入能力，MP4Writer 和 FMP4Writer 都满足。
type sampleWriter interface {
	AddTrack(cfg TrackConfig) (int, error)
	WriteSample(track int, data []byte, pts, dts int64, key bool) error
	Close() error
}

// MP4Muxer 把媒体帧写成 MP4 或 fMP4 文件。它负责官方录制流程里 MP4Writer 之外的部分：
// 含视频时丢掉第一个关键帧之前的帧、把同一时刻的 SPS、PPS、IDR 合成一个样本、
// 时间戳从 0 开始并让音频向视频对齐。
type MP4Muxer struct {
	w         sampleWriter
	frag      *FMP4Writer // 仅 fMP4 封装时有值
	live      func()      // 直播分片在样本写出后交给下游。
	liveStamp uint64      // 有视频时跟随输入视频的时钟，音频到达不会造成时间回退。
	liveKey   bool        // 关键帧还在合帧时，下一份输出就可能是同一片里的音频。
	nonKeyRun int         // fMP4 下连续的非关键视频帧个数
	tracks    []*muxTrack // 按轨道类型从小到大（视频在前）排列
	started   bool
	haveVideo bool
}

// NewMP4Muxer 在 file 上创建 MP4 封装器，fastStart 对应配置 record.fastStart。
func NewMP4Muxer(file io.ReadWriteSeeker, fastStart bool) (*MP4Muxer, error) {
	w, err := NewMP4Writer(file, fastStart)
	if err != nil {
		return nil, err
	}
	return &MP4Muxer{w: w}, nil
}

// NewFMP4Muxer 创建 fMP4 封装器，输出到 out。segment 为真是分片模式（先用 InitSegment 取初始化段，
// 再用 SaveSegment 取每个分片）；为假是文件模式（Close 时写 mfra）。
func NewFMP4Muxer(out io.Writer, segment bool) *MP4Muxer {
	fw := NewFMP4Writer(out, segment)
	return &MP4Muxer{w: fw, frag: fw}
}

// NewLiveFMP4Muxer 把初始化段写给 buf，调用方取走后清空缓冲，媒体段按样本交给 emit，防止直播一直等到下个关键帧。
// emit 只能在回调期间读取分片，下一次写入会复用缓冲。
func NewLiveFMP4Muxer(buf *bytes.Buffer, emit func([]byte, uint64, bool)) *MP4Muxer {
	m := NewFMP4Muxer(buf, true)
	m.live = func() {
		emit(buf.Bytes(), m.liveStamp, m.liveKey)
		m.liveKey = false
		buf.Reset()
	}
	return m
}

// InitSegment 输出 fMP4 的初始化段（ftyp 加 moov）。不是 fMP4 封装器时返回 ErrNotFMP4。
func (m *MP4Muxer) InitSegment() error {
	if m.frag == nil {
		return ErrNotFMP4
	}
	return m.frag.InitSegment()
}

// SaveSegment 立即输出当前攒着的 fMP4 分片。不是 fMP4 封装器时返回 ErrNotFMP4。
// 视频合并器里还没吐出的最后一个样本不会被冲出，它会进入下一个分片，和官方一致。
func (m *MP4Muxer) SaveSegment() error {
	if m.frag == nil {
		return ErrNotFMP4
	}
	return m.frag.SaveSegment()
}

// AddTrack 加一条轨道。轨道没就绪返回 ErrTrackNotReady，编码不支持返回 ErrUnsupportedCodec；
// 失败不影响已加的轨道。每条输入轨道独立写入。加完后重新让各轨道的时间戳向第一条对齐。
func (m *MP4Muxer) AddTrack(t media.Track) error {
	cfg, err := trackConfig(t)
	if err != nil {
		return err
	}
	index, err := m.w.AddTrack(cfg)
	if err != nil {
		return err
	}
	mt := &muxTrack{source: media.TrackIndex(t), typ: t.Codec().TrackType(), index: index, stamp: media.NewStamp()}
	if mt.typ == media.TrackVideo {
		// 官方录制只把 H264、H265 的同一时刻帧合并成一个样本，其他视频编码原样逐帧写入。
		if t.Codec() == media.CodecH264 || t.Codec() == media.CodecH265 {
			mt.merger = &nalMerger{}
		}
		m.haveVideo = true
	}
	m.tracks = append(m.tracks, mt)
	slices.SortStableFunc(m.tracks, func(a, b *muxTrack) int { return int(a.typ) - int(b.typ) })
	for _, other := range m.tracks[1:] {
		other.stamp.SyncTo(m.tracks[0].stamp, 1)
	}
	return nil
}

// HaveVideo 返回有没有视频轨。
func (m *MP4Muxer) HaveVideo() bool { return m.haveVideo }

// InputFrame 输入一帧。没有对应轨道，或含视频时还没遇到关键帧，返回 false 表示这帧被丢弃。
func (m *MP4Muxer) InputFrame(f media.Frame) (bool, error) {
	t := m.find(f.TrackIndex())
	if t == nil {
		return false, nil
	}
	if !m.started {
		if m.haveVideo && !f.IsKey() {
			return false, nil
		}
		m.started = true
	}
	// 官方 MP4MuxerMemory 按输入帧标记切片边界。IDR 要等下一帧才写出，其间到达的 AAC 已属于新片。
	if m.live != nil && (t.typ == media.TrackVideo || !m.haveVideo) {
		m.liveStamp = f.DTS
		m.liveKey = m.liveKey || f.IsKey() || !m.haveVideo
	}
	if err := m.countNonKey(t, f); err != nil {
		return true, err
	}
	if t.merger == nil {
		// 相对时钟把 0 当作未初始化。MP2V 分片整体平移 1ms 后再归零，保留从 0 开始的首个间隔。
		if m.frag != nil && f.Codec == media.CodecMP2V {
			f.DTS++
			if f.PTS != 0 {
				f.PTS++
			}
		}
		err := m.writeSample(t, f.Payload(), f.DTS, f.PTS, f.IsKey())
		if w, ok := m.w.(*MP4Writer); ok && err == nil && f.Codec == media.CodecMP2V && f.HasMP2VStamp {
			// 仅普通 MP4 保存原始刻度。复用已写入的样本表，分片和直播仍使用原时钟。
			samples := w.tracks[t.index].samples
			last := &samples[len(samples)-1]
			last.mp2vStamp, last.mp2vType = f.MP2VStamp, f.MP2VPictureType()
		}
		return true, err
	}
	return true, m.writeMerged(t, t.merger.input(f))
}

// countNonKey 在 fMP4 封装下统计连续的非关键视频帧，超过上限就强制输出一个分片。
func (m *MP4Muxer) countNonKey(t *muxTrack, f media.Frame) error {
	if m.frag == nil || t.typ != media.TrackVideo {
		return nil
	}
	if f.IsKey() {
		m.nonKeyRun = 0
		return nil
	}
	m.nonKeyRun++
	if m.nonKeyRun > maxNonKeyVideoRun {
		m.nonKeyRun = 0
		return m.frag.SaveSegment()
	}
	return nil
}

// find 按来源编号找轨道，没有返回 nil。
func (m *MP4Muxer) find(index int) *muxTrack {
	for _, t := range m.tracks {
		if t.source == index {
			return t
		}
	}
	return nil
}

// writeMerged 把合并器输出的一个样本写入文件，nil 表示没有可写的。
func (m *MP4Muxer) writeMerged(t *muxTrack, mf *mergedFrame) error {
	if mf == nil {
		return nil
	}
	return m.writeSample(t, mf.data, mf.dts, mf.pts, mf.key)
}

// writeSample 把时间戳折算成相对起点的毫秒后写进文件。
func (m *MP4Muxer) writeSample(t *muxTrack, data []byte, dts, pts uint64, key bool) error {
	dtsOut, ptsOut := t.stamp.Revise(int64(dts), int64(pts), false)
	if err := m.w.WriteSample(t.index, data, ptsOut, dtsOut, key); err != nil || m.live == nil {
		return err
	}
	if err := m.frag.SaveSegment(); err != nil {
		return err
	}
	m.live()
	return nil
}

// Duration 返回目前写入的时长（毫秒）：各轨道相对时间戳里最大的一个。
func (m *MP4Muxer) Duration() int64 {
	var d int64
	for _, t := range m.tracks {
		d = max(d, t.stamp.RelativeStampValue())
	}
	return d
}

// Close 写完最后一幅画面再收尾。换片时下一组参数集可能先于关键帧到达，单独写出会生成无法解码的样本。
func (m *MP4Muxer) Close() error {
	var errs []error
	for _, t := range m.tracks {
		if t.merger != nil && t.merger.haveDecode {
			errs = append(errs, m.writeMerged(t, t.merger.flush()))
		}
	}
	errs = append(errs, m.w.Close())
	return errors.Join(errs...)
}

// trackConfig 把媒体轨道变成写入器需要的参数：H264、H265 生成 avcC、hvcC，AAC 用 AudioSpecificConfig，
// VP8、VP9、AV1 从对应轨道取配置记录，避免覆盖 AAC 重新生成的配置，JPEG、MP2V、MP2A 等没有额外配置。
func trackConfig(t media.Track) (TrackConfig, error) {
	if !t.Ready() {
		return TrackConfig{}, fmt.Errorf("%w: %s", ErrTrackNotReady, t.Codec().Name())
	}
	info := t.Info()
	cfg := TrackConfig{
		Codec: t.Codec(), Width: info.Width, Height: info.Height,
		Channels: info.Channels, SampleRate: info.SampleRate, SampleBits: info.SampleBit * info.Channels,
	}
	var err error
	switch tr := t.(type) {
	case *media.H264Track:
		cfg.Extra, err = media.AVCConfig(tr.SPS(), tr.PPS())
	case *media.H265Track:
		cfg.Extra, err = media.HEVCConfig(tr.VPS(), tr.SPS(), tr.PPS())
	case *media.AACTrack:
		cfg.Extra, err = media.RegenerateAACConfig(tr.Config())
	case *media.VPxTrack:
		cfg.Extra = tr.ExtraData()
	case *media.AV1Track:
		cfg.Extra = tr.ExtraData()
	}
	return cfg, err
}
