package webapi

import "github.com/gowvp/go-zlmediakit/internal/traffic"

func (c *call) getTrafficStats() error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	snap := c.api.opts.Media.Traffic.Snapshot()
	data := make([]any, 0, len(snap.Data))
	for _, s := range snap.Data {
		data = append(data, map[string]any{"vhost": s.Key.Vhost, "app": s.Key.App, "stream": s.Key.Stream, "generation": s.Generation, "createdAt": s.CreatedAt, "updatedAt": s.UpdatedAt, "inboundBytes": s.InboundBytes, "outboundBytes": s.OutboundBytes, "activeSessions": s.ActiveSessions})
	}
	c.val["epoch"] = snap.Epoch
	c.val["sampledAt"] = snap.SampledAt
	c.val["retentionSeconds"] = uint64(traffic.Retention.Seconds())
	c.val["coverage"] = map[string]any{"protocols": []string{"rtmp", "rtsp-unicast", "gb-rtp", "http-live", "webrtc", "hls", "rtsp-proxy-tcp", "rtsp-proxy-udp", "rtmp-proxy", "http-proxy"}, "unsupported": []string{"webrtc-proxy", "rtsp-proxy-multicast", "rtp-sender", "multicast", "webrtc-talk-room", "stream-remap"}, "evictions": snap.Evictions}
	c.val["data"] = data
	return nil
}
