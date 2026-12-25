package rtpserver

import (
	"log/slog"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/mpegps"
)

// frameSink 是解码器的输出：轨道、轨道加完、帧。收流处理对象实现它，鉴权完成前把调用缓存下来。
type frameSink interface {
	AddTrack(t media.Track) bool
	AddTrackCompleted()
	InputFrame(f media.Frame) bool
}

// PS 里的 PSM 流类型到编码的映射，只列出轨道工厂支持的编码。
// 0xBD（海康的私有流）和 0（保留）按官方规则一律不识别。
func codecByMpegID(id int) media.CodecID {
	switch id {
	case mpegps.StreamH264:
		return media.CodecH264
	case mpegps.StreamH265:
		return media.CodecH265
	case mpegps.StreamAAC:
		return media.CodecAAC
	case mpegps.StreamG711A:
		return media.CodecG711A
	case mpegps.StreamG711U:
		return media.CodecG711U
	case mpegps.StreamOpus:
		return media.CodecOpus
	}
	return media.CodecInvalid
}

// psTrack 是 PS 里的一路基本流：轨道，以及视频帧的合并缓存。
type psTrack struct {
	track media.Track
	// cache 是还没输出的上一帧视频：官方的 FrameMerger 要看到下一帧才知道这一帧完整了。
	cache []media.Frame
}

// psDecoder 把 PS 字节流解成轨道和帧，行为对应官方 DecoderImp：
// PSM 里出现的流先建轨道，有视频轨道且通知结束时宣布轨道加完；
// 视频帧（merge_frame 开启时）延迟一帧输出，遇到音频帧且上一帧是关键帧时立刻补发。
type psDecoder struct {
	sink       frameSink
	factory    *media.Factory
	mergeFrame bool

	history   *psHistoryGuard
	demux     *mpegps.Demuxer
	tracks    map[int]*psTrack
	finished  bool
	haveVideo bool
	lastKey   bool
	lastVideo *psTrack
}

// newPSDecoder 创建 PS 解码器。mergeFrame 对应 rtp_proxy.merge_frame。
func newPSDecoder(sink frameSink, factory *media.Factory, mergeFrame bool, history *psHistoryGuard) *psDecoder {
	d := &psDecoder{sink: sink, factory: factory, mergeFrame: mergeFrame, history: history, tracks: map[int]*psTrack{}}
	d.demux = mpegps.NewDemuxer(d.onPacket, d.onStream)
	return d
}

// input 喂入一块 PS 数据。解复用遇到畸形数据时丢弃这一块继续收，和官方捕获断言异常后丢弃的行为一致。
func (d *psDecoder) input(data []byte) {
	d.history.begin()
	defer d.history.finish()
	if _, err := d.demux.Input(data); err != nil {
		d.history.block()
		slog.Debug("PS 解析丢弃一块数据", "bytes", len(data), "err", err)
	}
}

// flush 把缓存的视频帧立刻输出。
func (d *psDecoder) flush() {
	d.history.begin()
	defer d.history.finish()
	for _, t := range d.tracks {
		d.flushVideo(t)
	}
}

// onStream 在 PSM 里出现一路流时建立轨道；通知结束并且已经有视频轨道时，宣布轨道加完。
// 没有视频轨道就不宣布，兼容先出音频再出视频的不规范码流。
func (d *psDecoder) onStream(info mpegps.StreamInfo) {
	if d.finished {
		return
	}
	if codec := codecByMpegID(info.CodecID); codec != media.CodecInvalid {
		if t, err := d.factory.NewTrack(codec, media.TrackParams{}, nil); err == nil {
			d.addTrack(info.Stream, t)
		}
	}
	if info.Finish && d.haveVideo {
		d.finished = true
		d.sink.AddTrackCompleted()
		slog.Info("PS 轨道加完")
	}
}

// addTrack 在鉴权缓存前就把来源编号写入轨道，保证回放时各条轨道与帧一一对应。
func (d *psDecoder) addTrack(stream int, t media.Track) {
	if _, ok := d.tracks[stream]; ok {
		return
	}
	indexed, ok := t.(interface{ SetIndex(int) })
	if !ok {
		slog.Warn("PS 轨道缺少基本流编号", "stream", stream)
		return
	}
	indexed.SetIndex(stream)
	d.tracks[stream] = &psTrack{track: t}
	d.sink.AddTrack(t)
	if t.Codec().TrackType() == media.TrackVideo {
		d.haveVideo = true
	}
}

// onPacket 处理解复用出来的一包：时间戳从 90kHz 换成毫秒，按编码类型走视频合并或直接输出。
func (d *psDecoder) onPacket(p mpegps.Packet) {
	if p.Flags&mpegps.FlagPacketCorrupt != 0 {
		d.history.block()
	}
	codec := codecByMpegID(p.CodecID)
	if codec == media.CodecInvalid {
		return
	}
	pts, dts := uint64(max(p.PTS/90, 0)), uint64(max(p.DTS/90, 0))
	t := d.tracks[p.Stream]
	if t == nil {
		nt, err := d.factory.NewTrack(codec, media.TrackParams{}, nil)
		if err != nil {
			slog.Warn("不支持的编码", "codec", codec.Name())
			return
		}
		d.addTrack(p.Stream, nt)
		t = d.tracks[p.Stream]
		if t == nil {
			return
		}
	}
	data := make([]byte, len(p.Data))
	copy(data, p.Data)
	f := media.Frame{Codec: codec, Index: p.Stream, DTS: dts, PTS: pts, Data: data, Prefix: framePrefix(codec, data)}
	if codec.TrackType() != media.TrackVideo || !d.mergeFrame {
		d.sink.InputFrame(f)
		if d.lastKey && d.lastVideo != nil {
			d.flushVideo(d.lastVideo)
		}
		return
	}
	d.lastKey = f.IsKey() || f.IsConfig()
	d.lastVideo = t
	d.mergeVideo(t, f)
}

// framePrefix 返回帧数据开头的前缀长度：H.264、H.265 是起始码，AAC 是 ADTS 头，其余没有前缀。
func framePrefix(codec media.CodecID, data []byte) int {
	switch codec {
	case media.CodecH264, media.CodecH265:
		switch {
		case len(data) >= 4 && data[0] == 0 && data[1] == 0 && data[2] == 0 && data[3] == 1:
			return 4
		case len(data) >= 3 && data[0] == 0 && data[1] == 0 && data[2] == 1:
			return 3
		}
	case media.CodecAAC:
		if len(data) >= 7 && data[0] == 0xFF && data[1]&0xF0 == 0xF0 {
			if data[1]&1 == 0 {
				return 9
			}
			return 7
		}
	}
	return 0
}

// mergeVideo 按官方 FrameMerger 的默认规则合并：带起始码的新帧一到就输出缓存里的上一帧，
// 没有起始码的帧在时间戳相同时并入上一帧，缓存超过 100 帧也强制输出。
func (d *psDecoder) mergeVideo(t *psTrack, f media.Frame) {
	if len(t.cache) > 0 {
		last := t.cache[len(t.cache)-1]
		if f.Prefix > 0 || last.DTS != f.DTS || len(t.cache) > maxMergeCache {
			d.flushVideo(t)
		}
	}
	t.cache = append(t.cache, f)
}

// maxMergeCache 是视频合并缓存的帧数上限。
const maxMergeCache = 100

// flushVideo 把缓存的视频帧合成一帧输出；缓存是空的什么也不做。
func (d *psDecoder) flushVideo(t *psTrack) {
	if len(t.cache) == 0 {
		return
	}
	back := t.cache[len(t.cache)-1]
	out := back
	if len(t.cache) > 1 {
		var buf []byte
		for _, c := range t.cache {
			buf = append(buf, c.Data...)
		}
		out.Data = buf
		out.Prefix = framePrefix(back.Codec, buf)
	}
	t.cache = nil
	d.sink.InputFrame(out)
}
