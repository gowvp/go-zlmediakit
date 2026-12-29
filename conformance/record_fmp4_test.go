package conformance

import (
	"context"
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/tools/mediadiff/probe"
)

const (
	// 15 fps 的无 B 帧样片每帧约 67 毫秒，单包间距不能跨过两帧。
	recordMaxGapMS = 100
	// 允许封装器起点和音频收尾有少量帧差，超过三帧就报错。
	recordMaxSkewMS = 200
	// 固定时长跨过第一次换片，第二个文件也能获得完整的音视频。
	recordAutoDuration = 3500 * time.Millisecond
)

// recordBoxOrder 限定每个媒体片都由一对完整的 moof 和 mdat 构成，片数取决于实际推流时长。
var recordBoxOrder = regexp.MustCompile(`^ftyp free moov( moof mdat)+ mfra$`)

// TestRecord_fmp4 用同一双轨源检查两种录制入口，自动录像在断流时收尾，手动录像在停止后还要能继续推流。
func TestRecord_fmp4(t *testing.T) {
	harness.RequireFFmpeg(t)
	for _, tc := range []struct{ auto, frag, fast string }{
		{"1", "1", "0"}, {"1", "0", "1"}, {"0", "1", "1"}, {"0", "0", "0"},
	} {
		t.Run("auto"+tc.auto+"_frag"+tc.frag+"_fast"+tc.fast, func(t *testing.T) {
			h := harness.StartHookServer(t)
			srv := harness.StartServer(t, harness.StartOptions{
				Hook: h, HookNames: []string{"on_record_mp4"},
				ExtraOverlays: []harness.ConfigOverlay{
					hlsOverlay("protocol", "enable_mp4", tc.auto),
					hlsOverlay("protocol", "mp4_max_second", "1"),
					hlsOverlay("protocol", "continue_push_ms", "0"),
					hlsOverlay("record", "enableFmp4", tc.frag),
					hlsOverlay("record", "fastStart", tc.fast),
				},
			})
			clips := finishRecording(t, srv, h, tc.auto == "1")
			if tc.auto == "0" {
				checkEventPrefix(t, clips)
			}
			videoFrames := 0
			for _, clip := range clips {
				checkRecordLayout(t, clip.path, tc.frag == "1", tc.fast == "1")
				videoFrames += checkRecordClock(t, clip)
			}
			// 3.5 秒乘 15 fps 是 52.5 帧，末帧是否保留取决于 ffmpeg 的取整。
			if tc.auto == "1" && videoFrames != 52 && videoFrames != 53 {
				t.Fatalf("两段录像共 %d 帧，预期 52 或 53 帧", videoFrames)
			}
		})
	}
}

// 允许超长：手动请求、即时回溯、停流和回调顺序共同决定取帧边界，放在一起便于核查。
// finishRecording 让自动录像自然结束，手动录像在换片后主动停止，两条路径都要能读回完整的末片。
func finishRecording(t *testing.T, srv harness.Server, h *harness.HookServer, auto bool) []recordClip {
	t.Helper()
	var clips []recordClip
	if auto {
		pushAutoRecording(t, srv)
	} else {
		push := recordLivePush(t, srv, recordLiveStream)
		recordLiveControl(t, srv, recordLiveStream, "1", "off")
		recordLiveControl(t, srv, recordLiveStream, "1", "startRecord")
		recordLiveControl(t, srv, recordLiveStream, "1", "on")
		if _, err := h.WaitFor(recordHookPath, 1, recordLiveWait); err != nil {
			t.Fatal(err)
		}
		waitRecordTail(t, srv)
		before := recordPosition(t, srv)
		start := time.Now()
		task := shellAPI(t, srv, "startRecordTask", "vhost", "__defaultVhost__", "app", "live", "stream", recordLiveStream,
			"path", "clip.mp4", "back_ms", "3000", "forward_ms", "0")
		elapsed := time.Since(start)
		t.Logf("回溯请求 %s，耗时 %s，视频/音频累计帧数 %v → %v", start.Format(time.RFC3339Nano), elapsed, before, recordPosition(t, srv))
		if task["code"] != float64(0) {
			t.Fatalf("事件录像失败 %v", task)
		}
		recordLiveControl(t, srv, recordLiveStream, "1", "stopRecord")
		recordLiveControl(t, srv, recordLiveStream, "1", "off")
		waitRecordSource(t, srv, recordLiveStream, "rtmp", true)
		clips = append(clips, recordClip{path: checkRecordDecode(t, srv, recordLiveRoot+"clip.mp4", 0)})
		if err := push.Stop(); err != nil {
			t.Fatalf("推流失败 %v %s", err, push.Logs())
		}
	}
	waitRecordSource(t, srv, recordLiveStream, "rtmp", false)
	calls, err := h.WaitFor(recordHookPath, 2, recordLiveWait)
	if err != nil || len(h.Records()) != 2 {
		t.Fatalf("录像回调 %d 次，预期两次，错误 %v", len(h.Records()), err)
	}
	for _, call := range calls {
		clips = append(clips, checkRecordFile(t, srv, recordLiveStream, call.Body))
	}
	return clips
}

// pushAutoRecording 给音视频指定相同的结束时刻，避免中断双 lavfi 输入时额外排出已缓存的音频。
func pushAutoRecording(t *testing.T, srv harness.Server) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), recordLiveWait)
	defer cancel()
	addr := "rtmp://" + harness.ServerAddr(srv, srv.Ports().RTMP) + "/live/" + recordLiveStream
	push, err := harness.PushRTMP(ctx, addr, harness.StreamSpec{Video: "h264", Audio: "aac", Duration: recordAutoDuration})
	if err != nil {
		t.Fatal(err)
	}
	if err := push.Wait(); err != nil {
		t.Fatalf("推流失败 %v %s", err, push.Logs())
	}
}

// waitRecordTail 按最慢轨道的实际帧数等末片，避免回调刚到就停推导致末片只有一个关键帧。
func waitRecordTail(t *testing.T, srv harness.Server) {
	t.Helper()
	frames := func() float64 {
		info := shellAPI(t, srv, "getMediaInfo", "schema", "rtmp", "vhost", "__defaultVhost__", "app", "live", "stream", recordLiveStream)
		tracks, ok := info["tracks"].([]any)
		if !ok || len(tracks) != 2 {
			t.Fatalf("录像双轨异常 %v", info)
		}
		return min(tracks[0].(map[string]any)["frames"].(float64), tracks[1].(map[string]any)["frames"].(float64))
	}
	start := frames()
	shellWaitFor(t, "末片至少再收到 8 帧", func() bool { return frames() >= start+8 })
}

// checkRecordLayout 按每个盒子声明的字节数遍历整个小样片，截断、尾部垃圾和空分片都不能通过。
func checkRecordLayout(t *testing.T, path string, frag, fast bool) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var boxes []string
	for len(data) > 0 {
		if len(data) < 8 {
			t.Fatalf("录像末尾剩 %d 字节", len(data))
		}
		size := int(binary.BigEndian.Uint32(data))
		kind := string(data[4:8])
		if size < 8 || size > len(data) || (kind == "mdat" || kind == "moof") && size == 8 {
			t.Fatalf("%s 长度 %d，剩余 %d 字节", kind, size, len(data))
		}
		boxes = append(boxes, kind)
		data = data[size:]
	}
	t.Logf("录像顶层盒子 %v", boxes)
	if frag {
		if !recordBoxOrder.MatchString(strings.Join(boxes, " ")) {
			t.Fatalf("分片录像结构异常 %v", boxes)
		}
		return
	}
	want := []string{"ftyp", "free", "mdat", "moov", "free"}
	if fast {
		want = []string{"ftyp", "free", "moov", "mdat", "free"}
	}
	if !slices.Equal(boxes, want) {
		t.Fatalf("普通 MP4 fastStart=%t，盒子 %v", fast, boxes)
	}
}

// checkRecordClock 用没有 B 帧的固定源检查每包显示和解码时间，跨片也要连续，允许音视频收尾相差少量帧。
func checkRecordClock(t *testing.T, clip recordClip) int {
	t.Helper()
	m, err := probe.Run(t.Context(), clip.path, probe.Options{})
	if err != nil {
		t.Fatal(err)
	}
	last := map[int]int64{}
	count := map[int]int{}
	for _, p := range m.Packets {
		delta := p.DTSMs - last[p.Stream]
		if !p.HasDTS || !p.HasPTS || p.PTSMs != p.DTSMs || delta < 0 || delta > recordMaxGapMS {
			t.Fatalf("录像时间不连续，上一个 DTS %d，当前 %+v", last[p.Stream], p)
		}
		if count[p.Stream] == 0 {
			t.Logf("轨道 %d 首包 PTS=%dms 关键帧=%t", p.Stream, p.PTSMs, p.Key)
			if p.Stream == muteFirstIndex(m, "video") && !p.Key {
				t.Fatal("视频没有从关键帧开始")
			}
		}
		last[p.Stream] = p.DTSMs
		count[p.Stream]++
	}
	t.Logf("录像时长 %d ms，各轨包数 %v，末包 PTS=DTS(ms) %v", m.DurationMs, count, last)
	if delta := last[0] - last[1]; len(last) != 2 || min(last[0], last[1]) <= 0 || delta < -recordMaxSkewMS || delta > recordMaxSkewMS {
		t.Fatalf("音画时长异常 %v", last)
	}
	// 事件录像没有回调。普通 MP4 时间基换算有 1 毫秒的舍入差，回调还会经过 float32。
	if end := max(last[0], last[1]); clip.seconds > 0 && math.Abs(clip.seconds*1000-float64(end)) > 2 {
		t.Fatalf("回调时长 %g 秒，末包 DTS %d 毫秒", clip.seconds, end)
	}
	for _, stream := range m.Streams {
		if stream.Type == "video" {
			return count[stream.Index]
		}
	}
	t.Fatal("没有视频轨道")
	return 0
}

// TestRecordRestart 关闭录制进程后再从新进程点播成片，避免把直播缓存误认成文件读回。
func TestRecordRestart(t *testing.T) {
	harness.RequireFFmpeg(t)
	for _, mode := range []string{"1", "0"} {
		t.Run("enableFmp4="+mode, func(t *testing.T) {
			h := harness.StartHookServer(t)
			srv := harness.StartServer(t, harness.StartOptions{
				Hook: h, HookNames: []string{"on_record_mp4"},
				ExtraOverlays: []harness.ConfigOverlay{
					hlsOverlay("protocol", "enable_mp4", "1"),
					hlsOverlay("protocol", "continue_push_ms", "0"),
					hlsOverlay("record", "enableFmp4", mode),
					hlsOverlay("record", "fastStart", "0"),
				},
			})
			pushAutoRecording(t, srv)
			calls, err := h.WaitFor(recordHookPath, 1, recordLiveWait)
			if err != nil {
				t.Fatal(err)
			}
			clip := checkRecordFile(t, srv, recordLiveStream, calls[0].Body)
			checkRecordLayout(t, clip.path, mode == "1", false)
			checkRecordClock(t, clip)
			ctx, cancel := context.WithTimeout(t.Context(), recordFileTimeout)
			defer cancel()
			if err := srv.Close(ctx); err != nil {
				t.Fatal(err)
			}
			playSavedRecording(t, clip.path)
		})
	}
}

// playSavedRecording 把独立副本装入全新的服务目录，用客户端实际解码 RTMP 音视频。
func playSavedRecording(t *testing.T, path string) {
	t.Helper()
	srv := harness.StartServer(t, harness.StartOptions{})
	dir := filepath.Dir(path)
	if err := harness.InstallFixture(t.Context(), srv, dir); err != nil {
		t.Fatal(err)
	}
	rel := filepath.Base(dir) + "/" + filepath.Base(path)
	res := shellAPI(t, srv, "loadMP4File", "vhost", "__defaultVhost__", "app", "live", "stream", recordLiveStream,
		"enable_hls", "0", "file_repeat", "1", "file_path", rel)
	t.Logf("新进程加载录像 %v", res)
	if res["code"] != float64(0) {
		t.Fatal("点播加载失败")
	}
	waitTracksReady(t, srv, recordLiveStream)
	if err := vodDecode(t.Context(), "rtmp", "rtmp://"+harness.ServerAddr(srv, srv.Ports().RTMP)+"/live/"+recordLiveStream); err != nil {
		t.Fatal(err)
	}
}

// checkEventPrefix 比较同一次推流的事件文件和连续录像末片，避免把丢失中间画面解释为请求时差。
func checkEventPrefix(t *testing.T, clips []recordClip) {
	t.Helper()
	if len(clips) != 3 {
		t.Fatalf("预期一次事件和两片连续录像，实际 %d", len(clips))
	}
	event := recordPictures(t, clips[0].path, false)
	tail := recordPictures(t, clips[2].path, false)
	t.Logf("回溯 %d 帧，连续末片 %d 帧", len(event), len(tail))
	if len(event) == 0 || len(event) > len(tail) || !slices.Equal(event, tail[:len(event)]) {
		t.Fatal("回溯录像不匹配连续录像的关键帧和后续画面")
	}
}
