// Package mpegps 实现 MPEG-2 节目流（PS，国标 GB28181 的媒体封装）的解复用和复用。
//
// 对外效果以官方版 ZLMediaKit 实际使用的 libmpeg 为准：包括海康、大华设备的兼容处理
// （PES 长度为 0、PSM 缺失时按内容推断视频编码、G711 里装 ADTS 的 AAC），
// 以及上游在畸形输入下的各种“静默丢弃”行为。
package mpegps

// 节目流映射（PSM）里的流类型（stream_type），只列出解复用和复用用到的。
const (
	StreamReserved  = 0x00
	StreamMPEG1     = 0x01
	StreamMPEG2     = 0x02
	StreamMPEG4     = 0x10
	StreamAAC       = 0x0F
	StreamH264      = 0x1B
	StreamH265      = 0x24
	StreamH266      = 0x33
	StreamVP8       = 0x9D
	StreamVP9       = 0x9E
	StreamAV1       = 0x9F
	StreamMP3       = 0x04
	StreamAudioMP1  = 0x03
	StreamAAC4      = 0x1C
	StreamAACLATM   = 0x11
	StreamAC3       = 0x81
	StreamEAC3      = 0x87
	StreamDTS       = 0x8A
	StreamG711A     = 0x90
	StreamG711U     = 0x91
	StreamG722      = 0x92
	StreamG723      = 0x93
	StreamG729      = 0x99
	StreamOpus      = 0x9C
	StreamSVACVideo = 0x80
	StreamSVACAudio = 0x9B
	streamVC1       = 0xEA
	streamDirac     = 0xD1
	streamCAVS      = 0x42
	streamAVS3      = 0xD4
)

// PES 的流编号（stream_id）和 PS 里的特殊起始码，只保留用到的。
const (
	sidExtension = 0xB7 // 系统头里的扩展流标记
	sidEnd       = 0xB9 // 节目流结束码
	sidPack      = 0xBA // pack 起始码
	sidSystem    = 0xBB // 系统头
	sidPSM       = 0xBC // 节目流映射
	sidPrivate1  = 0xBD
	sidPadding   = 0xBE
	sidPrivate2  = 0xBF
	sidAudio     = 0xC0 // 音频流 110x xxxx
	sidVideo     = 0xE0 // 视频流 1110 xxxx
	sidECM       = 0xF0
	sidEMM       = 0xF1
	sidDSMCC     = 0xF2
	sidH222E     = 0xF8
	sidExtend    = 0xFD // extended_stream_id
	sidPSD       = 0xFF // 节目流目录
)

// 输出包的标志位。
const (
	// FlagIDR 表示这一帧是视频关键帧。
	FlagIDR = 0x0001
	// FlagPacketCorrupt 表示这一包丢过数据。
	FlagPacketCorrupt = 0x2000
	// FlagWithAUD 表示 H.264/H.265 帧自带 AUD，复用时不用再补。
	FlagWithAUD = 0x8000
)

// 视频帧里 VCL（视频编码层）NAL 的状态，用来判断一帧是否结束。
const (
	vclNone = iota
	vclIDR
	vclP
	vclCorrupt
)

// noValue 是“没有时间戳”的占位值，与上游 PTS_NO_VALUE 相同。
const noValue = int64(-1 << 63)

// 解复用器的资源上限，数值与上游一致。
const (
	// bufferInit 是暂存缓冲的初始容量。
	bufferInit = 256
	// bufferMax 是暂存缓冲允许增长到的上限，超过返回 ErrTooBig。
	bufferMax = 512 * 1024
	// bufferInc 是暂存缓冲每次扩容多留的余量。
	bufferInc = 8000
	// packetMax 是单个输出包能累积的字节上限（10MB），超过返回 ErrInvalid。
	packetMax = 10 * 1024 * 1024
	// maxStreams 是 PSM 里最多记录的流数量。
	maxStreams = 16
)

// PES 头解析的三种结果，与上游 MPEG_ERROR_* 的取值一致（0 表示数据不够）。
const (
	needMore = 0
	parseOK  = 1
	invalid  = 2
)
