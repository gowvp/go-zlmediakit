package media

import (
	"bytes"
	"encoding/hex"
	"errors"
	"testing"
)

// 测试用的真实参数集样本（64x48）：High 档 H.264 由 ffmpeg 的 libx264 生成，H.265 由 libx265 生成。
const (
	testHighSPSHex = "6764000aacb208f60220000003002000000641e244c9"
	testHighPPSHex = "68ebc3cb22c0"
	testH265VPSHex = "40010c01ffff01600000030090000003000003001eba0240"
	testH265SPSHex = "42010101600000030090000003000003001ea02083165ba4a4c2f0168080000003008000000c84"
	testH265PPSHex = "4401c073c089"
	// testH265HvccHex 是 ffmpeg 生成的 hvcC，里面的参数集就是上面三个。
	testH265HvccHex = "0101600000009000000000001ef000fcfdf8f800000f03a00001001840010c01ffff01600000030090000003000003001eba0240a10001002742010101600000030090000003000003001ea02083165ba4a4c2f0168080000003008000000c84a2000100064401c073c089"
)

// mustDecodeHex 把写死的十六进制样本还原成字节；样本写错就是测试代码错误，直接让测试失败。
func mustDecodeHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatalf("样本不是合法的十六进制: %v", err)
	}
	return b
}

// TestH264TrackExtraData_regenerated 就绪的 H.264 轨道输出的 avcC 一律由 SPS、PPS 生成：
// 推流端发来的 avcC 即使不带 High 档的 4 字节扩展，输出也要带上，和官方 H264Track::getExtraData 一致。
func TestH264TrackExtraData_regenerated(t *testing.T) {
	t.Parallel()
	sps, pps := mustDecodeHex(t, testHighSPSHex), mustDecodeHex(t, testHighPPSHex)
	want, err := AVCConfig(sps, pps)
	if err != nil {
		t.Fatal(err)
	}
	raw := append([]byte{1, sps[1], sps[2], sps[3], 0xFF, 0xE1, 0, byte(len(sps))}, sps...)
	raw = append(raw, 1, 0, byte(len(pps)))
	raw = append(raw, pps...)
	if len(raw)+4 != len(want) {
		t.Fatalf("样本不对：不带扩展的 avcC 长 %d，生成的长 %d，应当正好差 4 字节", len(raw), len(want))
	}

	tr := NewH264Track(nil, nil, nil)
	if got := tr.ExtraData(); got != nil {
		t.Fatalf("还没有参数集时应当返回 nil，得到 % x", got)
	}
	tr.LoadAVCC(raw)
	if got := tr.ExtraData(); !bytes.Equal(got, want) {
		t.Fatalf("输出的 avcC 应当由参数集生成（带扩展）\n got % x\nwant % x", got, want)
	}
}

// TestH264TrackExtraData_baseline 基线档位没有扩展字节，输出和推流端发来的 avcC 长度一样。
func TestH264TrackExtraData_baseline(t *testing.T) {
	t.Parallel()
	sps := []byte{0x67, 0x42, 0xc0, 0x0a, 0xd9, 0x04, 0x7b}
	pps := []byte{0x68, 0xcb, 0x83, 0xcb, 0x20}
	tr := NewH264Track(sps, pps, nil)
	want, err := AVCConfig(sps, pps)
	if err != nil {
		t.Fatal(err)
	}
	got := tr.ExtraData()
	if !bytes.Equal(got, want) || len(got) != 6+2+len(sps)+1+2+len(pps) {
		t.Fatalf("基线档位的 avcC 不对: % x", got)
	}
}

// TestH265TrackExtraData_regenerated 三个参数集齐了就由它们生成 hvcC，不管 hvcC 是从推流端学来的还是直接给的参数集。
func TestH265TrackExtraData_regenerated(t *testing.T) {
	t.Parallel()
	vps, sps, pps := mustDecodeHex(t, testH265VPSHex), mustDecodeHex(t, testH265SPSHex), mustDecodeHex(t, testH265PPSHex)
	want, err := HEVCConfig(vps, sps, pps)
	if err != nil {
		t.Fatal(err)
	}

	empty := NewH265Track(nil, nil, nil, nil)
	if got := empty.ExtraData(); got != nil {
		t.Fatalf("还没有参数集时应当返回 nil，得到 % x", got)
	}
	empty.SetExtraData(mustDecodeHex(t, testH265HvccHex))
	if got := empty.ExtraData(); !bytes.Equal(got, want) {
		t.Fatalf("从推流端学到 hvcC 后输出应当由参数集生成\n got % x\nwant % x", got, want)
	}
	direct := NewH265Track(vps, sps, pps, nil)
	if got := direct.ExtraData(); !bytes.Equal(got, want) {
		t.Fatalf("直接给参数集时输出应当由参数集生成\n got % x\nwant % x", got, want)
	}
}

// TestAVCConfig_badParameterSet 参数集过短时返回 ErrBadParameterSet，轨道的 ExtraData 返回 nil 而不是 panic。
func TestAVCConfig_badParameterSet(t *testing.T) {
	t.Parallel()
	if _, err := AVCConfig([]byte{0x67, 0x42}, []byte{0x68}); !errors.Is(err, ErrBadParameterSet) {
		t.Fatalf("得到 %v，期望 ErrBadParameterSet", err)
	}
	if got := NewH264Track([]byte{0x67, 0x42}, []byte{0x68}, nil).ExtraData(); got != nil {
		t.Fatalf("参数集无效时应当返回 nil，得到 % x", got)
	}
}
