package rtspserver

import (
	"context"
	"errors"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/ring"
)

// coldVideoStamp 沿用RTP打包的显示时戳规则，不人为调整零值或其它时间戳。
func coldVideoStamp(f media.Frame) uint64 {
	if f.PTS == 0 {
		return f.DTS
	}
	return f.PTS
}

// sendColdHistory 只处理原子订阅时已验证的历史，先将完整IDR所有切片送入打包器，
// 在下一张图像前刷出首批；音频保持原顺序发出，之后使用正常合并写。不保留额外GOP。
// 允许超长：准确消费订阅快照、取消和首批音视频边界须在同一个循环串行化。
func sendColdHistory(ctx context.Context, sub *ring.Subscriber[media.FrameRef], emit func(media.Frame) error, flush func() error) error {
	var audio []media.Frame
	var keyStamp uint64
	haveKey, flushed := false, false
	for range sub.ReplayLen() {
		var f media.Frame
		select {
		case <-ctx.Done():
			return ctx.Err()
		case it, ok := <-sub.C():
			if !ok {
				return errors.New("RTSP冷历史已关闭")
			}
			f = it.Data.Value().RTSPFrame()
		}
		if !flushed {
			if f.Codec.TrackType() == media.TrackAudio {
				audio = append(audio, f)
				continue
			}
			if haveKey && coldVideoStamp(f) != keyStamp {
				if err := flush(); err != nil {
					return err
				}
				flushed = true
				for _, a := range audio {
					if err := emit(a); err != nil {
						return err
					}
				}
				audio = nil
			}
			if !haveKey && f.IsRandomAccess() {
				haveKey = true
				keyStamp = coldVideoStamp(f)
			}
		}
		if err := emit(f); err != nil {
			return err
		}
	}
	if !flushed {
		return errors.New("RTSP冷历史缺少完整首帧边界")
	}
	return nil
}

// flushColdVideo 把已完整确认的首个随机访问单元尾包送入缓存并刷出，不改变后续合并配置。
func (s *session) flushColdVideo() error {
	if flush := s.stream.encodeFlush[media.TrackVideo]; flush != nil {
		for _, p := range flush() {
			s.stream.latest[p.Type].Store(p)
			if err := s.sendCached(p, p.KeyStart); err != nil {
				return err
			}
		}
	}
	s.stream.cache.mu.Lock()
	items := s.stream.cache.flushLocked()
	s.stream.cache.mu.Unlock()
	if len(items) == 0 {
		return nil
	}
	return s.sendBatch(batchPackets(items))
}
