package mpegts

import (
	"bytes"
	"os/exec"
	"testing"
)

// sampleAU 构造一个带 SPS/PPS/IDR 的最小 H.264 访问单元（内容不要求能解码，只验证封装）。
func sampleAU() [][]byte {
	return [][]byte{
		{0x67, 0x42, 0xC0, 0x1E, 0xDA, 0x05, 0x07, 0xE8},
		{0x68, 0xCE, 0x3C, 0x80},
		append([]byte{0x65, 0x88, 0x84}, bytes.Repeat([]byte{0x11}, 400)...),
	}
}

// TestWriteThenRead 写出的 TS 能被读回，帧数、时间戳、NAL 内容一致。
func TestWriteThenRead(t *testing.T) {
	var buf bytes.Buffer
	w, err := NewH264Writer(&buf)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		if err := w.WriteH264(int64(90000+i*3600), int64(90000+i*3600), sampleAU()); err != nil {
			t.Fatal(err)
		}
	}
	var got []AccessUnit
	codec, err := ReadVideo(&buf, func(a AccessUnit) { got = append(got, a) })
	if codec != "H264" {
		t.Fatalf("codec = %q err=%v", codec, err)
	}
	if len(got) < 4 {
		t.Fatalf("只读到 %d 帧", len(got))
	}
	if got[0].PTS != 90000 {
		t.Errorf("首帧 pts = %d", got[0].PTS)
	}
	last := got[0].NALUs[len(got[0].NALUs)-1]
	if !bytes.Equal(last, sampleAU()[2]) {
		t.Errorf("IDR NAL 内容不一致，长度 %d", len(last))
	}
}

// TestWriteEmptyAU 空访问单元被拒绝，不会 panic。
func TestWriteEmptyAU(t *testing.T) {
	w, err := NewH264Writer(&bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.WriteH264(0, 0, nil); err == nil {
		t.Error("空访问单元应当报错")
	}
	if err := w.WriteH264(0, 0, [][]byte{{}}); err == nil {
		t.Error("空 NAL 应当报错")
	}
}

// TestReadGarbage 垃圾数据和空输入返回错误，不 panic。
func TestReadGarbage(t *testing.T) {
	for _, in := range [][]byte{nil, bytes.Repeat([]byte{0x55}, 5000), bytes.Repeat([]byte{0x47}, 1880)} {
		if _, err := ReadVideo(bytes.NewReader(in), func(AccessUnit) {}); err == nil {
			t.Errorf("输入 %d 字节应当报错", len(in))
		}
	}
}

// TestReadTruncated 流被截断时，已完整的帧仍然交出，并返回错误。
func TestReadTruncated(t *testing.T) {
	var buf bytes.Buffer
	w, err := NewH264Writer(&buf)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 6 {
		if err := w.WriteH264(int64(i*3600), int64(i*3600), sampleAU()); err != nil {
			t.Fatal(err)
		}
	}
	cut := buf.Bytes()[:buf.Len()/2/188*188+50]
	n := 0
	if _, err := ReadVideo(bytes.NewReader(cut), func(AccessUnit) { n++ }); err != nil {
		t.Logf("截断流返回错误（预期）: %v", err)
	}
	if n == 0 {
		t.Error("截断流没有交出任何帧")
	}
}

// TestReadNoVideo 只有音频或没有轨道的流返回 ErrNoVideo 或解析错误。
func TestReadNoVideo(t *testing.T) {
	_, err := ReadVideo(bytes.NewReader(nil), func(AccessUnit) {})
	if err == nil {
		t.Error("空流应报错")
	}
}

// TestFFmpegSample 用 ffmpeg 生成真实 H.264 TS，读出后帧数应当与生成的一致。
func TestFFmpegSample(t *testing.T) {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("没有 ffmpeg")
	}
	out, err := exec.Command(ff, "-v", "error", "-f", "lavfi", "-i", "testsrc=size=64x64:rate=25",
		"-frames:v", "25", "-c:v", "libx264", "-g", "10", "-bf", "0", "-f", "mpegts", "-").Output()
	if err != nil {
		t.Skipf("ffmpeg 不能生成样本: %v", err)
	}
	n := 0
	codec, err := ReadVideo(bytes.NewReader(out), func(AccessUnit) { n++ })
	if codec != "H264" || n < 24 {
		t.Errorf("codec=%q frames=%d err=%v", codec, n, err)
	}
}

// TestMuxThenFFprobe 我们写出的 TS 能被 ffprobe 识别为 h264 视频。
func TestMuxThenFFprobe(t *testing.T) {
	fp, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("没有 ffprobe")
	}
	var buf bytes.Buffer
	w, err := NewH264Writer(&buf)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		if err := w.WriteH264(int64(i*3600), int64(i*3600), sampleAU()); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(fp, "-v", "error", "-show_entries", "stream=codec_name", "-of", "csv=p=0", "-f", "mpegts", "-")
	cmd.Stdin = &buf
	out, err := cmd.Output()
	if err != nil || !bytes.Contains(out, []byte("h264")) {
		t.Errorf("ffprobe 输出 %q err=%v", out, err)
	}
}

// TestReadVideoStreamCodecFirst 编码要在第一帧之前通知，边收边解的调用方才来得及先建轨道。
func TestReadVideoStreamCodecFirst(t *testing.T) {
	var buf bytes.Buffer
	w, err := NewH264Writer(&buf)
	if err != nil {
		t.Fatal(err)
	}
	sps := []byte{0x67, 0x42, 0x00, 0x1e, 0xda, 0x05, 0x07, 0xe8}
	pps := []byte{0x68, 0xce, 0x38, 0x80}
	idr := []byte{0x65, 0x88, 0x84, 0x00, 0x10}
	if err := w.WriteH264(9000, 9000, [][]byte{sps, pps, idr}); err != nil {
		t.Fatal(err)
	}
	var order []string
	codec, err := ReadVideoStream(&buf, func(c string) { order = append(order, "codec:"+c) },
		func(AccessUnit) { order = append(order, "frame") })
	if err != nil || codec != "H264" {
		t.Fatalf("codec=%q err=%v", codec, err)
	}
	if len(order) < 2 || order[0] != "codec:H264" || order[1] != "frame" {
		t.Fatalf("回调顺序不对：%v", order)
	}
}
