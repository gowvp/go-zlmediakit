package media

import (
	"encoding/hex"
	"errors"
	"testing"
)

// TestRegenerateAACConfig 直接检查规则：长配置重新生成成 2 字节，SBR 写法变成核心档次，标准 2 字节配置原样返回，非法配置报错。
// 期望值来自对照台实测（conformance 的 TestMP4Write_aacConfig，金样 testdata/golden/media/mp4write/aacconfig_*.json）。
func TestRegenerateAACConfig(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"lc_5bytes", "120856e500", "1208"},
		{"lc_3bytes", "120856", "1208"},
		{"lc_2bytes", "1208", "1208"},
		{"sbr_explicit", "2b920800", "1390"},
		{"main_22k", "0b88", "0b88"},
		{"lc48_stereo", "1190", "1190"},
	}
	for _, c := range cases {
		in, err := hex.DecodeString(c.in)
		if err != nil {
			t.Fatal(err)
		}
		got, err := RegenerateAACConfig(in)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if hex.EncodeToString(got) != c.want {
			t.Errorf("%s: got %x, want %s", c.name, got, c.want)
		}
	}
}

// TestRegenerateAACConfig_invalid 空配置、1 字节、解析后会触发官方断言的配置都要报错，且不改输入。
func TestRegenerateAACConfig_invalid(t *testing.T) {
	for _, bad := range []string{"", "12", "120856e5"} {
		in, err := hex.DecodeString(bad)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := RegenerateAACConfig(in); !errors.Is(err, ErrAACConfig) && !errors.Is(err, ErrAACAssert) {
			t.Errorf("配置 %q 应当报 ErrAACConfig 或 ErrAACAssert, got %v", bad, err)
		}
	}
	in := []byte{0x12, 0x08, 0x56}
	if _, err := RegenerateAACConfig(in); err != nil {
		t.Fatal(err)
	}
	if hex.EncodeToString(in) != "120856" {
		t.Errorf("输入被修改: %x", in)
	}
}

// TestRegenerateAACConfig_roundTrip 对 ParseAACConfig 能认出的 2 字节配置：重新生成后采样率、声道不变。
func TestRegenerateAACConfig_roundTrip(t *testing.T) {
	for _, cfg := range []string{"1208", "1210", "1190", "0b88"} {
		in, err := hex.DecodeString(cfg)
		if err != nil {
			t.Fatal(err)
		}
		out, err := RegenerateAACConfig(in)
		if err != nil {
			t.Fatal(err)
		}
		a, errA := ParseAACConfig(in)
		b, errB := ParseAACConfig(out)
		if errA != nil || errB != nil || a != b {
			t.Errorf("%s: 重新生成后参数变了: %+v(%v) -> %+v(%v)", cfg, a, errA, b, errB)
		}
	}
}
