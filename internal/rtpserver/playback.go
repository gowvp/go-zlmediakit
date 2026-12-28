package rtpserver

import (
	"slices"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// playbackTrack 保留原轨道的编码和输入行为，读统计和播放配置时使用同一次加锁得到的快照。
type playbackTrack struct {
	media.Track
	info   media.TrackInfo
	params [][]byte
}

// Tracks 在收流锁内复制两条轨道，避免 API 和 RTSP 读取参数时遇到下一个关键帧更新配置。
func (o *origin) Tracks(ready bool) []media.Track {
	if o.mux == nil {
		return nil
	}
	o.p.mu.Lock()
	defer o.p.mu.Unlock()
	tracks := o.mux.Tracks(ready)
	for i, tr := range tracks {
		t := playbackTrack{Track: tr, info: tr.Info()}
		switch c := tr.(type) {
		case *media.H264Track:
			t.params = [][]byte{slices.Clone(c.SPS()), slices.Clone(c.PPS())}
		case *media.H265Track:
			t.params = [][]byte{slices.Clone(c.VPS()), slices.Clone(c.SPS()), slices.Clone(c.PPS())}
		case *media.AACTrack:
			t.params = [][]byte{slices.Clone(c.Config())}
		}
		tracks[i] = t
	}
	return tracks
}

// Index 在读取快照时仍使用原始基本流的编号，供转协议时选择对应的帧。
func (t playbackTrack) Index() int { return media.TrackIndex(t.Track) }

// Ready 与快照中的编码参数保持一致，避免读到下一帧的状态。
func (t playbackTrack) Ready() bool { return t.info.Ready }

// Info 返回本次查询时的轨道统计，避免序列化期间与推流竞争。
func (t playbackTrack) Info() media.TrackInfo { return t.info }

// PlaybackConfig 让 RTSP 从 PS 中读取到配置帧，PS 没有声明各轨码率，按零处理。
func (t playbackTrack) PlaybackConfig() (media.TrackInfo, int, [][]byte) { return t.info, 0, t.params }

// Config 让 WebRTC 在轨道快照上也能读取原始 AAC 配置，未协商成功的音频段仍要保留这份参数。
func (t playbackTrack) Config() []byte {
	if t.Codec() != media.CodecAAC || len(t.params) == 0 {
		return nil
	}
	return t.params[0]
}
