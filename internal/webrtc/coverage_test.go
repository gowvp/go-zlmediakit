package webrtc

import (
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/pion/sdp/v3"
	pion "github.com/pion/webrtc/v4"
)

// TestApplySettingEngine_AllBranches 覆盖端口范围、网卡过滤、ICE 凭证与会话超时的映射分支。
func TestApplySettingEngine_AllBranches(t *testing.T) {
	s := Settings{
		PortRange:            "50000-50100",
		ExternIP:             "198.51.100.2",
		Interfaces:           "lo0,en0",
		IceUfrag:             "u",
		IcePwd:               "p",
		IceSessionTimeoutSec: 30,
		IceTransportPolicy:   2,
		PreferredTCP:         true,
	}
	se := pion.SettingEngine{}
	if err := s.ApplySettingEngine(&se); err != nil {
		t.Fatal(err)
	}
}

// TestIceTransportPolicy_Variants 覆盖 iceTransportPolicy 与 preferred_tcp 的组合分支。
func TestIceTransportPolicy_Variants(t *testing.T) {
	cases := []struct {
		policy int
		tcp    bool
	}{
		{0, false},
		{0, true},
		{1, false},
		{2, false},
		{2, true},
	}
	for _, tc := range cases {
		s := Settings{IceTransportPolicy: tc.policy, PreferredTCP: tc.tcp}
		types := iceNetworkTypes(s.IceTransportPolicy, s.PreferredTCP)
		if len(types) == 0 {
			t.Fatalf("policy=%d tcp=%v", tc.policy, tc.tcp)
		}
	}
}

// TestPortRangeBounds_Invalid 非法 port_range 应回落为 0,0。
func TestPortRangeBounds_Invalid(t *testing.T) {
	s := Settings{PortRange: "bad"}
	if lo, hi := s.PortRangeBounds(); lo != 0 || hi != 0 {
		t.Fatalf("lo=%d hi=%d", lo, hi)
	}
	s.PortRange = "100-50"
	if lo, hi := s.PortRangeBounds(); lo != 0 || hi != 0 {
		t.Fatalf("inverted lo=%d hi=%d", lo, hi)
	}
}

// TestResolveInterfaces_List 解析 interfaces 逗号列表与空串行为。
func TestResolveInterfaces_List(t *testing.T) {
	s := Settings{Interfaces: " eth0 , bond0 "}
	if len(s.ResolveInterfaces()) != 2 {
		t.Fatalf("%v", s.ResolveInterfaces())
	}
	if len(Settings{}.ResolveInterfaces()) != 0 {
		t.Fatal("empty should be nil slice or empty")
	}
}

// TestParseCodecList_Empty 空串或纯逗号应得到空列表。
func TestParseCodecList_Empty(t *testing.T) {
	if ParseCodecList("") != nil {
		t.Fatal("expected nil")
	}
	if got := ParseCodecList("  ,  "); len(got) != 0 {
		t.Fatalf("expected empty slice, got %v", got)
	}
}

// TestCodecNameMatches_Variants 编码别名匹配正例与反例。
func TestCodecNameMatches_Variants(t *testing.T) {
	if !codecNameMatches("H265", "HEVC") || !codecNameMatches("MPEG4-GENERIC", "MP4A-LATM") {
		t.Fatal("alias match failed")
	}
	if codecNameMatches("VP8", "H264") {
		t.Fatal("should not match")
	}
}

// TestEnsureAttr_Idempotent 重复插入 ice-lite 不应出现重复属性行。
func TestEnsureAttr_Idempotent(t *testing.T) {
	offer, err := NormalizeOffer(testOfferAudio)
	if err != nil {
		t.Fatal(err)
	}
	n := Negotiator{Settings: LoadSettings(config.New().Snapshot()), IceLite: true}
	n.ApplyAnswerAdjustments(offer)
	before := len(offer.Attributes)
	n.ApplyAnswerAdjustments(offer)
	if len(offer.Attributes) != before {
		t.Fatalf("duplicate ice-lite attrs: %d -> %d", before, len(offer.Attributes))
	}
}

// TestApplyBitrateFMTP_MinOnly 仅配置 min_bitrate 时也应写入 fmtp。
func TestApplyBitrateFMTP_MinOnly(t *testing.T) {
	md := &sdp.MediaDescription{
		MediaName: sdp.MediaName{Media: "video", Formats: []string{"96"}},
		Attributes: []sdp.Attribute{
			{Key: "rtpmap", Value: "96 H264/90000"},
		},
	}
	n := Negotiator{Settings: Settings{PreferredCodecV: []string{"H264"}, MinBitrate: 100}}
	n.applyBitrateFMTP(md)
	found := false
	for _, a := range md.Attributes {
		if a.Key == "fmtp" && strings.Contains(a.Value, "x-google-min-bitrate=100") {
			found = true
		}
	}
	if !found {
		t.Fatalf("%v", md.Attributes)
	}
}

// TestFirstAudioCodecName_NoAudio 无 audio 媒体段时应返回空串。
func TestFirstAudioCodecName_NoAudio(t *testing.T) {
	sd := mustNormalize(t, "v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=-\r\nt=0 0\r\n")
	if FirstAudioCodecName(sd, []string{"PCMA"}) != "" {
		t.Fatal("expected empty")
	}
}

// TestIsSTUN_Reject 过短或魔术字错误应判定为非 STUN。
func TestIsSTUN_Reject(t *testing.T) {
	if IsSTUN(nil) || IsSTUN([]byte{0, 1, 2}) {
		t.Fatal("short buffer")
	}
	bad := make([]byte, 20)
	if IsSTUN(bad) {
		t.Fatal("bad magic")
	}
}

// TestParsePacket_NotSTUN 非 STUN 缓冲应返回 ErrNotSTUN。
func TestParsePacket_NotSTUN(t *testing.T) {
	if _, err := ParsePacket([]byte("not stun")); err != ErrNotSTUN {
		t.Fatalf("err=%v", err)
	}
}

// TestValidateAttributeSemantics_IPv4Peer 过短 IPv4 XOR-PEER-ADDRESS 必须拒绝。
func TestValidateAttributeSemantics_IPv4Peer(t *testing.T) {
	// IPv4 XOR-PEER-ADDRESS 声明 8 字节但 value 只有 4 字节时应拒绝
	pkt := makeStunPacket([][]byte{{0x00, 0x12, 0x00, 0x08, 0x00, 0x01}})
	if _, err := ParsePacket(pkt); err == nil {
		t.Fatal("short IPv4 peer must be rejected")
	}
}

// TestNormalizeOffer_LFOnly LF 换行的 SDP 应规范成 CRLF 后解析成功。
func TestNormalizeOffer_LFOnly(t *testing.T) {
	lf := strings.ReplaceAll(testOfferAudio, "\r\n", "\n")
	if _, err := NormalizeOffer(lf); err != nil {
		t.Fatal(err)
	}
}

// mustNormalize 测试里解析 SDP 失败时直接终止用例。
func mustNormalize(t *testing.T, raw string) *sdp.SessionDescription {
	t.Helper()
	sd, err := NormalizeOffer(raw)
	if err != nil {
		t.Fatal(err)
	}
	return sd
}
