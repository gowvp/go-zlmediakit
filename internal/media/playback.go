package media

import "slices"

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

// PlaybackTracks 在输入锁内给每条轨道取一份参数快照，供 RTSP 按轨道生成播放描述。
// 音频在前、视频在后返回（和 RTMP 来源的 Tracks 排法一致，同类型保持加入顺序）：RTSP 生成描述时从后往前取，
// 得到官方实测的视频在前（trackID 0）、音频在后（trackID 1）。官方的编号取决于两路首包谁先到，
// 这里固定按类型排，覆盖 ffmpeg 和视频先发的推流端。readyOnly 为真时只返回已就绪的轨道。
func (s *Sink) PlaybackTracks(readyOnly bool) []Track {
	s.mu.Lock()
	defer s.mu.Unlock()
	var audio, video []Track
	for _, st := range s.tracks {
		if readyOnly && !st.track.Ready() {
			continue
		}
		snap := PlaybackTrack{Track: st.track, info: st.track.Info()}
		switch tr := st.track.(type) {
		case *H264Track:
			snap.params = [][]byte{slices.Clone(tr.SPS()), slices.Clone(tr.PPS())}
		case *H265Track:
			snap.params = [][]byte{slices.Clone(tr.VPS()), slices.Clone(tr.SPS()), slices.Clone(tr.PPS())}
		case *AACTrack:
			snap.params = [][]byte{slices.Clone(tr.Config())}
		}
		if snap.Codec().TrackType() == TrackAudio {
			audio = append(audio, snap)
		} else {
			video = append(video, snap)
		}
	}
	return append(audio, video...)
}
