package webrtc

import (
	"log/slog"

	"github.com/gowvp/go-zlmediakit/internal/media"
	pion "github.com/pion/webrtc/v4"
)

// bindDataChannels 在协商前注册回调。每条通道独立回显，广播只交给 WebRtcPlayer.cpp 指定的零号通道。
func (m *Manager) bindDataChannels(p *player) {
	p.pc.OnDataChannel(func(dc *pion.DataChannel) {
		if id := dc.ID(); id != nil && *id == 0 {
			m.channels.Store(dc, p.src)
			dc.OnClose(func() { m.channels.Delete(dc) })
		}
		dc.OnMessage(func(msg pion.DataChannelMessage) {
			if p.push != nil && p.push.dataOnly {
				select {
				case p.alive <- struct{}{}:
				default:
				}
			}
			if !m.cfg.Snapshot().Bool(KeyDatachannelEcho) {
				return
			}
			var err error
			if msg.IsString {
				err = dc.SendText(string(msg.Data))
			} else {
				err = dc.Send(msg.Data)
			}
			if err != nil {
				slog.Debug("数据通道回显失败", "err", err)
			}
		})
	})
}

// BroadcastMessage 按媒体源实例匹配所有零号数据通道，防止同名流重建后串流，时间复杂度 O(连接数)。
func (m *Manager) BroadcastMessage(src *media.Source, msg string) {
	m.channels.Range(func(key, value any) bool {
		dc := key.(*pion.DataChannel)
		if value == src && dc.ReadyState() == pion.DataChannelStateOpen {
			if err := dc.SendText(msg); err != nil {
				slog.Debug("数据通道广播失败", "err", err)
			}
		}
		return true
	})
}
