package record

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/gowvp/go-zlmediakit/tools/mediadiff/flvpatch"
	"github.com/gowvp/go-zlmediakit/tools/mediadiff/probe"
)

// variantFLV 用 ffmpeg 取样片 h264_aac.mp4 的音频生成 FLV，再把 AAC 序列头换成变体的配置，返回写出的 FLV 路径。
// 和 conformance/mp4write_test.go 里对官方版推流用的文件生成方式相同。
func variantFLV(t *testing.T, v flvpatch.Variant) string {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("未找到 ffmpeg: " + err.Error())
	}
	ctx, cancel := context.WithTimeout(context.Background(), ffmpegTimeout)
	defer cancel()
	base := filepath.Join(t.TempDir(), "base.flv")
	args := []string{"-v", "error", "-i", filepath.Join(mediaDir, "h264_aac.mp4"), "-vn", "-c:a", "copy", "-f", "flv", base}
	if out, err := exec.CommandContext(ctx, "ffmpeg", args...).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg 取音频失败: %v\n%s", err, out)
	}
	raw, err := os.ReadFile(base)
	if err != nil {
		t.Fatal(err)
	}
	patched, err := flvpatch.ReplaceAACConfig(raw, v.Config)
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), v.Name+".flv")
	if err := os.WriteFile(out, patched, 0o644); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestMP4Muxer_aacConfigRule 推流端送来不同长度、不同写法的 AAC 配置时，写进 MP4 的 esds 要和官方版逐字节一致。
// 金样 aacconfig_*.json 来自 conformance 的 TestMP4Write_aacConfig（官方版实测）：
// 官方录出的配置总是 2 字节，且是「配置解析后按档次、采样率下标、声道配置重新生成」的结果（SBR 的显式 AOT=5 写法变成 AOT=2），
// 不是取前 2 字节。
func TestMP4Muxer_aacConfigRule(t *testing.T) {
	for _, v := range flvpatch.AACConfigVariants() {
		t.Run(v.Name, func(t *testing.T) {
			src := loadFLVSource(t, variantFLV(t, v))
			path := writeSource(t, src, false)
			ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
			defer cancel()
			got, err := probe.Summarize(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(filepath.Join(mp4GoldenDir, "aacconfig_"+v.Name+".json"))
			if err != nil {
				t.Fatal(err)
			}
			var want probe.FileSummary
			if err := json.Unmarshal(raw, &want); err != nil {
				t.Fatal(err)
			}
			compareSummary(t, got, &want)
		})
	}
}

// mustHex 把十六进制文本变成字节，非法时让测试失败。
func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// hexOf 把字节变成小写十六进制文本。
func hexOf(b []byte) string { return hex.EncodeToString(b) }

// TestMP4Muxer_ch8Input 直写八声道声明、单声道载荷的 FLV，确认封装器不会自行添加网络路径的前导样本。
func TestMP4Muxer_ch8Input(t *testing.T) {
	src := loadFLVSource(t, variantFLV(t, flvpatch.Variant{Name: "ch8", Config: []byte{0x11, 0x38}}))
	path := writeSource(t, src, false)
	ctx, cancel := context.WithTimeout(t.Context(), probeTimeout)
	defer cancel()
	got, err := probe.Run(ctx, path, probe.Options{ShowData: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Packets) != len(src.frames) || len(got.Packets) == 0 {
		t.Fatalf("直写输入 %d 帧，成片 %d 包", len(src.frames), len(got.Packets))
	}
	// 短片只有几十个 AAC 包，逐包比较总开销与输入字节数成正比。
	for i, p := range got.Packets {
		if !bytes.Equal(p.Data, src.frames[i].frame.Payload()) {
			t.Fatalf("直写第 %d 包与输入内容不同", i)
		}
	}
	t.Logf("直写输入与输出均为 %d 包，首包 %d 字节", len(got.Packets), got.Packets[0].Size)
}
