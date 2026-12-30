package media

import (
	"sync"
	"time"
)

// H.264、H.265 的 NAL 类型编号，数值来自标准，官方 H264.h、H265.h 里用到的那几个。
const (
	h264NALBP     = 1
	h264NALIDR    = 5
	h264NALSEI    = 6
	h264NALSPS    = 7
	h264NALPPS    = 8
	h264NALAUD    = 9
	h264NALFiller = 12

	h265NALIRAPFirst = 16 // BLA_W_LP
	h265NALIRAPLast  = 23 // RSV_IRAP_VCL23
	h265NALIDRLast   = 20 // IDR_N_LP，冷重放保守排除 CRA。
	h265NALVPS       = 32
	h265NALSPS       = 33
	h265NALPPS       = 34
	h265NALAUD       = 35
	h265NALSEIPrefix = 39
	h265NALSEISuffix = 40
)

// annexBStartCode 是官方 createConfigFrame 给补发的配置帧加的 4 字节起始码。
var annexBStartCode = []byte{0, 0, 0, 1}

// H264Boundary 表示入站 RTP 给出的接入单元边界；未知来源不据此推断末片。
type H264Boundary uint8

const (
	H264BoundaryUnknown H264Boundary = iota
	H264BoundaryMore
	H264BoundaryEnd
)

// Frame 是一帧媒体数据。Data 含前缀：视频通常是起始码（3 或 4 字节，Prefix 记长度），
// 也可引用已验证的 RTMP 四字节长度前缀 NAL；需 Annex-B 的输出使用 AnnexBData/AppendAnnexB。
// AAC 是 7 字节 ADTS 头；没有前缀的帧 Prefix 为 0。Data 在分发后不可修改。
type Frame struct {
	Codec          CodecID
	H264Boundary   H264Boundary `json:"-"`
	DTS            uint64
	PTS            uint64 // 为 0 表示和 DTS 相同
	Data           []byte
	Prefix         int
	Index          int             // PS 基本流或静音轨的编号，默认按编码对应的轨道类型取值。
	forceKey       bool            // 配置帧后紧跟的非关键帧强制标成关键帧，与官方 FrameCacheAble(force) 一致
	lengthPrefixed bool            // Data 引用一条已经校验长度的不可变 AVCC/HVCC NAL
	HasMP2VStamp   bool            `json:"-"` // 原始 RTP 时钟可以从 0 开始，另记是否存在。
	MP2VStamp      uint32          `json:"-"` // MP2V 录像收尾时用 90kHz 原始显示时钟修正 B 帧顺序。
	fragmented     *fragmentedNAL  // RTP分片只在实际消费时恢复连续NAL
	rtcPayloadMemo *rtcPayloadMemo // 只对不可变媒体帧环引用惰性缓存WebRTC分片。
	G711Offset     uint64          // G.711 帧前已收到的字节数，供中途开始的 RTP 打包器恢复切包位置。
	rtspOffset     uint64          // 验证过的国标PS派生RTSP专用的真实零起点增量，其他输出保持原时戳。
}

// FrameRef 只保存一份已分发帧的不可变元数据；每个订阅队列仅存引用，容量和慢端处理规则不变。
// 帧数据的切片所有权与 Frame 值分发一致，消费者通过 Value 得到独立的元数据副本。
type FrameRef struct {
	frame *Frame
}

// Value 返回帧的值副本，允许消费方局部修改时间戳或元数据而不影响其他读者。
func (r FrameRef) Value() Frame {
	if r.frame == nil {
		return Frame{}
	}
	return *r.frame
}

// TrackIndex 取帧所属的基本流编号，未指定编号的协议沿用轨道类型。
func (f Frame) TrackIndex() int {
	if f.Index != 0 {
		return f.Index
	}
	return int(f.Codec.TrackType())
}

// Payload 返回去掉前缀的数据。
func (f Frame) Payload() []byte {
	if f.fragmented != nil {
		return f.fragmented.annexB()[4:]
	}
	if f.Prefix < 0 || f.Prefix > len(f.Data) {
		return nil
	}
	return f.Data[f.Prefix:]
}

// PayloadLen 返回实际NAL载荷长度，不触发分片物化。
func (f Frame) PayloadLen() int {
	if f.fragmented != nil {
		return f.fragmented.payloadLen
	}
	if f.Prefix < 0 || f.Prefix > len(f.Data) {
		return 0
	}
	return len(f.Data) - f.Prefix
}

// AppendPayload 将原编码载荷追加到消费者的最终缓冲，分片和标准填充无需先形成完整连续NAL。
func (f Frame) AppendPayload(dst []byte) []byte {
	if f.fragmented != nil {
		return f.fragmented.appendPayload(dst)
	}
	return append(dst, f.Payload()...)
}

// AppendPayloadSpans 追加只读载荷切片头；调用方可独立保存列表，但不得修改底层媒体字节。headerSpace 必须为独占的至少2字节短头区。
func (f Frame) AppendPayloadSpans(dst [][]byte, headerSpace []byte) [][]byte {
	if f.fragmented != nil {
		return f.fragmented.appendPayloadSpans(dst, headerSpace)
	}
	if p := f.Payload(); len(p) > 0 {
		return append(dst, p)
	}
	return dst
}

// NewLengthPrefixedNAL 共享一条已校验四字节长度前缀的 H264/H265 NAL。
// 调用方持有并转移不可变的底层存储；不得在帧释放之前重用或修改。
func NewLengthPrefixedNAL(codec CodecID, dts, pts uint64, data []byte) Frame {
	return Frame{Codec: codec, DTS: dts, PTS: pts, Data: data, Prefix: 4, lengthPrefixed: true}
}

// AppendAnnexB 把帧按原有起始码语义追加；仅长度前缀引用替换为四字节起始码。
func (f Frame) AppendAnnexB(dst []byte) []byte {
	if f.fragmented != nil {
		return append(dst, f.fragmented.annexB()...)
	}
	if f.lengthPrefixed {
		dst = append(dst, annexBStartCode...)
		return append(dst, f.Payload()...)
	}
	return append(dst, f.Data...)
}

// AnnexBData 在需要真实起始码时才生成一份连续字节，其他帧保留原样。
func (f Frame) AnnexBData() []byte {
	if f.fragmented != nil {
		return f.fragmented.annexB()
	}
	if !f.lengthPrefixed {
		return f.Data
	}
	return f.AppendAnnexB(make([]byte, 0, len(f.Data)))
}

// withAnnexB 用于可能包含多 NAL 的旧拆分路径，保持原有首码及异常数据行为。
func (f Frame) withAnnexB() Frame {
	f.Data = f.AnnexBData()
	f.lengthPrefixed = false
	f.fragmented = nil
	return f
}

// singleNALWithoutSplit 表示已有单NAL边界，且按旧Annex-B扫描规则不含内部起始码。
// 对畸形输入保留原拆分及规范化，不提前物化正常的不可变NAL。
func (f Frame) singleNALWithoutSplit() bool {
	if f.fragmented != nil && f.fragmented.fillerRun {
		return true
	}
	if f.lengthPrefixed {
		return f.Prefix >= 0 && f.Prefix <= len(f.Data) && indexStartCode(f.Data, f.Prefix) < 0
	}
	return false
}

// splitSingleNAL 等价于旧拆分路径输出一个子帧，保留不可变存储但清掉原本不继承的标记。
func (f Frame) splitSingleNAL() Frame {
	f.Index, f.forceKey = 0, false
	return f
}

// nalByte 返回 NAL 单元的第 i 个字节（0 是 NAL 头），不够长返回 0。
// 官方直接读内存，短帧会读到越界数据；这里按 0 处理，不会 panic。
func (f Frame) nalByte(i int) byte {
	if f.fragmented != nil {
		if i < len(f.fragmented.preview) {
			return f.fragmented.preview[i]
		}
		return 0
	}
	p := f.Payload()
	if i >= len(p) {
		return 0
	}
	return p[i]
}

// nalType 返回 NAL 类型：H.264 取低 5 位，H.265 取第 1 到 6 位；其他编码返回 -1。
func (f Frame) nalType() int {
	switch f.Codec {
	case CodecH264:
		return int(f.nalByte(0) & 0x1F)
	case CodecH265:
		return int(f.nalByte(0)>>1) & 0x3F
	default:
		return -1
	}
}

// Decodable 判断这一帧能不能独立解码：H.264 是 1 到 5 类并且 first_mb_in_slice 起始位为 1，
// H.265 是 0 到 23 类并且 first_slice_segment_in_pic_flag 为 1，规则和官方 decodeAble 一致。
func (f Frame) Decodable() bool {
	t := f.nalType()
	switch f.Codec {
	case CodecH264:
		return t >= h264NALBP && t <= h264NALIDR && f.nalByte(1)&0x80 != 0
	case CodecH265:
		return t >= 0 && t <= h265NALIRAPLast && f.nalByte(2)&0x80 != 0
	default:
		return true
	}
}

// MP2VPictureType 线性跳过序列头与 GOP 头。同步帧和重排判断都以第一幅图像的编码类型为准。
func (f Frame) MP2VPictureType() byte {
	data := f.Payload()
	for i := 0; i+5 < len(data); i++ {
		if data[i] == 0 && data[i+1] == 0 && data[i+2] == 1 && data[i+3] == 0 {
			return data[i+5] >> 3 & 7
		}
	}
	return 0
}

// IsKey 判断是不是关键帧，规则和官方 keyFrame 一致；AV1 只看首个 OBU，VP8 和 VP9 还要验证帧同步字。
func (f Frame) IsKey() bool {
	if f.forceKey {
		return true
	}
	t := f.nalType()
	switch f.Codec {
	case CodecMP2V:
		return f.MP2VPictureType() == 1
	case CodecJPEG:
		return true
	case CodecAV1:
		return f.nalByte(0)&0x78 == 0x08
	case CodecVP8:
		data := f.Payload()
		return len(data) >= 10 && data[0]&1 == 0 && data[3] == 0x9d && data[4] == 1 && data[5] == 0x2a
	case CodecVP9:
		data := f.Payload()
		return len(data) >= 4 && data[0]&0xcc == 0x80 && data[1] == 0x49 && data[2] == 0x83 && data[3] == 0x42
	case CodecH264:
		return t == h264NALIDR && f.Decodable()
	case CodecH265:
		return t >= h265NALIRAPFirst && t <= h265NALIRAPLast && f.Decodable()
	default:
		return false
	}
}

// IsRandomAccess 仅识别真正的 H264 IDR 或 H265 BLA/IDR 首切片，不把兼容 forceKey、配置帧或 CRA 当作可独立冷启动边界。
func (f Frame) IsRandomAccess() bool {
	t := f.nalType()
	switch f.Codec {
	case CodecH264:
		return t == h264NALIDR && f.Decodable()
	case CodecH265:
		return t >= h265NALIRAPFirst && t <= h265NALIDRLast && f.Decodable()
	default:
		return false
	}
}

// IsConfig 判断是不是配置帧（SPS、PPS、VPS）。
func (f Frame) IsConfig() bool {
	t := f.nalType()
	switch f.Codec {
	case CodecH264:
		return t == h264NALSPS || t == h264NALPPS
	case CodecH265:
		return t == h265NALVPS || t == h265NALSPS || t == h265NALPPS
	default:
		return false
	}
}

// IsDroppable 判断是不是可以丢弃的帧（SEI、AUD），丢掉不影响解码。
func (f Frame) IsDroppable() bool {
	t := f.nalType()
	switch f.Codec {
	case CodecH264:
		return t == h264NALSEI || t == h264NALAUD
	case CodecH265:
		return t == h265NALAUD || t == h265NALSEIPrefix || t == h265NALSEISuffix
	default:
		return false
	}
}

// TrackInfo 是 getMediaList 里 tracks 数组一项的内容，字段含义和官方 dumpTracks 一致。
// 视频轨没有的字段（采样率等）和音频轨没有的字段（宽高等）为 0。
type TrackInfo struct {
	CodecID   CodecID
	CodecName string
	Ready     bool
	CodecType TrackType
	Frames    uint64
	Duration  int64

	SampleRate int
	Channels   int
	SampleBit  int

	Width         int
	Height        int
	KeyFrames     uint64
	FPS           float64 // 官方输出的是 double（四舍五入后的整数值），JSON 里要写成 25.0 这种形式
	GopSize       int
	GopIntervalMs int
}

// Track 是一条媒体轨道：接收帧、缓存配置、给出编码参数。
type Track interface {
	// Codec 返回编码类型。
	Codec() CodecID
	// Ready 返回轨道参数是否已经齐全（H.264 要 SPS 和 PPS，H.265 要 VPS、SPS、PPS，AAC 要配置）。
	Ready() bool
	// Input 输入一帧，返回应当继续往下游转发的帧（可能含补发的配置帧，也可能是空）。
	Input(f Frame) ([]Frame, error)
	// Info 返回 getMediaList 里这条轨道的信息。
	Info() TrackInfo
}

// BitRateTrack 是带码率的轨道：码率是推流端声明的（比如 RTMP 元数据里的 videodatarate、audiodatarate），单位 bit/s，
// 没声明时为 0。所有内置轨道都实现它；单独做成可选接口，是为了不让只关心帧的实现被迫带上码率。
type BitRateTrack interface {
	Track
	// BitRate 返回码率（bit/s），没声明时为 0。
	BitRate() int
	// SetBitRate 设置码率（bit/s）。
	SetBitRate(bps int)
}

// trackBase 是各轨道共用的部分：编码类型、码率和统计。
type trackBase struct {
	// mu 保护 H.264、H.265、AAC 的参数集、宽高、采样率等会随码流更新的字段：
	// 收包协程写，Hook 和查询接口的协程读。统计有自己的锁，加锁顺序固定为先 mu 后统计锁。
	mu      sync.Mutex
	codec   CodecID
	index   int
	bitRate int // 推流端声明的码率（bit/s），0 表示没声明
	stats   *trackStats
}

// newTrackBase 创建共用部分，now 用于 GOP 间隔计时，nil 表示系统时钟。
func newTrackBase(codec CodecID, now func() time.Time) trackBase {
	return trackBase{codec: codec, index: int(codec.TrackType()), stats: newTrackStats(now)}
}

// Codec 返回编码类型。
func (b *trackBase) Codec() CodecID {
	return b.codec
}

// TrackIndex 读取独立索引，只有类型信息的外部轨道沿用类型编号。
func TrackIndex(t Track) int {
	if indexed, ok := t.(interface{ Index() int }); ok {
		return indexed.Index()
	}
	return int(t.Codec().TrackType())
}

// Index 让各协议共享同一个来源编号，避免同编码的两路数据混合。
func (b *trackBase) Index() int { return b.index }

// SetIndex 在轨道交给复用器前设置 PS 或静音轨的非零编号，发布后保持不变。
func (b *trackBase) SetIndex(index int) { b.index = index }

// BitRate 返回推流端声明的码率（bit/s），没声明时为 0。
func (b *trackBase) BitRate() int { return b.bitRate }

// SetBitRate 记下推流端声明的码率（bit/s）；官方在轨道加入复用器之前设置它。
func (b *trackBase) SetBitRate(bps int) { b.bitRate = bps }

// forward 把一帧计入统计，并作为转发结果返回。
func (b *trackBase) forward(f Frame) Frame {
	b.stats.record(f.DTS, f.Codec.TrackType() == TrackVideo, f.IsKey(), f.IsConfig(), f.IsDroppable())
	return f
}

// baseInfo 填好各类轨道共有的字段，统计取自同一份快照。
func (b *trackBase) baseInfo(ready bool) TrackInfo {
	return b.baseInfoFrom(ready, b.stats.snapshot())
}

// baseInfoFrom 用已经取好的统计快照填共有字段，视频轨要在同一份快照里再取关键帧和 GOP，所以单独拆出来。
func (b *trackBase) baseInfoFrom(ready bool, snap statsSnapshot) TrackInfo {
	return TrackInfo{
		CodecID:   b.codec,
		CodecName: b.codec.Name(),
		Ready:     ready,
		CodecType: b.codec.TrackType(),
		Frames:    snap.frames,
		Duration:  snap.duration,
	}
}

// configFrame 生成补发的配置帧：4 字节起始码加参数集，DTS 取触发它的帧的 DTS。
func configFrame(codec CodecID, data []byte, dts uint64) Frame {
	buf := make([]byte, 0, len(annexBStartCode)+len(data))
	buf = append(buf, annexBStartCode...)
	buf = append(buf, data...)
	return Frame{Codec: codec, DTS: dts, Data: buf, Prefix: len(annexBStartCode)}
}

// startCodeLen 返回数据开头的起始码长度：00 00 00 01 是 4，00 00 01 是 3，其余是 0，和官方 prefixSize 一致。
func startCodeLen(data []byte) int {
	if len(data) < 4 || data[0] != 0 || data[1] != 0 {
		return 0
	}
	if data[2] == 0 && data[3] == 1 {
		return 4
	}
	if data[2] == 1 {
		return 3
	}
	return 0
}

// splitAnnexB 把一帧里连在一起的多个 NAL 按起始码拆开，逐个回调（子帧含自己的起始码），
// 规则和官方 splitH264 一致，包括搜索范围少看最后 3 个字节这个细节。
func splitAnnexB(data []byte, prefix int, cb func(sub []byte, prefix int)) {
	if prefix < 0 || prefix > len(data) {
		return
	}
	start := prefix
	for {
		next := indexStartCode(data, start)
		if next < 0 {
			cb(data[start-prefix:], prefix)
			return
		}
		nextPrefix := 3
		if next > 0 && data[next-1] == 0 {
			next--
			nextPrefix = 4
		}
		cb(data[start-prefix:next], prefix)
		start = next + nextPrefix
		prefix = nextPrefix
	}
}

// indexStartCode 在 data[from:] 里找 00 00 01，只在 i 小于 剩余长度-3 的范围内找（官方 memfind 的写法）。
func indexStartCode(data []byte, from int) int {
	n := len(data) - from
	for i := 0; i < n-3; i++ {
		if data[from+i] == 0 && data[from+i+1] == 0 && data[from+i+2] == 1 {
			return from + i
		}
	}
	return -1
}

// RTSPFrame 返回用于派生RTSP的帧副本。
func (f Frame) RTSPFrame() Frame {
	if f.rtspOffset == 0 {
		return f
	}
	if f.PTS == 0 {
		f.PTS = f.DTS
	}
	f.DTS += f.rtspOffset
	f.PTS += f.rtspOffset
	f.rtspOffset = 0
	return f
}
