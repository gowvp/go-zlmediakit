package media

import (
	"cmp"
	"maps"
	"slices"
	"time"
)

// readyTieWindow 是两条轨道就绪时刻的差在多少以内算「同时」。WebRTC 推流的每条轨道由各自的协程读取，
// 几乎同时到达的首包谁先处理完是随机的；同时就绪时固定视频在前，和 ffmpeg 这类视频先发的推流端在官方版上的结果一致。
const readyTieWindow = 100 * time.Millisecond

// PlaybackTrack 是某一刻轨道参数的快照：信息和参数集都是在输入锁内复制的，
// 之后即使轨道继续收帧也不会变，让播放描述不会读到更新到一半的参数。
type PlaybackTrack struct {
	Track
	info   TrackInfo
	params [][]byte
}

// Info 返回快照时的轨道信息。
func (p PlaybackTrack) Info() TrackInfo { return p.info }

// Ready 返回快照时的就绪状态，不再读取正在被写入的轨道。
func (p PlaybackTrack) Ready() bool { return p.info.Ready }

// Index 透传来源编号，让播放描述和对应的帧使用同一个索引。
func (p PlaybackTrack) Index() int { return TrackIndex(p.Track) }

// PlaybackConfig 返回快照里的编码信息和参数集（H.264 为 SPS、PPS，H.265 为 VPS、SPS、PPS，AAC 为配置）。
// 码率恒为 0：推流端没有声明码率，官方版这种情形也不写 b=AS。
func (p PlaybackTrack) PlaybackConfig() (TrackInfo, int, [][]byte) { return p.info, 0, p.params }

// PlaybackTracks 在输入锁内取参数快照，供 RTSP 生成播放描述，每种类型最多一条（同类型取最后加入的）。
// 返回顺序就是 RTSP 的编号顺序：先就绪的在前，还没就绪的在最后。官方的复用器在轨道就绪时才把它加进来，
// 负载类型和 trackID 按加入先后递增。两条轨道几乎同时就绪时固定视频在前，原因见 readyTieWindow。
// readyOnly 为真时只返回已就绪的轨道。
func (s *Sink) PlaybackTracks(readyOnly bool) []Track {
	s.mu.Lock()
	defer s.mu.Unlock()
	last := map[TrackType]*sinkTrack{}
	for _, st := range s.tracks {
		if !readyOnly || st.track.Ready() {
			last[st.typ] = st
		}
	}
	picked := slices.SortedFunc(maps.Values(last), comparePlayback)
	out := make([]Track, len(picked))
	for i, st := range picked {
		out[i] = st.snapshot()
	}
	return out
}

// comparePlayback 比较两条轨道的编号先后，最多只会比较一条视频和一条音频。
func comparePlayback(a, b *sinkTrack) int {
	if a.readyCalled != b.readyCalled {
		if a.readyCalled {
			return -1
		}
		return 1
	}
	if gap := a.readyAt.Sub(b.readyAt); gap.Abs() > readyTieWindow {
		return cmp.Compare(gap, 0)
	}
	return cmp.Compare(a.typ, b.typ)
}

// snapshot 复制轨道当前的信息和参数集，调用者须持有 Sink 的锁。
func (st *sinkTrack) snapshot() PlaybackTrack {
	snap := PlaybackTrack{Track: st.track, info: st.track.Info()}
	switch tr := st.track.(type) {
	case *H264Track:
		snap.params = [][]byte{slices.Clone(tr.SPS()), slices.Clone(tr.PPS())}
	case *H265Track:
		snap.params = [][]byte{slices.Clone(tr.VPS()), slices.Clone(tr.SPS()), slices.Clone(tr.PPS())}
	case *AACTrack:
		snap.params = [][]byte{slices.Clone(tr.Config())}
	}
	return snap
}
