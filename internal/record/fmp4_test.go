package record

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/tools/mediadiff/probe"
)

// makeMultiGOP 用 ffmpeg 生成 3 秒的样片：带 B 帧的 H264（每 15 帧一个关键帧，共 3 个）加 AAC，
// 测试里的样片都只有一个关键帧，切不出多个分片。没有 ffmpeg 或 libx264 时跳过测试。
func makeMultiGOP(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("未找到 ffmpeg: " + err.Error())
	}
	out := filepath.Join(t.TempDir(), "gop.mp4")
	ctx, cancel := context.WithTimeout(context.Background(), ffmpegTimeout)
	defer cancel()
	args := []string{"-v", "error", "-f", "lavfi", "-i", "testsrc=size=320x240:rate=15", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=44100",
		"-t", "3", "-c:v", "libx264", "-g", "15", "-bf", "2", "-c:a", "aac", out}
	if b, err := exec.CommandContext(ctx, "ffmpeg", args...).CombinedOutput(); err != nil {
		t.Skipf("ffmpeg 生成样片失败: %v\n%s", err, b)
	}
	return out
}

// writeFMP4 把样片写成 fMP4。segment 为真时先输出初始化段，再输出各分片，全部拼成一个文件返回路径；
// 同时返回各个顶层盒子的类型顺序。
func writeFMP4(t *testing.T, segment bool, srcPath string) (string, []string) {
	t.Helper()
	src := loadFLVSource(t, srcPath)
	var out bytes.Buffer
	m := NewFMP4Muxer(&out, segment)
	if segment {
		// 初始化段只和轨道有关，用另一个只加轨道的封装器取出来，放在文件最前面
		var initOut bytes.Buffer
		im := NewFMP4Muxer(&initOut, true)
		feedTracksOnly(t, src, im)
		if err := im.InitSegment(); err != nil {
			t.Fatal(err)
		}
		out.Write(initOut.Bytes())
	}
	feedMuxer(t, src, m)
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "out.mp4")
	if err := os.WriteFile(path, out.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	keepForDebug(t, path)
	return path, topLevelTypes(t, out.Bytes())
}

// feedTracksOnly 只把轨道加进封装器，不送帧，用来取初始化段。
func feedTracksOnly(t *testing.T, src *flvSource, m *MP4Muxer) {
	t.Helper()
	for _, tr := range src.tracks {
		if err := m.AddTrack(tr); err != nil {
			t.Fatal(err)
		}
	}
}

// topLevelTypes 列出文件顶层盒子的类型。
func topLevelTypes(t *testing.T, data []byte) []string {
	t.Helper()
	var types []string
	for pos := 0; pos+8 <= len(data); {
		size := int(uint32(data[pos])<<24 | uint32(data[pos+1])<<16 | uint32(data[pos+2])<<8 | uint32(data[pos+3]))
		if size < 8 || pos+size > len(data) {
			t.Fatalf("盒子大小不合法: 位置 %d 大小 %d", pos, size)
		}
		types = append(types, string(data[pos+4:pos+8]))
		pos += size
	}
	return types
}

// probeFile 用 ffprobe 读出文件的流和逐包信息。
func probeFile(t *testing.T, path string) *probe.Media {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	m, err := probe.Run(ctx, path, probe.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// packetKeys 把包按 流、大小、是否关键帧 列成字符串并排序（显示时间不比：MP4 读出时对重复 dts 和编辑列表另有修正），便于比较两个文件的内容是否相同。
func packetKeys(m *probe.Media) []string {
	var keys []string
	for _, p := range m.Packets {
		keys = append(keys, fmt.Sprintf("%d,%d,%v", p.Stream, p.Size, p.Key))
	}
	slices.Sort(keys)
	return keys
}

// TestFMP4Muxer_fileMode 文件模式：顶层盒子按 ftyp、free、moov、(moof、mdat)×N、mfra 排列，
// ffprobe 读出的轨道和每个包的大小、关键帧、显示时间和同样输入写出的 MP4 一致。
func TestFMP4Muxer_fileMode(t *testing.T) {
	srcPath := makeMultiGOP(t)
	path, types := writeFMP4(t, false, srcPath)
	if !slices.Equal(types[:3], []string{"ftyp", "free", "moov"}) || types[len(types)-1] != "mfra" {
		t.Fatalf("顶层盒子顺序不对: %v", types)
	}
	body := types[3 : len(types)-1]
	if len(body) != 6 {
		t.Fatalf("分片数量不对: %v", body)
	}
	for i := 0; i < len(body); i += 2 {
		if body[i] != "moof" || body[i+1] != "mdat" {
			t.Fatalf("分片内部顺序不对: %v", body)
		}
	}
	ft, err := probe.ReadFileType(path)
	if err != nil {
		t.Fatal(err)
	}
	if ft.Major != "isom" || ft.Minor != 1 || !slices.Equal(ft.Compatible, []string{"isom", "mp42", "avc1", "dash", "iso5"}) {
		t.Errorf("ftyp 不对: %+v", ft)
	}
	sameContentAsMP4(t, path, srcPath)
}

// sameContentAsMP4 检查 fMP4 文件的流参数和逐包内容与同样输入写出的 MP4 一致。
func sameContentAsMP4(t *testing.T, path, srcPath string) {
	t.Helper()
	src := loadFLVSource(t, srcPath)
	want := probeFile(t, writeSource(t, src, false))
	got := probeFile(t, path)
	if len(got.Streams) != len(want.Streams) {
		t.Fatalf("流数量不同: got %d want %d", len(got.Streams), len(want.Streams))
	}
	for i := range got.Streams {
		g, w := got.Streams[i], want.Streams[i]
		if g.Codec != w.Codec || g.Width != w.Width || g.Height != w.Height || g.SampleRate != w.SampleRate || g.Channels != w.Channels {
			t.Errorf("流 %d 参数不同: got %+v want %+v", i, g, w)
		}
	}
	checkKeyframeSpacing(t, got)
	checkDecodes(t, path)
	g, w := packetKeys(got), packetKeys(want)
	for i := 0; i < min(len(g), len(w)); i++ {
		if g[i] != w[i] {
			t.Errorf("第 %d 个包不同: got %s want %s（流,大小,关键帧）", i, g[i], w[i])
			break
		}
	}
	if len(g) != len(w) {
		t.Errorf("包数量不同: got %d want %d", len(g), len(w))
	}
}

// TestFMP4Muxer_segmentMode 分片模式：初始化段是 ftyp 加 moov；每个分片是 styp、每条轨道一个 sidx、moof、mdat；
// 初始化段加全部分片拼起来，ffprobe 能读出和 MP4 一样的内容。
func TestFMP4Muxer_segmentMode(t *testing.T) {
	srcPath := makeMultiGOP(t)
	path, types := writeFMP4(t, true, srcPath)
	if !slices.Equal(types[:2], []string{"ftyp", "moov"}) {
		t.Fatalf("初始化段顺序不对: %v", types)
	}
	frags := types[2:]
	const perFragment = 5 // styp、两个 sidx（音频和视频各一个）、moof、mdat
	if len(frags) != 3*perFragment {
		t.Fatalf("分片盒子数量不对: %v", frags)
	}
	for i := 0; i < len(frags); i += perFragment {
		if !slices.Equal(frags[i:i+perFragment], []string{"styp", "sidx", "sidx", "moof", "mdat"}) {
			t.Fatalf("分片内部顺序不对: %v", frags[i:i+perFragment])
		}
	}
	ft, err := probe.ReadFileType(path)
	if err != nil {
		t.Fatal(err)
	}
	if ft.Major != "msdh" || !slices.Equal(ft.Compatible, []string{"isom", "mp42", "msdh", "msix", "iso5", "iso6"}) {
		t.Errorf("ftyp 不对: %+v", ft)
	}
	sameContentAsMP4(t, path, srcPath)
}

// checkKeyframeSpacing 检查视频关键帧在时间上约每秒一个（样片每 15 帧一个关键帧，15 帧每秒），
// 用来确认分片里的 tfdt 和样本时长是对的（第一个关键帧因 B 帧延迟，显示时间晚约 133 毫秒）。
func checkKeyframeSpacing(t *testing.T, m *probe.Media) {
	t.Helper()
	var keys []int64
	for _, p := range m.Packets {
		if p.Stream == 0 && p.Key {
			keys = append(keys, p.PTSMs)
		}
	}
	slices.Sort(keys)
	if len(keys) != 3 {
		t.Fatalf("关键帧个数不对: %v", keys)
	}
	for i := 1; i < len(keys); i++ {
		if d := keys[i] - keys[i-1]; d < 860 || d > 1070 {
			t.Errorf("关键帧间隔不对: %v", keys)
		}
	}
}

// checkDecodes 用 ffmpeg 把整个文件解码一遍丢掉，除了“dts 不单调”的提醒外不能有别的报错。
// 官方版写出的文件开头有几帧 dts 相同（时间戳修正的结果），这个提醒是官方行为，不算错误。
func checkDecodes(t *testing.T, path string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), ffmpegTimeout)
	defer cancel()
	b, err := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-i", path, "-f", "null", "-").CombinedOutput()
	if err != nil {
		t.Fatalf("ffmpeg 解码失败: %v\n%s", err, b)
	}
	for line := range strings.Lines(string(b)) {
		if !strings.Contains(line, "non monotonically increasing dts") {
			t.Errorf("ffmpeg 解码报错: %s", line)
		}
	}
}
