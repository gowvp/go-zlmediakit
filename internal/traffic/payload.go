package traffic

// Payload 给新增查询和回调统一生成累计快照，不修改旧协议接口的结构。
func (s Snapshot) Payload() map[string]any {
	data := make([]any, 0, len(s.Data))
	for _, row := range s.Data {
		data = append(data, map[string]any{"vhost": row.Key.Vhost, "app": row.Key.App, "stream": row.Key.Stream, "generation": row.Generation, "createdAt": row.CreatedAt, "updatedAt": row.UpdatedAt, "inboundBytes": row.InboundBytes, "outboundBytes": row.OutboundBytes, "activeSessions": row.ActiveSessions})
	}
	return map[string]any{
		"enabled": s.Enabled, "epoch": s.Epoch, "sampledAt": s.SampledAt,
		"retentionSeconds": uint64(Retention.Seconds()), "data": data,
		"coverage": map[string]any{"protocols": []string{"rtmp", "rtsp-unicast", "gb-rtp", "http-live", "webrtc", "hls", "rtsp-proxy-tcp", "rtsp-proxy-udp", "rtmp-proxy", "http-proxy"}, "unsupported": []string{"webrtc-proxy", "rtsp-proxy-multicast", "rtp-sender", "multicast", "webrtc-talk-room", "stream-remap"}, "evictions": s.Evictions},
	}
}
