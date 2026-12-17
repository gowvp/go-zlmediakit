package harness

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// mustNormalize 返回补好默认值的 StreamSpec，规格不合法就终止测试。
func mustNormalize(t *testing.T, spec StreamSpec) StreamSpec {
	t.Helper()
	out, err := normalizeSpec(spec)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestNormalizeSpec_defaults 没填的画面和采样率补默认值，填了的保持不变，G.711 默认 8000Hz。
func TestNormalizeSpec_defaults(t *testing.T) {
	got := mustNormalize(t, StreamSpec{Video: "h264", Audio: "aac"})
	want := StreamSpec{Video: "h264", Audio: "aac", Width: 320, Height: 240, FPS: 15, SampleRate: 44100}
	if got != want {
		t.Fatalf("默认值 %+v，期望 %+v", got, want)
	}
	got = mustNormalize(t, StreamSpec{Audio: "g711a"})
	if got.SampleRate != 8000 {
		t.Fatalf("G.711 默认采样率 %d", got.SampleRate)
	}
	custom := StreamSpec{Video: "h265", Audio: "g711u", Duration: 3 * time.Second, Width: 640, Height: 360, FPS: 25, SampleRate: 16000}
	if got = mustNormalize(t, custom); got != custom {
		t.Fatalf("显式值被改动 %+v", got)
	}
}

// TestNormalizeSpec_rejects 不合法的规格逐条报错，文字逐字核对。
func TestNormalizeSpec_rejects(t *testing.T) {
	cases := []struct {
		name string
		spec StreamSpec
		want string
	}{
		{"没有音视频", StreamSpec{}, "StreamSpec 的 Video 和 Audio 不能同时为空"},
		{"未知视频编码", StreamSpec{Video: "vp8"}, `不支持的视频编码 "vp8"，只支持 h264、h265`},
		{"未知音频编码", StreamSpec{Video: "h264", Audio: "mp3"}, `不支持的音频编码 "mp3"，只支持 aac、g711a、g711u`},
		{"负宽度", StreamSpec{Video: "h264", Width: -2}, "StreamSpec 的宽、高、帧率、采样率、时长都不能为负: {Video:h264 Audio: Duration:0s Width:-2 Height:0 FPS:0 SampleRate:0}"},
		{"负时长", StreamSpec{Video: "h264", Duration: -time.Second}, "StreamSpec 的宽、高、帧率、采样率、时长都不能为负: {Video:h264 Audio: Duration:-1s Width:0 Height:0 FPS:0 SampleRate:0}"},
		{"奇数宽度", StreamSpec{Video: "h264", Width: 321, Height: 240}, "画面宽高必须是偶数，实际是 321x240"},
		{"奇数高度", StreamSpec{Video: "h264", Width: 320, Height: 241}, "画面宽高必须是偶数，实际是 320x241"},
	}
	for _, tc := range cases {
		if _, err := normalizeSpec(tc.spec); err == nil || err.Error() != tc.want {
			t.Fatalf("%s: %v，期望 %s", tc.name, err, tc.want)
		}
	}
}

// encodeArgsCase 是输出侧编码参数的一条期望：规格、是否 mp4 一类容器，以及期望的参数文字。
type encodeArgsCase struct {
	name string
	spec StreamSpec
	hvc1 bool
	want string
}

// encodeArgsCases 覆盖 H.264、H.265（带不带 hvc1）、只有音频、自定义采样率这些组合。
var encodeArgsCases = []encodeArgsCase{
	{"h264加aac", StreamSpec{Video: "h264", Audio: "aac", FPS: 25}, false,
		"-c:v libx264 -pix_fmt yuv420p -preset ultrafast -tune zerolatency -g 25 -bf 0 -c:a aac -ar 44100 -ac 1"},
	{"h265加aac不在mp4", StreamSpec{Video: "h265", Audio: "aac"}, false,
		"-c:v libx265 -pix_fmt yuv420p -preset ultrafast -x265-params keyint=15:min-keyint=15:bframes=0:repeat-headers=1 -c:a aac -ar 44100 -ac 1"},
	{"h265加aac在mp4", StreamSpec{Video: "h265", Audio: "aac"}, true,
		"-c:v libx265 -pix_fmt yuv420p -preset ultrafast -x265-params keyint=15:min-keyint=15:bframes=0:repeat-headers=1 -tag:v hvc1 -c:a aac -ar 44100 -ac 1"},
	{"h264在mp4不带hvc1", StreamSpec{Video: "h264"}, true,
		"-c:v libx264 -pix_fmt yuv420p -preset ultrafast -tune zerolatency -g 15 -bf 0"},
	{"只有g711a", StreamSpec{Audio: "g711a"}, false, "-c:a pcm_alaw -ar 8000 -ac 1"},
	{"只有g711u自定义采样率", StreamSpec{Audio: "g711u", SampleRate: 16000}, false, "-c:a pcm_mulaw -ar 16000 -ac 1"},
}

// TestBuildEncodeArgs 输出侧编码参数逐项核对：H.264 每秒一个关键帧且无 B 帧，H.265 用 x265 参数，
// 只有 mp4 一类容器里的 H.265 才带 hvc1，音频带采样率和单声道。
func TestBuildEncodeArgs(t *testing.T) {
	for _, tc := range encodeArgsCases {
		got := strings.Join(buildEncodeArgs(mustNormalize(t, tc.spec), tc.hvc1), " ")
		if got != tc.want {
			t.Fatalf("%s\n期望 %s\n实际 %s", tc.name, tc.want, got)
		}
	}
}

// generateArgsInput 是默认规格（有视频有音频）下 lavfi 输入部分的参数文字。
const generateArgsInput = "-f lavfi -i testsrc=size=320x240:rate=15 -f lavfi -i sine=frequency=1000:sample_rate=44100"

// generateArgsCase 是生成文件参数的一条期望：输出路径、规格和完整的参数文字。
type generateArgsCase struct {
	name, path string
	spec       StreamSpec
	want       string
}

// generateArgsCases 覆盖 mp4、mkv、没有扩展名、wav 这些输出形态。
var generateArgsCases = []generateArgsCase{
	{"h264加aac的mp4", "/tmp/x.mp4", StreamSpec{Video: "h264", Audio: "aac", Duration: time.Second},
		"-y " + generateArgsInput + " -t 1.000 -c:v libx264 -pix_fmt yuv420p -preset ultrafast -tune zerolatency -g 15 -bf 0 -c:a aac -ar 44100 -ac 1 /tmp/x.mp4"},
	{"h265加aac的mp4带hvc1", "/tmp/x.MP4", StreamSpec{Video: "h265", Audio: "aac", Duration: 2 * time.Second},
		"-y " + generateArgsInput + " -t 2.000 -c:v libx265 -pix_fmt yuv420p -preset ultrafast -x265-params keyint=15:min-keyint=15:bframes=0:repeat-headers=1 -tag:v hvc1 -c:a aac -ar 44100 -ac 1 /tmp/x.MP4"},
	{"h265的mkv不带hvc1", "/tmp/x.mkv", StreamSpec{Video: "h265", Duration: time.Second},
		"-y -f lavfi -i testsrc=size=320x240:rate=15 -t 1.000 -c:v libx265 -pix_fmt yuv420p -preset ultrafast -x265-params keyint=15:min-keyint=15:bframes=0:repeat-headers=1 /tmp/x.mkv"},
	{"没有扩展名按默认处理", "/tmp/noext", StreamSpec{Video: "h264"},
		"-y -f lavfi -i testsrc=size=320x240:rate=15 -t 3600 -c:v libx264 -pix_fmt yuv420p -preset ultrafast -tune zerolatency -g 15 -bf 0 /tmp/noext"},
	{"wav只要音频", "/tmp/a.wav", StreamSpec{Video: "h264", Audio: "g711a", Duration: time.Second},
		"-y -f lavfi -i testsrc=size=320x240:rate=15 -f lavfi -i sine=frequency=1000:sample_rate=8000 -t 1.000 -vn -c:a pcm_alaw -ar 8000 -ac 1 /tmp/a.wav"},
}

// TestBuildGenerateArgs 生成文件的完整参数逐项核对。
func TestBuildGenerateArgs(t *testing.T) {
	for _, tc := range generateArgsCases {
		args, err := buildGenerateArgs(tc.path, tc.spec)
		if err != nil || strings.Join(args, " ") != tc.want {
			t.Fatalf("%s\n期望 %s\n实际 %s（%v）", tc.name, tc.want, strings.Join(args, " "), err)
		}
	}
	if _, err := buildGenerateArgs("/tmp/a.wav", StreamSpec{Video: "h264"}); err == nil || err.Error() != "输出 wav 需要 Audio" {
		t.Fatalf("wav 没有音频应当报错: %v", err)
	}
	if _, err := buildGenerateArgs("/tmp/a.mp4", StreamSpec{}); err == nil {
		t.Fatalf("空规格应当报错")
	}
}

// TestBuildPushArgs 推流参数逐项核对：-re、输入、（指定了才有的）时长、编码参数、封装和地址；
// 编码参数和生成文件用的是同一份。
func TestBuildPushArgs(t *testing.T) {
	spec := StreamSpec{Video: "h264", Audio: "aac", Duration: 2 * time.Second}
	const head = "-re -f lavfi -i testsrc=size=320x240:rate=15 -f lavfi -i sine=frequency=1000:sample_rate=44100"
	const codec = "-c:v libx264 -pix_fmt yuv420p -preset ultrafast -tune zerolatency -g 15 -bf 0 -c:a aac -ar 44100 -ac 1"
	cases := []struct {
		name   string
		muxer  []string
		spec   StreamSpec
		url    string
		expect string
	}{
		{"rtmp", []string{"-f", "flv"}, spec, "rtmp://127.0.0.1/live/x", head + " -t 2.000 " + codec + " -f flv rtmp://127.0.0.1/live/x"},
		{"rtsp走tcp", []string{"-f", "rtsp", "-rtsp_transport", "tcp"}, spec, "rtsp://127.0.0.1/live/x", head + " -t 2.000 " + codec + " -f rtsp -rtsp_transport tcp rtsp://127.0.0.1/live/x"},
		{"没有时长就不限制", []string{"-f", "flv"}, StreamSpec{Video: "h264", Audio: "aac"}, "rtmp://h/x", head + " " + codec + " -f flv rtmp://h/x"},
	}
	for _, tc := range cases {
		args, err := buildPushArgs(tc.muxer, tc.url, tc.spec)
		if err != nil || strings.Join(args, " ") != tc.expect {
			t.Fatalf("%s\n期望 %s\n实际 %s（%v）", tc.name, tc.expect, strings.Join(args, " "), err)
		}
	}
	norm := mustNormalize(t, spec)
	gen, err := buildGenerateArgs("/tmp/x.mkv", spec)
	if err != nil {
		t.Fatal(err)
	}
	push, err := buildPushArgs([]string{"-f", "flv"}, "rtmp://h/x", spec)
	if err != nil {
		t.Fatal(err)
	}
	enc := buildEncodeArgs(norm, false)
	if !containsRun(gen, enc) || !containsRun(push, enc) {
		t.Fatalf("生成文件和推流必须用同一份编码参数 %v\n生成 %v\n推流 %v", enc, gen, push)
	}
}

// containsRun 判断 args 里是否有连续出现的 run。
func containsRun(args, run []string) bool {
	for i := 0; i+len(run) <= len(args); i++ {
		if slices.Equal(args[i:i+len(run)], run) {
			return true
		}
	}
	return false
}

// TestPush_rejectsBadInputBeforeStarting 传输方式和规格不合法时，在启动 ffmpeg 之前就报错。
func TestPush_rejectsBadInputBeforeStarting(t *testing.T) {
	ctx := t.Context()
	if _, err := PushRTSP(ctx, "rtsp://h/x", StreamSpec{Video: "h264"}, "http"); err == nil || err.Error() != `RTSP 传输方式只能是 tcp 或 udp，实际是 "http"` {
		t.Fatalf("传输方式: %v", err)
	}
	if _, err := PushRTSP(ctx, "rtsp://h/x", StreamSpec{}, "tcp"); err == nil {
		t.Fatalf("空规格应当报错")
	}
	if _, err := PushRTMP(ctx, "rtmp://h/x", StreamSpec{Video: "vp8"}); err == nil {
		t.Fatalf("未知编码应当报错")
	}
}

// TestParseProbeJSON 从 ffprobe 的 JSON 里取出编码、标签、像素格式、画面、采样率和声道。
func TestParseProbeJSON(t *testing.T) {
	raw := `{"streams":[
		{"codec_type":"video","codec_name":"hevc","codec_tag_string":"hvc1","pix_fmt":"yuv420p","width":320,"height":240},
		{"codec_type":"audio","codec_name":"aac","codec_tag_string":"mp4a","sample_rate":"44100","channels":1}]}`
	got, err := parseProbeJSON([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	want := []ProbeStream{
		{CodecType: "video", CodecName: "hevc", CodecTag: "hvc1", PixFmt: "yuv420p", Width: 320, Height: 240},
		{CodecType: "audio", CodecName: "aac", CodecTag: "mp4a", SampleRate: 44100, Channels: 1},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%+v", got)
	}
	if _, err := parseProbeJSON([]byte(`{"streams":[{"sample_rate":"abc"}]}`)); err == nil || !strings.Contains(err.Error(), `sample_rate "abc" 不是整数`) {
		t.Fatalf("非法采样率应当报错: %v", err)
	}
	if _, err := parseProbeJSON([]byte("not json")); err == nil {
		t.Fatalf("非法 JSON 应当报错")
	}
}
