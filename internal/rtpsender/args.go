// Package rtpsender 实现 GB28181 等场景下的 RTP 外发客户端，行为和官方 RtpSender 一致。
package rtpsender

import "github.com/gowvp/go-zlmediakit/internal/rtpserver"

// DataType 是外发 RTP 的负载封装类型，对应官方 SendRtpArgs::DataType。
type DataType int

const (
	DataES DataType = 0 // ES 原始码流
	DataPS DataType = 1 // PS 封装
	DataTS DataType = 2 // MPEG-TS 封装
)

// ConType 是连接建立方式，对应官方 SendRtpArgs::ConType。
type ConType int

const (
	ConTCPActive  ConType = 0 // TCP 主动连对端
	ConUDPActive  ConType = 1 // UDP 主动发送到对端
	ConTCPPassive ConType = 2 // TCP 被动等待对端连入
	ConUDPPassive ConType = 3 // UDP 被动等打洞包
	ConVoiceTalk  ConType = 4 // 语音对讲：复用收流套接字
)

// Args 是开始外发时的全部参数，字段与官方 MediaSourceEvent::SendRtpArgs 对齐。
type Args struct {
	// G711Duration 设置国标语音的每包时长，单位为毫秒。
	G711Duration uint32
	// Return 在同一条外发连接上收取反向媒体，只有指定 recv_stream_id 时才启用。
	Return   *rtpserver.Manager
	DataType DataType
	ConType  ConType

	OnlyAudio             bool
	PayloadType           uint8
	SSRCMultiSend         bool
	SSRC                  string
	SrcPort               uint16
	DstPort               uint16
	DstURL                string
	UDPRtcpTimeout        bool
	CloseDelayMs          uint32
	RtcpTimeoutMs         uint32
	RtcpSendMs            uint32
	RecvStreamID          string
	RecvStreamApp         string
	RecvStreamVhost       string
	EnableOriginRecvLimit bool

	// ListenIP 绑定本地地址时用，为空则按 general.listen_ip。
	ListenIP string
	// VideoMTU、AudioMTU 来自 config.ini [rtp]；零值时套默认值。
	VideoMTU int
	AudioMTU int
	// H264StapA、LowLatency 对应 [rtp] 的 h264_stap_a、lowLatency。
	H264StapA  bool
	LowLatency bool
}

// defaultCloseDelayMs 是被动模式、TCP 主动连接未指定 close_delay_ms 时的默认等待毫秒数。
const defaultCloseDelayMs = 5000

// closeDelay 返回有效的被动/连接超时毫秒数。
func (a Args) closeDelay() int {
	if a.CloseDelayMs > 0 {
		return int(a.CloseDelayMs)
	}
	return defaultCloseDelayMs
}
