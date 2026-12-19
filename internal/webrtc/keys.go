package webrtc

// [rtc] 章节的全部配置键，与 conf/config.ini 和官方 mINI 默认值一一对应。
const (
	KeySignalingPort        = "rtc.signalingPort"
	KeySignalingSSLPort     = "rtc.signalingSslPort"
	KeyIcePort              = "rtc.icePort"
	KeyIceTCPPort           = "rtc.iceTcpPort"
	KeyEnableTurn           = "rtc.enableTurn"
	KeyIceTransportPolicy   = "rtc.iceTransportPolicy"
	KeyIceSessionTimeoutSec = "rtc.iceSessionTimeoutSec"
	KeyIceUfrag             = "rtc.iceUfrag"
	KeyIcePwd               = "rtc.icePwd"
	KeyDatachannelEcho      = "rtc.datachannel_echo"
	KeyMaxStunRetry         = "rtc.max_stun_retry"
	KeyPortRange            = "rtc.port_range"
	KeyTimeoutSec           = "rtc.timeoutSec"
	KeyExternIP             = "rtc.externIP"
	KeyInterfaces           = "rtc.interfaces"
	KeyPort                 = "rtc.port"
	KeyTCPPort              = "rtc.tcpPort"
	KeyRembBitRate          = "rtc.rembBitRate"
	KeyPreferredCodecA      = "rtc.preferredCodecA"
	KeyPreferredCodecV      = "rtc.preferredCodecV"
	KeyStartBitrate         = "rtc.start_bitrate"
	KeyMaxBitrate           = "rtc.max_bitrate"
	KeyMinBitrate           = "rtc.min_bitrate"
	KeyMaxRtpCacheMS        = "rtc.maxRtpCacheMS"
	KeyMaxRtpCacheSize      = "rtc.maxRtpCacheSize"
	KeyNackMaxSize          = "rtc.nackMaxSize"
	KeyNackMaxMS            = "rtc.nackMaxMS"
	KeyJitterAudioMaxCache  = "rtc.jitterAudioMaxCache"
	KeyJitterAudioMaxJump   = "rtc.jitterAudioMaxJump"
	KeyJitterAudioMaxMS     = "rtc.jitterAudioMaxMS"
	KeyNackMaxCount         = "rtc.nackMaxCount"
	KeyNackIntervalRatio    = "rtc.nackIntervalRatio"
	KeyNackRtpSize          = "rtc.nackRtpSize"
	KeyNackAudioRtpSize     = "rtc.nackAudioRtpSize"
	KeyBFilter              = "rtc.bfilter"
	KeyPreferredTCP         = "rtc.preferred_tcp"
)

// ConfigKeys 返回 [rtc] 全部 36 个键，供对照测试与文档核对。
func ConfigKeys() []string {
	return []string{
		KeySignalingPort, KeySignalingSSLPort, KeyIcePort, KeyIceTCPPort,
		KeyEnableTurn, KeyIceTransportPolicy, KeyIceSessionTimeoutSec,
		KeyIceUfrag, KeyIcePwd, KeyDatachannelEcho, KeyMaxStunRetry,
		KeyPortRange, KeyTimeoutSec, KeyExternIP, KeyInterfaces,
		KeyPort, KeyTCPPort, KeyRembBitRate, KeyPreferredCodecA, KeyPreferredCodecV,
		KeyStartBitrate, KeyMaxBitrate, KeyMinBitrate,
		KeyMaxRtpCacheMS, KeyMaxRtpCacheSize, KeyNackMaxSize, KeyNackMaxMS,
		KeyJitterAudioMaxCache, KeyJitterAudioMaxJump, KeyJitterAudioMaxMS,
		KeyNackMaxCount, KeyNackIntervalRatio, KeyNackRtpSize, KeyNackAudioRtpSize,
		KeyBFilter, KeyPreferredTCP,
	}
}
