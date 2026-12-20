package hls

import "github.com/gowvp/go-zlmediakit/internal/media"

// tsClock90k 是 TS 里时间戳的时钟频率（90kHz）和毫秒的倍数：帧的毫秒时间戳乘它得到 TS 时间戳。
const tsClock90k = 90

// mpegTrack 是 mpegMuxer 里一条轨道：它在 TS 里的流序号，以及视频的 NAL 合并器。
type mpegTrack struct {
	stream int
	codec  media.CodecID
	merger frameMerger
}

// mpegMuxer 把各路轨道的帧封装成 TS 数据，并告诉切片器「这一批数据的时间戳是多少、是不是可以切片的关键位置」。
// 规则对应官方 MpegMuxer：H264、H265 先把同一时间戳的 NAL 合并成访问单元再封装；
// 有视频时以视频的解码时间戳为切片时间戳、只有视频的关键帧是切点；没有视频时每一帧音频都是切点。
// 它不是并发安全的，由所在的 Recorder 持锁串行调用。
type mpegMuxer struct {
	ts        *tsMuxer
	tracks    map[int]*mpegTrack
	order     []int // 轨道加入的先后顺序，收尾时按这个顺序输出
	haveVideo bool
	keyPos    bool
	timestamp uint64
	// write 接收封装好的 TS 数据：data 为 nil 表示轨道被重置（切片要中断）。
	write func(data []byte, timestamp uint64, key bool)
}

// newMPEGMuxer 创建封装器，write 是数据出口。
func newMPEGMuxer(write func(data []byte, timestamp uint64, key bool)) *mpegMuxer {
	return &mpegMuxer{ts: newTSMuxer(), tracks: map[int]*mpegTrack{}, write: write}
}

// addTrack 加入一条轨道，返回是否被接受：TS 不支持的编码、超过 4 条流时拒绝。
func (m *mpegMuxer) addTrack(t media.Track) bool {
	c := t.Codec()
	stream, ok := m.ts.addStream(c)
	if !ok {
		return false
	}
	if c.TrackType() == media.TrackVideo {
		m.haveVideo = true
	}
	index := media.TrackIndex(t)
	if _, dup := m.tracks[index]; !dup {
		m.order = append(m.order, index)
	}
	m.tracks[index] = &mpegTrack{stream: stream, codec: c}
	return true
}

// inputFrame 输入一帧，返回是否被处理：没有对应轨道的帧、没有 ADTS 头的 AAC 帧都不处理。
func (m *mpegMuxer) inputFrame(f media.Frame) bool {
	tr := m.tracks[f.TrackIndex()]
	if tr == nil || tr.codec != f.Codec {
		return false
	}
	m.keyPos = !m.haveVideo
	switch f.Codec {
	case media.CodecH264, media.CodecH265:
		if mf := tr.merger.input(f); mf != nil {
			m.emitMerged(tr, mf)
		}
		return true
	case media.CodecAAC:
		if f.Prefix == 0 {
			return false
		}
	}
	if !m.haveVideo {
		m.timestamp = f.DTS
	}
	if f.Codec.TrackType() == media.TrackVideo {
		m.keyPos = f.IsKey()
		m.timestamp = f.DTS
	}
	pts := f.PTS
	if pts == 0 {
		pts = f.DTS
	}
	m.output(tr, &mergedFrame{dts: f.DTS, pts: pts, data: f.Data, key: f.IsKey()})
	return true
}

// emitMerged 输出合并器吐出的访问单元：切片时间戳取它的解码时间戳，有关键帧才是切点。
func (m *mpegMuxer) emitMerged(tr *mpegTrack, mf *mergedFrame) {
	m.keyPos, m.timestamp = mf.key, mf.dts
	m.output(tr, mf)
}

// output 把一个访问单元（或一帧音频）封装成 TS 数据交给出口，切点标记只对这一批数据有效。
func (m *mpegMuxer) output(tr *mpegTrack, mf *mergedFrame) {
	data := m.ts.write(tr.stream, mf.key, int64(mf.pts)*tsClock90k, int64(mf.dts)*tsClock90k, mf.data)
	m.write(data, m.timestamp, m.keyPos)
	m.keyPos = false
}

// resetTracks 在轨道被重置时调用：通知切片器中断当前切片，丢弃合并器里没输出的帧，换一个全新的 TS 上下文。
func (m *mpegMuxer) resetTracks() {
	m.haveVideo = false
	m.write(nil, m.timestamp, false)
	m.ts = newTSMuxer()
	m.tracks = map[int]*mpegTrack{}
	m.order = nil
}

// flush 把各视频轨道合并器里还没输出的最后一个访问单元输出，关闭录制前调用。
func (m *mpegMuxer) flush() {
	for _, index := range m.order {
		if mf := m.tracks[index].merger.flush(); mf != nil {
			m.emitMerged(m.tracks[index], mf)
		}
	}
}
