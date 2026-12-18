package probe

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// repoFile 返回仓库里的文件路径（本包在 tools/mediadiff/probe 下，往上三级是仓库根目录）。
func repoFile(rel ...string) string {
	return filepath.Join(append([]string{"..", "..", ".."}, rel...)...)
}

// needFFprobe 本机没有 ffprobe 就跳过测试。
func needFFprobe(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("本机没有 ffprobe")
	}
}

// TestParse_videoAudio 固定 JSON：轨道字段、时间换算成毫秒、关键帧标志、时长。
func TestParse_videoAudio(t *testing.T) {
	raw, err := os.ReadFile("testdata/video_audio.json")
	if err != nil {
		t.Fatal(err)
	}
	m, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Streams) != 2 || m.DurationMs != 2000 {
		t.Fatalf("轨道数 %d 时长 %d", len(m.Streams), m.DurationMs)
	}
	v, a := m.Streams[0], m.Streams[1]
	if v.Type != "video" || v.Codec != "h264" || v.Width != 320 || v.Height != 240 || v.FrameRate != 15 {
		t.Errorf("视频轨: %+v", v)
	}
	if a.Type != "audio" || a.Codec != "aac" || a.SampleRate != 44100 || a.Channels != 2 || a.FrameRate != 0 {
		t.Errorf("音频轨: %+v", a)
	}
	if len(m.Packets) != 4 {
		t.Fatalf("包数 %d", len(m.Packets))
	}
	p0, p1, p2, p3 := m.Packets[0], m.Packets[1], m.Packets[2], m.Packets[3]
	if p0.PTSMs != 0 || p0.DTSMs != -133 || !p0.Key || p0.Size != 4066 || p0.DurationMs != 67 || p0.Stream != 0 {
		t.Errorf("第 1 包: %+v", p0)
	}
	if p1.PTSMs != 267 || p1.DTSMs != -67 || p1.Key {
		t.Errorf("第 2 包: %+v", p1)
	}
	if p2.Stream != 1 || p2.PTSMs != -23 || !p2.Key {
		t.Errorf("音频包（flags 含 D 也是关键帧）: %+v", p2)
	}
	if p3.HasPTS || !p3.HasDTS || p3.DTSMs != 34 {
		t.Errorf("缺 pts、0.0335 秒四舍五入成 34 毫秒: %+v", p3)
	}
	if got := m.PacketsOf(0); len(got) != 3 {
		t.Errorf("PacketsOf(0) = %d 包", len(got))
	}
}

// TestParse_errors 非法 JSON、缺 streams 都报错；空的轨道列表合法（媒体里没有任何轨道）。
func TestParse_errors(t *testing.T) {
	for _, bad := range []string{"", "not json", `{"packets":[]}`, `{"streams":[{"index":"x"}]}`, `{"streams":[],"packets":[{"stream_index":0,"size":"abc"}]}`} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("%q 应当报错", bad)
		}
	}
	if m, err := Parse([]byte(`{"streams":[]}`)); err != nil || len(m.Streams) != 0 {
		t.Errorf("空轨道列表应合法: %v %v", m, err)
	}
}

// TestParse_data 带 data 字段时把十六进制转储还原成包字节。
func TestParse_data(t *testing.T) {
	const raw = `{"streams":[{"index":0,"codec_type":"video","codec_name":"h264"}],"packets":[{"stream_index":0,"size":"4","flags":"K__","data":"\n00000000: 0000 0001                                      ....\n"}]}`
	m, err := Parse([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(m.Packets[0].Data, []byte{0, 0, 0, 1}) {
		t.Fatalf("Data = %x", m.Packets[0].Data)
	}
}

// TestParseHexDump ffprobe 的十六进制转储格式：多行、末行不满、ASCII 列里有看起来像十六进制的文字。
func TestParseHexDump(t *testing.T) {
	dump := "\n00000000: 6162 6364 6566 6768 696a 6b6c 6d6e 6f70  abcdefghijklmnop\n00000010: 4142 43                                     ABC\n"
	got, err := ParseHexDump(dump)
	if err != nil {
		t.Fatal(err)
	}
	want := []byte("abcdefghijklmnopABC")
	if !bytes.Equal(got, want) {
		t.Fatalf("got %q", got)
	}
	if got, err := ParseHexDump(""); err != nil || len(got) != 0 {
		t.Fatalf("空转储: %v %v", got, err)
	}
	for _, bad := range []string{"00000000: zz00  ..", "garbage line", "00000000: 616"} {
		if _, err := ParseHexDump(bad); err == nil {
			t.Errorf("%q 应当报错", bad)
		}
	}
}

// TestNALTypes AnnexB（4 字节、3 字节起始码）与 4 字节长度前缀；H.264 取低 5 位，H.265 取 (b>>1)&0x3f。
func TestNALTypes(t *testing.T) {
	cases := []struct {
		name  string
		codec string
		data  []byte
		want  []int
	}{
		{"h264 AnnexB 4字节起始码", "h264", []byte{0, 0, 0, 1, 0x67, 1, 2, 0, 0, 0, 1, 0x68, 3, 0, 0, 0, 1, 0x65, 9}, []int{7, 8, 5}},
		{"h264 AnnexB 3字节起始码", "h264", []byte{0, 0, 1, 0x41, 1, 0, 0, 1, 0x41, 2}, []int{1, 1}},
		{"h264 长度前缀", "h264", []byte{0, 0, 0, 2, 0x65, 1, 0, 0, 0, 1, 0x06}, []int{5, 6}},
		{"h265 AnnexB", "hevc", []byte{0, 0, 0, 1, 0x40, 1, 0, 0, 0, 1, 0x42, 1, 0, 0, 0, 1, 0x44, 1, 0, 0, 0, 1, 0x26, 1}, []int{32, 33, 34, 19}},
		{"h265 长度前缀", "hevc", []byte{0, 0, 0, 2, 0x26, 1}, []int{19}},
	}
	for _, tc := range cases {
		got, err := NALTypes(tc.codec, tc.data)
		if err != nil || len(got) != len(tc.want) {
			t.Errorf("%s: %v %v", tc.name, got, err)
			continue
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
				break
			}
		}
	}
	for _, bad := range [][]byte{nil, {0, 0, 0, 9, 0x65, 1}, {1, 2}} {
		if _, err := NALTypes("h264", bad); err == nil {
			t.Errorf("%x 应当报错", bad)
		}
	}
	if _, err := NALTypes("aac", []byte{0, 0, 0, 1, 0x67}); err == nil {
		t.Error("不支持的编码应当报错")
	}
}

// TestHasParameterSets H.264 要 SPS 与 PPS 都有，H.265 要 VPS、SPS、PPS 都有；缺一个就算没有。
func TestHasParameterSets(t *testing.T) {
	annexB := func(headers ...byte) []byte {
		var b []byte
		for _, h := range headers {
			b = append(b, 0, 0, 0, 1, h, 0xAA)
		}
		return b
	}
	cases := []struct {
		codec string
		data  []byte
		want  bool
	}{
		{"h264", annexB(0x67, 0x68, 0x65), true},
		{"h264", annexB(0x67, 0x65), false},
		{"h264", annexB(0x65), false},
		{"hevc", annexB(0x40, 0x42, 0x44, 0x26), true},
		{"hevc", annexB(0x42, 0x44, 0x26), false},
	}
	for _, tc := range cases {
		got, err := HasParameterSets(tc.codec, tc.data)
		if err != nil || got != tc.want {
			t.Errorf("%s %x: got %v err %v, want %v", tc.codec, tc.data, got, err, tc.want)
		}
	}
	if _, err := HasParameterSets("h264", []byte{1}); err == nil {
		t.Error("坏数据应当报错")
	}
}

// TestFFprobeArgs 只有要包数据时才带 -show_data；路径放在最后。
func TestFFprobeArgs(t *testing.T) {
	plain := strings.Join(ffprobeArgs("a.flv", Options{}), " ")
	if strings.Contains(plain, "-show_data") || !strings.HasSuffix(plain, " a.flv") || !strings.Contains(plain, "-show_packets") || !strings.Contains(plain, "-of json") {
		t.Errorf("参数: %s", plain)
	}
	withData := strings.Join(ffprobeArgs("a.flv", Options{ShowData: true}), " ")
	if !strings.Contains(withData, "-show_data") {
		t.Errorf("参数: %s", withData)
	}
}

// TestRun_realFiles 用仓库里的样片：H.264 + AAC 和 H.265 + AAC 都能解析出轨道与逐包信息。
func TestRun_realFiles(t *testing.T) {
	needFFprobe(t)
	m, err := Run(context.Background(), repoFile("testdata", "media", "h264_aac.mp4"), Options{ShowData: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Streams) != 2 || m.Streams[0].Codec != "h264" || m.Streams[0].Width != 320 || m.Streams[0].Height != 240 || m.Streams[1].Codec != "aac" {
		t.Fatalf("轨道: %+v", m.Streams)
	}
	video := m.PacketsOf(0)
	if len(video) == 0 || !video[0].Key || len(video[0].Data) != video[0].Size {
		t.Fatalf("视频首包: %+v 共 %d", video[:1], len(video))
	}
	if m.DurationMs < 1900 || m.DurationMs > 2100 {
		t.Fatalf("时长 %d", m.DurationMs)
	}
	h, err := Run(context.Background(), repoFile("testdata", "media", "h265_aac.mp4"), Options{})
	if err != nil || h.Streams[0].Codec != "hevc" {
		t.Fatalf("h265: %+v %v", h, err)
	}
}

// TestRun_errors 文件不存在、内容不是媒体都报错，错误里带 ffprobe 的输出。
func TestRun_errors(t *testing.T) {
	needFFprobe(t)
	if _, err := Run(context.Background(), filepath.Join(t.TempDir(), "没有这个文件.flv"), Options{}); err == nil {
		t.Fatal("文件不存在应当报错")
	}
	junk := filepath.Join(t.TempDir(), "junk.flv")
	if err := os.WriteFile(junk, []byte("这不是媒体文件"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(context.Background(), junk, Options{}); err == nil {
		t.Fatal("垃圾文件应当报错")
	}
}
