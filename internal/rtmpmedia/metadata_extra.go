package rtmpmedia

import (
	"maps"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// metaForRing 生成写入 GOP 环的 onMetaData，合并轨道字段并在转协议场景补 fileSize。
// 允许超长：需要集中处理直推与重封装场景下的元数据字段合并、缺省补齐与广播格式统一。
func metaForRing(s *Stream) any {
	m, err := amfObject(s.meta)
	if err != nil {
		return s.meta
	}
	meta := map[string]any{}
	for k, v := range m {
		meta[k] = v
	}
	mergeTracks := s.allReady || !s.cfg.DirectProxy
	if mergeTracks {
		hasAudio := false
		// 使用筛选后的轨道，避免重封装时重新声明被拒绝的音频。
		for _, t := range s.tracks {
			addTrackToMeta(meta, t, s.cfg.Enhanced)
			if t.Codec().TrackType() == media.TrackAudio {
				hasAudio = true
			}
		}
		if !s.cfg.DirectProxy && !hasAudio && s.mute != nil {
			meta["audiocodecid"] = float64(rtmpCodecAAC)
			meta["audiosamplerate"] = 8000.0
			meta["audiosamplesize"] = 16.0
			meta["stereo"] = false
		}
	}
	if !s.cfg.DirectProxy {
		if _, ok := meta["fileSize"]; !ok {
			meta["fileSize"] = 0.0
		}
	}
	if _, ok := meta["duration"]; !ok {
		meta["duration"] = 0.0
	}
	// 环上广播的 enhanced 元数据在直推重建场景也带 fileSize（与官方 setMetaData 写入环一致）。
	if s.cfg.DirectProxy && s.allReady {
		if _, ok := meta["fileSize"]; !ok {
			meta["fileSize"] = 0.0
		}
	}
	titled, err := withTitle(rtmp.Object(meta))
	if err != nil {
		return s.meta
	}
	return titled
}

// trackMediaReady 判断视频轨是否已解析出宽高等设备信息，用于推迟 onAllTrackReady。
func trackMediaReady(t media.Track) bool {
	switch tr := t.(type) {
	case interface{ Ready() bool }:
		return tr.Ready()
	default:
		return true
	}
}

// ensureStandardMetaFields 在副本上补齐重封装需要的默认字段，避免影响原包直通的元数据。
func ensureStandardMetaFields(meta any) any {
	m, err := amfObject(meta)
	if err != nil {
		return meta
	}
	m = maps.Clone(m)
	if _, ok := m["duration"]; !ok {
		m["duration"] = 0.0
	}
	if _, ok := m["fileSize"]; !ok {
		m["fileSize"] = 0.0
	}
	switch meta.(type) {
	case rtmp.Object:
		return rtmp.Object(m)
	case rtmp.ECMAArray:
		return rtmp.ECMAArray(m)
	default:
		return rtmp.Object(m)
	}
}
