package flv

import (
	"context"
	"io"
	"net/http"

	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// Muxer 把一路 RTMP 媒体源（元数据、配置帧、GOP 环）封装成连续 FLV 字节流，供 HTTP-FLV 和 WS-FLV 写出。
type Muxer struct {
	src      rtmp.Source
	startPTS uint32
	skip     bool
}

// NewMuxer 创建封装器；startPTS 非 0 时跳过时间戳更早的包（对应 URL 参数 starPts）。
func NewMuxer(src rtmp.Source, startPTS uint32) *Muxer {
	return &Muxer{src: src, startPTS: startPTS, skip: startPTS > 0}
}

// WriteHeaderBlock 写 FLV 文件头、onMetaData 与配置帧，和新播放器连上时官方 FlvMuxer 发的一致。
func (m *Muxer) WriteHeaderBlock(w io.Writer) error {
	hv, ha := m.trackFlags()
	if err := WriteFileHeader(w, hv, ha); err != nil {
		return err
	}
	if meta, ok := m.src.MetaData(); ok {
		payload := rtmp.EncodeAMF0("onMetaData", meta)
		if err := WriteTag(w, rtmp.NewDataPacket(payload)); err != nil {
			return err
		}
	}
	var err error
	m.src.ConfigFrames(func(p *rtmp.Packet) {
		if err != nil {
			return
		}
		err = WriteTag(w, p)
	})
	return err
}

// trackFlags 根据配置帧推断 FLV 头里的音视频标志位。
func (m *Muxer) trackFlags() (haveVideo, haveAudio bool) {
	m.src.ConfigFrames(func(p *rtmp.Packet) {
		switch p.Type {
		case rtmp.TypeVideo:
			haveVideo = true
		case rtmp.TypeAudio:
			haveAudio = true
		}
	})
	return haveVideo, haveAudio
}

// Pump 订阅媒体源并持续写标签；ctx 取消、订阅结束或写失败时返回。
func (m *Muxer) Pump(ctx context.Context, w io.Writer, flush http.Flusher) error {
	sub := m.src.Subscribe()
	defer sub.Close()
	for {
		select {
		case <-ctx.Done():
			if err := ctx.Err(); err != nil {
				return err
			}
			return nil
		case item, ok := <-sub.C():
			if !ok {
				return sub.Err()
			}
			pkt := item.Data
			if m.skip {
				if pkt.Timestamp < m.startPTS {
					continue
				}
				m.skip = false
			}
			if err := WriteTag(w, pkt); err != nil {
				return err
			}
			if flush != nil {
				flush.Flush()
			}
		}
	}
}
