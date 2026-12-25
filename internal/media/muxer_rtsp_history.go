package media

import (
	"bytes"
	"slices"

	"github.com/gowvp/go-zlmediakit/internal/ring"
)

// maxRTSPColdHistoryBytes 限制单次历史验证和重放工作量；不扩大已有GOP缓存。
const maxRTSPColdHistoryBytes = 16 << 20

// rtspColdOriginAllowed 只启用已验证的GB TCP PS来源；其它派生RTSP保持原按需冷启动。
func (m *Muxer) rtspColdOriginAllowed() bool {
	o := m.Origin()
	if o == nil || o.Type() != OriginRTPPush {
		return false
	}
	ps, ok := o.(interface{ CanReplayPSRTSPHistory() bool })
	return ok && ps.CanReplayPSRTSPHistory()
}

// subscribeRTSPColdHistory 原子检查父GOP并订阅，不新增历史或拷贝媒体体；失败保持原NoCache策略。
func (m *Muxer) subscribeRTSPColdHistory(opts ring.SubOptions) *ring.Subscriber[FrameRef] {
	var sub *ring.Subscriber[FrameRef]
	m.WithFrameHistory(func(history func() []ring.Item[FrameRef]) {
		if m.rtspColdOriginAllowed() {
			opts.AllowColdReplay = validRTSPColdHistory(history(), m.Tracks(false))
		}
		sub = m.Subscribe(opts)
	})
	return sub
}

// rtspHistoryTracks 只接受单条H264/H265视频及可选AAC，拒绝未知轨道及重复媒体类型。
func rtspHistoryTracks(tracks []Track) (video Track, audio *AACTrack) {
	for _, t := range tracks {
		if !t.Ready() {
			return nil, nil
		}
		switch t.Codec() {
		case CodecH264, CodecH265:
			if video != nil {
				return nil, nil
			}
			video = t
		case CodecAAC:
			if audio != nil {
				return nil, nil
			}
			var ok bool
			audio, ok = t.(*AACTrack)
			if !ok {
				return nil, nil
			}
		default:
			return nil, nil
		}
	}
	return video, audio
}

// validRTSPColdHistory 验证将实际重放的最近一个GOP，确保配置匹配、真实随机访问和下一AU首切片。
// 允许超长：单次顺序扫描同时检查媒体类型、大小限制、配置与访问单元完整性，避免重复物化载荷。
func validRTSPColdHistory(items []ring.Item[FrameRef], tracks []Track) bool {
	video, audio := rtspHistoryTracks(tracks)
	if video == nil {
		return false
	}
	configTrack, ok := video.(interface{ ConfigFrames() []Frame })
	if !ok {
		return false
	}
	configs := configTrack.ConfigFrames()
	if len(configs) == 0 {
		return false
	}
	start := -1
	for i, it := range slices.Backward(items) {
		if it.Key {
			start = i
			break
		}
	}
	if start < 0 {
		return false
	}
	items = items[start:]
	matched := make([]bool, len(configs))
	var lastAUStamp, lastVideo, lastAudio uint64
	haveKey, haveNext, seenVideo, seenAudio := false, false, false, false
	total := 0
	for _, it := range items {
		f := it.Data.Value().RTSPFrame()
		n := f.Size()
		if n > maxRTSPColdHistoryBytes-total {
			return false
		}
		total += n
		if audio != nil && f.Codec == CodecAAC && f.TrackIndex() == TrackIndex(audio) {
			cfg, e := MakeAACConfig(f.Data)
			if e != nil || !bytes.Equal(cfg, audio.ExtraData()) || (seenAudio && f.DTS < lastAudio) {
				return false
			}
			seenAudio = true
			lastAudio = f.DTS
			continue
		}
		if f.Codec != video.Codec() || f.TrackIndex() != TrackIndex(video) || (seenVideo && f.DTS < lastVideo) {
			return false
		}
		seenVideo = true
		lastVideo = f.DTS
		if f.IsConfig() {
			i := slices.IndexFunc(configs, func(c Frame) bool { return bytes.Equal(c.Payload(), f.Payload()) })
			if i < 0 {
				return false
			}
			if !haveKey {
				matched[i] = true
			}
			continue
		}
		stamp := f.PTS
		if stamp == 0 {
			stamp = f.DTS
		}
		if !f.Decodable() {
			if !f.IsDroppable() && (!haveKey || (isColdVideoSlice(f) && stamp != lastAUStamp)) {
				return false
			}
			continue
		}
		if !haveKey {
			if !f.IsRandomAccess() || slices.Contains(matched, false) {
				return false
			}
			haveKey = true
			lastAUStamp = stamp
			continue
		}
		// RTP按显示时戳成组；两张首切片共享一个时戳不可证明历史图像完整。
		if stamp == lastAUStamp {
			return false
		}
		lastAUStamp = stamp
		haveNext = true
	}
	return haveKey && haveNext
}

// isColdVideoSlice 区分非首切片和附加SEI，不误将两张画面的半包拼在一起。
func isColdVideoSlice(f Frame) bool {
	n := f.nalType()
	if f.Codec == CodecH264 {
		return n >= h264NALBP && n <= h264NALIDR
	}
	return f.Codec == CodecH265 && n >= 0 && n <= h265NALIRAPLast
}
