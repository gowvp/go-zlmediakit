package conformance

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/tools/mediadiff/flvpatch"
	"github.com/gowvp/go-zlmediakit/tools/mediadiff/probe"
)

const (
	// mp4WriteGoldenDir 是官方版录制出的 MP4 文件摘要金样所在目录（相对 conformance 目录）。
	mp4WriteGoldenDir = "../testdata/golden/media/mp4write"
	// mp4WriteRecordRoot 是官方版容器里 MP4 录制文件的根目录，实测值（getMp4RecordFile 返回的 rootPath）。
	mp4WriteRecordRoot = "/opt/media/bin/mp4_root/record/live/ex"
	// mp4WriteFileWait 是等录制文件收尾（出现完整 moov）的最长时间。
	mp4WriteFileWait = 30 * time.Second
	// mp4WritePollInterval 是轮询录制文件的间隔。
	mp4WritePollInterval = 300 * time.Millisecond
)

// mp4WriteCases 是 MP4 写入对照用例：每个用例把一个样片用 ffmpeg 复制推流（-c copy）给官方版，
// 官方版在 protocol.enable_mp4=1 下从第一帧开始录制，推流结束后文件收尾。
// 样片覆盖 H264+AAC（含 B 帧）、H265+AAC、纯 G711A、纯 AAC，以及 record.fastStart=1；
// 另有两个无 B 帧、FLV 里音频比第一个视频帧先到的样片，和 10 位的 H265（Main 10）、H264（High 10）样片。
var mp4WriteCases = []struct {
	name      string
	src       string
	fastStart bool
}{
	{"h264_aac", "testdata/media/h264_aac.mp4", false},
	{"h265_aac", "testdata/media/h265_aac.mp4", false},
	{"g711a", "testdata/media/g711_alaw.wav", false},
	{"aac", "testdata/media/aac_44100.aac", false},
	{"h264_aac_faststart", "testdata/media/h264_aac.mp4", true},
	{"h264_audio_first", "testdata/media/h264_aac_nob.mp4", false},
	{"h265_audio_first", "testdata/media/h265_aac_nob.mp4", false},
	{"h265_10bit_aac", "testdata/media/h265_10bit_aac.mp4", false},
	{"h264_high10_aac", "testdata/media/h264_high10_aac.mp4", false},
}

// TestMP4Write_oracleFile 让官方版录制样片，把录出的 MP4 摘要成金样（ZLM_RECORD=1 时写入，否则逐项比较）。
// Go 版的写入器在 internal/record 里用同一份金样做单元测试；等录制入口（ZLM-23）实现后，本用例再对 Go 版跑。
func TestMP4Write_oracleFile(t *testing.T) {
	for _, c := range mp4WriteCases {
		t.Run(c.name, func(t *testing.T) {
			harness.RequireFFmpeg(t)
			target, err := harness.TargetFromEnv()
			if err != nil {
				t.Fatal(err)
			}
			if target != harness.TargetOracle {
				harness.PendingGo(t, "ZLM-23", "实现 MP4 录制（protocol.enable_mp4）后，让 Go 版也录出文件并删除本行")
			}
			got := recordOracleMP4(t, filepath.Join("..", c.src), c.fastStart)
			checkMP4Golden(t, c.name, got)
		})
	}
}

// recordOracleMP4 启动官方版、推流样片（src 是相对 conformance 目录或绝对路径）、等录制文件收尾，返回文件摘要。
func recordOracleMP4(t *testing.T, src string, fastStart bool) *probe.FileSummary {
	t.Helper()
	overlays := []harness.ConfigOverlay{{Section: "protocol", Key: "enable_mp4", Value: "1"}}
	if fastStart {
		overlays = append(overlays, harness.ConfigOverlay{Section: "record", Key: "fastStart", Value: "1"})
	}
	srv := harness.StartServer(t, harness.StartOptions{ExtraOverlays: overlays})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	url := fmt.Sprintf("rtmp://127.0.0.1:%d/live/ex", srv.Ports().RTMP)
	if out, err := exec.CommandContext(ctx, "ffmpeg", "-re", "-i", src, "-c", "copy", "-f", "flv", url).CombinedOutput(); err != nil {
		t.Fatalf("推流失败: %v\n%s", err, out)
	}
	return waitRecordedFile(ctx, t, srv)
}

// waitRecordedFile 轮询把官方版容器里的录制目录拷出来，直到找到一个完整的 MP4（能读出盒子结构且以 free 结尾）。
func waitRecordedFile(ctx context.Context, t *testing.T, srv harness.Server) *probe.FileSummary {
	t.Helper()
	deadline := time.Now().Add(mp4WriteFileWait)
	var last error
	for time.Now().Before(deadline) {
		dst := filepath.Join(t.TempDir(), "rec") // docker cp 目标目录不存在时，源目录就整个变成它；已存在则会多套一层
		if err := srv.CopyFrom(ctx, mp4WriteRecordRoot, dst); err == nil {
			if s, err := summarizeRecorded(ctx, dst); err == nil {
				return s
			} else {
				last = err
			}
		} else {
			last = err
		}
		time.Sleep(mp4WritePollInterval) // 轮询间隔，上面有总期限
	}
	t.Fatalf("%v 内没有拿到完整的录制文件: %v", mp4WriteFileWait, last)
	return nil
}

// summarizeRecorded 在目录里找唯一的 .mp4 文件并摘要；文件还没收尾（最后一个盒子不是 free）时返回错误让调用方重试。
func summarizeRecorded(ctx context.Context, dir string) (*probe.FileSummary, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*", "*.mp4"))
	if err != nil {
		return nil, err
	}
	if len(files) != 1 {
		return nil, fmt.Errorf("录制目录里有 %d 个 mp4，期望 1 个", len(files))
	}
	s, err := probe.Summarize(ctx, files[0])
	if err != nil {
		return nil, err
	}
	if s.Boxes[len(s.Boxes)-1] != "free" {
		return nil, errors.New("文件还没有收尾")
	}
	return s, nil
}

// checkMP4Golden 录制模式写金样，否则读金样逐项比较（JSON 文本完全相同）。
func checkMP4Golden(t *testing.T, name string, got *probe.FileSummary) {
	t.Helper()
	raw, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, '\n')
	path := filepath.Join(mp4WriteGoldenDir, name+".json")
	if os.Getenv("ZLM_RECORD") == "1" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取金样 %s: %v\n提示: ZLM_TARGET=oracle ZLM_RECORD=1 go test ./conformance -run 'TestMP4Write_oracleFile'", path, err)
	}
	if !bytes.Equal(raw, want) {
		t.Fatalf("官方版录出的 MP4 与金样 %s 不一致:\n实际:\n%s\n金样:\n%s", path, raw, want)
	}
}

// TestMP4Write_aacConfig 是 AAC 配置长度的黑盒实验：把 FLV 里的 AAC 序列头换成不同长度、不同写法的配置，
// 推给官方版录 MP4，金样记录录出文件里 esds 的内容，据此确定官方版写进 MP4 的配置是「取前 2 字节」还是「解析后重新生成」（实测是后者，规则在 media.RegenerateAACConfig）。
// Go 版的写入器在 internal/record 的 TestMP4Muxer_aacConfigRule 里用同一份金样做对照。
func TestMP4Write_aacConfig(t *testing.T) {
	for _, v := range flvpatch.AACConfigVariants() {
		t.Run(v.Name, func(t *testing.T) {
			harness.RequireFFmpeg(t)
			target, err := harness.TargetFromEnv()
			if err != nil {
				t.Fatal(err)
			}
			if target != harness.TargetOracle {
				harness.PendingGo(t, "ZLM-23", "实现 MP4 录制（protocol.enable_mp4）后，让 Go 版也录出文件并删除本行")
			}
			src := writeAACVariant(t, v)
			checkMP4Golden(t, "aacconfig_"+v.Name, recordOracleMP4(t, src, false))
		})
	}
}

// writeAACVariant 用 ffmpeg 取样片 h264_aac.mp4 的音频生成 FLV（序列头是 ffmpeg 从 MP4 带出的真实形态），
// 再把序列头换成变体的配置，返回写出的 FLV 路径。
func writeAACVariant(t *testing.T, v flvpatch.Variant) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	base := filepath.Join(t.TempDir(), "base.flv")
	if out, err := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-i", filepath.Join("..", "testdata/media/h264_aac.mp4"), "-vn", "-c:a", "copy", "-f", "flv", base).CombinedOutput(); err != nil {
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

// TestMP4Write_ch8Quirk 记录一个官方版的怪癖：推流端把 AAC 声明成 8 声道（配置 1138，实际数据是单声道）时，
// 官方版录出的 MP4 在最前面多一个 9 字节的音频样本（esds 的内容和正常配置一致），原因没有查清（见 docs/deviations.md）。
// 金样只在官方版上录制和比对；Go 版的写入器按「不多写这个样本」实现，所以不进 flvpatch.AACConfigVariants，
// 不参与 internal/record 里和金样逐包比较的用例。
func TestMP4Write_ch8Quirk(t *testing.T) {
	harness.RequireFFmpeg(t)
	target, err := harness.TargetFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if target != harness.TargetOracle {
		harness.PendingGo(t, "ZLM-23", "实现 MP4 录制后，决定 Go 版对 8 声道配置是否也多写一个样本（docs/deviations.md 已登记差异），再删除本行")
	}
	src := writeAACVariant(t, flvpatch.Variant{Name: "ch8", Config: []byte{0x11, 0x38}})
	checkMP4Golden(t, "aacconfig_ch8", recordOracleMP4(t, src, false))
}
