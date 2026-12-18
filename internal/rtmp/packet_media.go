package rtmp

// NewForwardedPacket 创建由媒体源生成、播放会话转发的音视频包；块流 ID 与官方转发时一致。
func NewForwardedPacket(typ uint8, payload []byte, ts uint32) *Packet {
	p := &Packet{Type: typ, Timestamp: ts, Stream: streamMedia, Payload: payload}
	switch typ {
	case TypeAudio:
		p.ChunkID = chunkAudio
	case TypeVideo:
		p.ChunkID = chunkVideo
	}
	return p
}

// NewDataPacket 创建 onMetaData 等数据消息包，块流 ID 与协议层发送元数据时一致。
func NewDataPacket(payload []byte) *Packet {
	return &Packet{Type: TypeData, Stream: streamMedia, ChunkID: chunkRequestAfter, Payload: payload}
}
