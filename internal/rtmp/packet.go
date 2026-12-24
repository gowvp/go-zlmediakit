package rtmp

// 音视频消息里用到的编码标识和包类型，来自 FLV 规范和各家的 RTMP 扩展。
const (
	// frameTypeKey 是视频首字节高 4 位里表示关键帧的取值。
	frameTypeKey = 1

	// videoCodecH264 和 videoCodecH265 是传统（非扩展头）视频包里 H.264、H.265 的编码号。
	videoCodecH264 = 7
	videoCodecH265 = 12

	// audioCodecExHeader 是音频首字节高 4 位里表示“扩展头”的编码号；audioCodecAAC 是 AAC 的编码号。
	audioCodecExHeader = 9
	audioCodecAAC      = 10

	// packetSequenceStart 是扩展头里表示“序列头”的包类型；configHeader 是 AAC、H.264、H.265 传统包第二个字节里表示“配置头”的取值。
	packetSequenceStart = 0
	configHeader        = 0
)

// Packet 是一个音视频或数据消息，推流时从连接里读出来交给媒体源，播放时从媒体源取出来发给播放器。
type Packet struct {
	Type      uint8  // 消息类型：TypeAudio、TypeVideo 或 TypeData
	rawVideo  bool   // 原生推流解析后的完整只读视频消息，可在裸TCP转发中直接借用。
	Timestamp uint32 // 绝对时间戳，单位毫秒
	Stream    uint32 // 消息流 ID，音视频固定为 1
	ChunkID   uint32 // 转发数据消息时使用的块流 ID（音视频由服务端按类型固定分配）
	Payload   []byte // 连续消息体；派生分段包使用 PayloadBytes/PayloadLen
	segmented *segmentedBody
}

// IsVideoKeyFrame 判断这个包是不是视频关键帧；扩展头（首字节最高位为 1）的帧类型只有 3 位。
func (p *Packet) IsVideoKeyFrame() bool {
	if p.Type != TypeVideo || p.PayloadLen() < 1 {
		return false
	}
	b := p.payloadFirst(0)
	if b>>7 != 0 {
		return (b>>4)&0x07 == frameTypeKey
	}
	return b>>4 == frameTypeKey
}

// IsConfigFrame 判断这个包是不是编码配置帧（AAC 的 AudioSpecificConfig、H.264/H.265 的 SPS/PPS 等）：
// 配置帧要单独保存，新的播放器开播时先收到它们才能解码。
func (p *Packet) IsConfigFrame() bool {
	switch p.Type {
	case TypeAudio:
		return p.isAudioConfig()
	case TypeVideo:
		return p.isVideoConfig()
	}
	return false
}

// isAudioConfig 判断音频包是不是配置帧：AAC 看第二个字节，扩展头看低 4 位的包类型。
func (p *Packet) isAudioConfig() bool {
	if p.PayloadLen() < 1 {
		return false
	}
	switch p.payloadFirst(0) >> 4 {
	case audioCodecAAC:
		return p.PayloadLen() >= 2 && p.payloadFirst(1) == configHeader
	case audioCodecExHeader:
		return p.payloadFirst(0)&0x0f == packetSequenceStart
	}
	return false
}

// isVideoConfig 判断视频包是不是配置帧：必须是关键帧；扩展头看低 4 位的包类型，H.264/H.265 看第二个字节。
func (p *Packet) isVideoConfig() bool {
	if !p.IsVideoKeyFrame() {
		return false
	}
	b := p.payloadFirst(0)
	if b>>7 != 0 {
		return b&0x0f == packetSequenceStart
	}
	codec := b & 0x0f
	if codec != videoCodecH264 && codec != videoCodecH265 {
		return false
	}
	return p.PayloadLen() >= 2 && p.payloadFirst(1) == configHeader
}
