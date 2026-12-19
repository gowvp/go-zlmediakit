package webrtc

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/config"
	pion "github.com/pion/webrtc/v4"
)

// TestConfigKeys_Count36 [rtc] 键数量必须与官方 mINI 一致为 36。
func TestConfigKeys_Count36(t *testing.T) {
	if len(ConfigKeys()) != 36 {
		t.Fatalf("ConfigKeys len=%d want 36", len(ConfigKeys()))
	}
}

// TestLoadSettings_MatchesDefaults 默认值与 config 包生成的官方默认一致。
func TestLoadSettings_MatchesDefaults(t *testing.T) {
	c := config.New()
	s := LoadSettings(c.Snapshot())
	if s.Port != 8000 || s.TCPPort != 8000 {
		t.Fatalf("port=%d tcp=%d", s.Port, s.TCPPort)
	}
	if s.IceUfrag != "ZLMediaKit" || s.IcePwd != "ZLMediaKit" {
		t.Fatal("ice creds mismatch")
	}
	if len(s.PreferredCodecA) != 4 || s.PreferredCodecA[0] != "PCMA" {
		t.Fatalf("preferredCodecA=%v", s.PreferredCodecA)
	}
	if s.NackMaxSize != 2048 || s.JitterAudioMaxMS != 300 {
		t.Fatal("internal tuning defaults mismatch")
	}
	for _, k := range ConfigKeys() {
		if !c.Snapshot().Has(k) {
			t.Fatalf("missing key %s in defaults", k)
		}
	}
}

// TestSettings_ApplySettingEngine_Smoke 默认配置应能写入 pion SettingEngine。
func TestSettings_ApplySettingEngine_Smoke(t *testing.T) {
	s := LoadSettings(config.New().Snapshot())
	se := pion.SettingEngine{}
	if err := s.ApplySettingEngine(&se); err != nil {
		t.Fatal(err)
	}
}

// TestNewAPI_Builds 默认 [rtc] 配置应能构造 pion API。
func TestNewAPI_Builds(t *testing.T) {
	api, err := NewAPI(LoadSettings(config.New().Snapshot()))
	if err != nil {
		t.Fatal(err)
	}
	if api == nil {
		t.Fatal("nil api")
	}
}

// TestResolveExternIP_Env externIP 里的 $ENV 应展开为环境变量值。
func TestResolveExternIP_Env(t *testing.T) {
	t.Setenv("EXTERN_IP", "203.0.113.1")
	s := Settings{ExternIP: "$EXTERN_IP,10.0.0.1"}
	ips := s.ResolveExternIPs()
	if len(ips) != 2 || ips[0] != "203.0.113.1" || ips[1] != "10.0.0.1" {
		t.Fatalf("ips=%v", ips)
	}
}
