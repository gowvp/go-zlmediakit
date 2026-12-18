package media

import (
	"github.com/gowvp/go-zlmediakit/internal/config"
)

const (
	// protocolPrefix 是 config.ini 里转协议选项所在章节的键前缀。
	protocolPrefix = "protocol."
	// defaultMaxTrack 是轨道个数上限的默认值，配置文件里没有这一项。
	defaultMaxTrack = 2
)

// 时间戳修正方式，数值和官方 protocol.modify_stamp 一致。
const (
	ModifyStampOff      = 0 // 采用源视频流的绝对时间戳，不做任何改变
	ModifyStampSystem   = 1 // 采用接收数据时的系统时间戳（有平滑处理）
	ModifyStampRelative = 2 // 采用源时间戳的相对增长量，做跳跃和回退矫正
)

// ProtocolOption 是一路流的转协议选项：默认值来自 config.ini 的 [protocol] 章节，
// 推流鉴权 Hook（on_publish）的响应可以逐项覆盖。字段名对应配置键（去掉 protocol. 前缀）。
type ProtocolOption struct {
	ModifyStamp    int
	EnableAudio    bool
	AddMuteAudio   bool
	AutoClose      bool
	ContinuePushMS uint32
	PacedSenderMS  uint32

	EnableHLS     bool
	EnableHLSFMP4 bool
	EnableMP4     bool
	EnableRTSP    bool
	EnableRTMP    bool
	EnableTS      bool
	EnableFMP4    bool

	HLSDemand  bool
	RTSPDemand bool
	RTMPDemand bool
	TSDemand   bool
	FMP4Demand bool

	MP4AsPlayer  bool
	MP4MaxSecond uint64
	MP4SavePath  string
	HLSSavePath  string

	StreamReplace string
	MaxTrack      uint64
}

// NewProtocolOption 用配置快照里的 protocol.* 创建选项。配置里没有的键保持零值（max_track 默认 2），
// 和官方版一样：默认值由配置模块登记，这里不再重复一份。
func NewProtocolOption(snap *config.Snapshot) ProtocolOption {
	o := ProtocolOption{MaxTrack: defaultMaxTrack}
	o.load(optionLoader{args: optionArgsFromSnapshot(snap), keepEmpty: true})
	return o
}

// optionArgsFromSnapshot 取出配置快照里 protocol. 开头的键，去掉前缀后返回。
func optionArgsFromSnapshot(snap *config.Snapshot) map[string]string {
	args := map[string]string{}
	for k, v := range snap.All() {
		if name, ok := trimPrefix(k, protocolPrefix); ok {
			args[name] = v
		}
	}
	return args
}

// trimPrefix 去掉前缀，返回是否带有这个前缀。
func trimPrefix(s, prefix string) (string, bool) {
	if len(s) >= len(prefix) && s[:len(prefix)] == prefix {
		return s[len(prefix):], true
	}
	return s, false
}

// Load 用键值对覆盖选项（用于推流鉴权 Hook 响应）。值为空串的键被忽略，表示「不覆盖」；
// 数值和布尔值的读取规则和配置文件一致（比如布尔值只有 0、1、true、false 有效）。
func (o *ProtocolOption) Load(args map[string]string) {
	o.load(optionLoader{args: args})
}

// optionLoader 是一批待读取的键值对。keepEmpty 为真时，存在但为空串的键也会生效（配置文件里写了空值就是空值）。
type optionLoader struct {
	args      map[string]string
	keepEmpty bool
}

// get 返回键的值，以及这个键是否应该生效。
func (l optionLoader) get(key string) (string, bool) {
	v, ok := l.args[key]
	return v, ok && (v != "" || l.keepEmpty)
}

// load 按键逐项读取选项。
func (o *ProtocolOption) load(args optionLoader) {
	setInt(args, "modify_stamp", &o.ModifyStamp, config.Int)
	setBool(args, "enable_audio", &o.EnableAudio)
	setBool(args, "add_mute_audio", &o.AddMuteAudio)
	setBool(args, "auto_close", &o.AutoClose)
	setInt(args, "continue_push_ms", &o.ContinuePushMS, config.Uint32)
	setInt(args, "paced_sender_ms", &o.PacedSenderMS, config.Uint32)
	setBool(args, "enable_hls", &o.EnableHLS)
	setBool(args, "enable_hls_fmp4", &o.EnableHLSFMP4)
	setBool(args, "enable_mp4", &o.EnableMP4)
	setBool(args, "enable_rtsp", &o.EnableRTSP)
	setBool(args, "enable_rtmp", &o.EnableRTMP)
	setBool(args, "enable_ts", &o.EnableTS)
	setBool(args, "enable_fmp4", &o.EnableFMP4)
	setBool(args, "hls_demand", &o.HLSDemand)
	setBool(args, "rtsp_demand", &o.RTSPDemand)
	setBool(args, "rtmp_demand", &o.RTMPDemand)
	setBool(args, "ts_demand", &o.TSDemand)
	setBool(args, "fmp4_demand", &o.FMP4Demand)
	setBool(args, "mp4_as_player", &o.MP4AsPlayer)
	setInt(args, "mp4_max_second", &o.MP4MaxSecond, config.Uint64)
	setString(args, "mp4_save_path", &o.MP4SavePath)
	setString(args, "hls_save_path", &o.HLSSavePath)
	setString(args, "stream_replace", &o.StreamReplace)
	setInt(args, "max_track", &o.MaxTrack, config.Uint64)
}

// setBool 在键应该生效时按配置规则解析布尔值。
func setBool(args optionLoader, key string, dst *bool) {
	if v, ok := args.get(key); ok {
		*dst = config.Bool(v)
	}
}

// setInt 在键应该生效时用 conv 解析数值。
func setInt[T any](args optionLoader, key string, dst *T, conv func(string) T) {
	if v, ok := args.get(key); ok {
		*dst = conv(v)
	}
}

// setString 在键应该生效时覆盖字符串。
func setString(args optionLoader, key string, dst *string) {
	if v, ok := args.get(key); ok {
		*dst = v
	}
}
