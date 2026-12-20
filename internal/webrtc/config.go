package webrtc

import (
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/media"
	pion "github.com/pion/webrtc/v4"
)

// Settings 承载 [rtc] 配置快照，以及尚无法映射到 pion 的内部调优项（见 docs/deviations.md C 级）。
type Settings struct {
	SignalingPort        uint16
	SignalingSSLPort     uint16
	IcePort              uint16
	IceTCPPort           uint16
	EnableTurn           bool
	IceTransportPolicy   int // 0 不限制，1 仅 relay，2 仅 P2P
	IceSessionTimeoutSec uint32
	IceUfrag             string
	IcePwd               string
	DatachannelEcho      bool
	MaxStunRetry         uint32
	PortRange            string
	TimeoutSec           uint32
	ExternIP             string
	Interfaces           string
	Port                 uint16
	TCPPort              uint16
	RembBitRate          uint64
	PreferredCodecA      []string
	PreferredCodecV      []string
	StartBitrate         uint64
	MaxBitrate           uint64
	MinBitrate           uint64
	PreferredTCP         bool
	// 信令提供的候选只在当前会话的 SDP 中公布，不改变监听端口。
	candidates []iceCandidate

	// 以下键在 getServerConfig/setServerConfig 中保留默认值，由后续 RTP/NACK 层消费。
	MaxRtpCacheMS       uint32
	MaxRtpCacheSize     uint32
	NackMaxSize         uint32
	NackMaxMS           uint32
	JitterAudioMaxCache uint32
	JitterAudioMaxJump  uint32
	JitterAudioMaxMS    uint32
	NackMaxCount        uint32
	NackIntervalRatio   float64
	NackRtpSize         uint32
	NackAudioRtpSize    uint32
	BFilter             bool
}

// LoadSettings 从配置快照读取 [rtc] 全部键；解析规则与官方 GET_CONFIG 一致（布尔、端口、浮点格式见 config 包）。
func LoadSettings(snap *config.Snapshot) Settings {
	return Settings{
		SignalingPort:        snap.Uint16(KeySignalingPort),
		SignalingSSLPort:     snap.Uint16(KeySignalingSSLPort),
		IcePort:              snap.Uint16(KeyIcePort),
		IceTCPPort:           snap.Uint16(KeyIceTCPPort),
		EnableTurn:           snap.Bool(KeyEnableTurn),
		IceTransportPolicy:   snap.Int(KeyIceTransportPolicy),
		IceSessionTimeoutSec: snap.Uint32(KeyIceSessionTimeoutSec),
		IceUfrag:             snap.Get(KeyIceUfrag),
		IcePwd:               snap.Get(KeyIcePwd),
		DatachannelEcho:      snap.Bool(KeyDatachannelEcho),
		MaxStunRetry:         snap.Uint32(KeyMaxStunRetry),
		PortRange:            snap.Get(KeyPortRange),
		TimeoutSec:           snap.Uint32(KeyTimeoutSec),
		ExternIP:             snap.Get(KeyExternIP),
		Interfaces:           snap.Get(KeyInterfaces),
		Port:                 snap.Uint16(KeyPort),
		TCPPort:              snap.Uint16(KeyTCPPort),
		RembBitRate:          snap.Uint64(KeyRembBitRate),
		PreferredCodecA:      ParseCodecList(snap.Get(KeyPreferredCodecA)),
		PreferredCodecV:      ParseCodecList(snap.Get(KeyPreferredCodecV)),
		StartBitrate:         snap.Uint64(KeyStartBitrate),
		MaxBitrate:           snap.Uint64(KeyMaxBitrate),
		MinBitrate:           snap.Uint64(KeyMinBitrate),
		MaxRtpCacheMS:        snap.Uint32(KeyMaxRtpCacheMS),
		MaxRtpCacheSize:      snap.Uint32(KeyMaxRtpCacheSize),
		NackMaxSize:          snap.Uint32(KeyNackMaxSize),
		NackMaxMS:            snap.Uint32(KeyNackMaxMS),
		JitterAudioMaxCache:  snap.Uint32(KeyJitterAudioMaxCache),
		JitterAudioMaxJump:   snap.Uint32(KeyJitterAudioMaxJump),
		JitterAudioMaxMS:     snap.Uint32(KeyJitterAudioMaxMS),
		NackMaxCount:         snap.Uint32(KeyNackMaxCount),
		NackIntervalRatio:    snap.Float64(KeyNackIntervalRatio),
		NackRtpSize:          snap.Uint32(KeyNackRtpSize),
		NackAudioRtpSize:     snap.Uint32(KeyNackAudioRtpSize),
		BFilter:              snap.Bool(KeyBFilter),
		PreferredTCP:         snap.Bool(KeyPreferredTCP),
	}
}

// ParseCodecList 按官方 toCodecArray 规则拆分逗号分隔的编码名，过滤未知编码名。
func ParseCodecList(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if media.CodecByName(p) != media.CodecInvalid {
			out = append(out, strings.ToUpper(p))
		}
	}
	return out
}

// ResolveExternIPs 解析 externIP：逗号分隔，支持以 $ 开头的环境变量（与官方 pull/1786 一致）。
func (s Settings) ResolveExternIPs() []string {
	return resolveIPList(s.ExternIP)
}

// ResolveInterfaces 解析 interfaces 配置中的网卡名列表。
func (s Settings) ResolveInterfaces() []string {
	if strings.TrimSpace(s.Interfaces) == "" {
		return nil
	}
	return resolveIPList(s.Interfaces)
}

// resolveIPList 解析逗号分隔列表，支持 $ENV 展开，供 externIP 与 interfaces 共用。
func resolveIPList(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if strings.HasPrefix(part, "$") {
			if v := os.Getenv(strings.TrimPrefix(part, "$")); v != "" {
				out = append(out, strings.TrimSpace(v))
			}
			continue
		}
		out = append(out, part)
	}
	return out
}

// PortRangeBounds 解析 port_range=min-max，解析失败时返回 0,0。
func (s Settings) PortRangeBounds() (min, max uint16) {
	a, b, ok := strings.Cut(strings.TrimSpace(s.PortRange), "-")
	if !ok {
		return 0, 0
	}
	lo, err1 := strconv.ParseUint(strings.TrimSpace(a), 10, 16)
	hi, err2 := strconv.ParseUint(strings.TrimSpace(b), 10, 16)
	if err1 != nil || err2 != nil || lo > hi {
		return 0, 0
	}
	return uint16(lo), uint16(hi)
}

// ApplySettingEngine 把能映射到 pion 的网络/ICE 选项写入 SettingEngine；内部队列类键不落这里。
func (s Settings) ApplySettingEngine(se *pion.SettingEngine) error {
	// 官方 RtcConfigure 默认 ice_lite=true，应答 SDP 带 a=ice-lite。
	se.SetLite(true)

	if lo, hi := s.PortRangeBounds(); lo != 0 && hi != 0 {
		if err := se.SetEphemeralUDPPortRange(lo, hi); err != nil {
			return err
		}
	}

	if ips := s.ResolveExternIPs(); len(ips) > 0 {
		se.SetNAT1To1IPs(ips, pion.ICECandidateTypeHost)
	}

	if ifaces := s.ResolveInterfaces(); len(ifaces) > 0 {
		allowed := make(map[string]struct{}, len(ifaces))
		for _, n := range ifaces {
			allowed[n] = struct{}{}
		}
		se.SetInterfaceFilter(func(name string) bool {
			_, ok := allowed[name]
			return ok
		})
	}

	se.SetNetworkTypes(iceNetworkTypes(s.IceTransportPolicy, s.PreferredTCP))

	if s.IceSessionTimeoutSec > 0 {
		d := time.Duration(s.IceSessionTimeoutSec) * time.Second
		se.SetICETimeouts(d, d*2, d/2)
	}

	if s.IceUfrag != "" && s.IcePwd != "" {
		se.SetICECredentials(s.IceUfrag, s.IcePwd)
	}

	return nil
}

// iceNetworkTypes 按 iceTransportPolicy 与 preferred_tcp 决定 pion 启用的传输类型列表。
func iceNetworkTypes(policy int, preferTCP bool) []pion.NetworkType {
	switch policy {
	case 1: // 仅 relay
		return []pion.NetworkType{pion.NetworkTypeTCP4, pion.NetworkTypeTCP6, pion.NetworkTypeUDP4, pion.NetworkTypeUDP6}
	case 2: // 仅 P2P，不含 relay
		if preferTCP {
			return []pion.NetworkType{pion.NetworkTypeTCP4, pion.NetworkTypeTCP6, pion.NetworkTypeUDP4, pion.NetworkTypeUDP6}
		}
		return []pion.NetworkType{pion.NetworkTypeUDP4, pion.NetworkTypeUDP6, pion.NetworkTypeTCP4, pion.NetworkTypeTCP6}
	default:
		if preferTCP {
			return []pion.NetworkType{pion.NetworkTypeTCP4, pion.NetworkTypeTCP6, pion.NetworkTypeUDP4, pion.NetworkTypeUDP6}
		}
		return []pion.NetworkType{pion.NetworkTypeUDP4, pion.NetworkTypeUDP6, pion.NetworkTypeTCP4, pion.NetworkTypeTCP6}
	}
}
