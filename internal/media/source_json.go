package media

// JSON 返回这路流在 getMediaList、getMediaInfo 里的对象，字段名和类型与官方 makeMediaSourceJson 一致。
// withLoss 为真时每条轨道多一个 loss 字段（丢包率）：官方只有在流所属线程里生成时才有，
// getMediaInfo 总是有，getMediaList 取决于线程，所以由调用方决定。
func (s *Source) JSON(withLoss bool) map[string]any {
	if withLoss {
		return s.json(s.LossRate)
	}
	return s.json(nil)
}

// RegistJSON 返回 on_stream_changed 注册通知里的流对象。官方在流所属线程里生成通知时带 loss：
// 国标推流和 WebRTC 推流的注册都发生在收流线程里，其余来源没有。WebRTC 推流的注册发生在第一个包
// 被统计之前，RTSP 拉流代理则只是读当前累计值，这两类来源实现 RegistLossRater；其余按来源类型决定。
func (s *Source) RegistJSON() map[string]any {
	origin := s.getOrigin()
	if r, ok := origin.(RegistLossRater); ok && r.RegistLoss() {
		return s.json(func(kind TrackType) float32 { return r.RegistLossRate(kind, s.schema) })
	}
	return s.JSON(s.OriginType() == OriginRTPPush)
}

// json 生成流对象；loss 为 nil 时轨道里没有 loss 字段，否则用它取每类轨道的丢包率。
func (s *Source) json(loss func(TrackType) float32) map[string]any {
	t := s.tuple
	item := map[string]any{
		"schema": s.schema, "vhost": t.Vhost, "app": t.App, "stream": t.Stream, "params": t.Params,
		"createStamp": s.CreateStamp(), "aliveSecond": s.AliveSecond(),
		"bytesSpeed": s.BytesSpeed(TrackInvalid), "totalBytes": s.TotalBytes(TrackInvalid),
		"readerCount": s.ReaderCount(), "totalReaderCount": s.TotalReaderCount(),
		"originType": int(s.OriginType()), "originTypeStr": s.OriginType().String(), "originUrl": s.OriginURL(),
		"isRecordingMP4": s.IsRecording(RecordMP4), "isRecordingHLS": s.IsRecording(RecordHLS),
		"originSock": sockJSON(s.OriginSock()),
		"tracks":     s.tracksJSON(loss),
	}
	return item
}

// sockJSON 把连接信息转成对象；没有连接时是 nil（输出 null）。
func sockJSON(si *SockInfo) any {
	if si == nil {
		return nil
	}
	return map[string]any{
		"peer_ip": si.PeerIP, "peer_port": int(si.PeerPort),
		"local_ip": si.LocalIP, "local_port": int(si.LocalPort), "identifier": si.Identifier,
	}
}

// tracksJSON 返回所有轨道（含未就绪）的数组。丢包率按官方规则：-1 表示这一类取不到，沿用上一条取到的值。
// 官方把 codec_type（0 视频、1 音频）当成编码 ID 去换轨道类型，0（H264）和 1（H265）都换成视频，
// 所以音频轨道取到的是视频的丢包率（实测 getMediaInfo 里两条轨道的 loss 相同），这里照旧。
func (s *Source) tracksJSON(lossOf func(TrackType) float32) []any {
	out := []any{}
	lastLoss := float64(unknownLossRate)
	for _, tr := range s.Tracks(false) {
		info := tr.Info()
		obj := TrackJSON(info)
		if lossOf != nil {
			loss := float64(lossOf(CodecID(info.CodecType).TrackType()))
			if loss == unknownLossRate {
				loss = lastLoss
			} else {
				lastLoss = loss
			}
			obj["loss"] = loss
		}
		out = append(out, obj)
	}
	return out
}

// TrackJSON 把轨道信息转成 tracks 数组里的一项，字段按官方 dumpTracks：
// 公共字段 codec_id、codec_id_name、ready、codec_type、frames、duration，
// 音频再加 sample_rate、channels、sample_bit，视频再加 width、height、key_frames、fps、gop_size、gop_interval_ms。
// fps 在 TrackInfo 里已经按官方规则（低帧率时用 GOP 反推）四舍五入过。
func TrackJSON(info TrackInfo) map[string]any {
	obj := map[string]any{
		"codec_id": int(info.CodecID), "codec_id_name": info.CodecName, "ready": info.Ready,
		"codec_type": int(info.CodecType), "frames": info.Frames, "duration": info.Duration,
	}
	switch info.CodecType {
	case TrackAudio:
		obj["sample_rate"], obj["channels"], obj["sample_bit"] = info.SampleRate, info.Channels, info.SampleBit
	case TrackVideo:
		obj["width"], obj["height"], obj["key_frames"] = info.Width, info.Height, info.KeyFrames
		obj["fps"], obj["gop_size"], obj["gop_interval_ms"] = info.FPS, info.GopSize, info.GopIntervalMs
	}
	return obj
}
