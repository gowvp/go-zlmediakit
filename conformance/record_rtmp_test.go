package conformance

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

const (
	// recordLiveStream 给每个独立服务用同一个流名，便于精确比对回调和保存路径。
	recordLiveStream = "rtmp_record"
	// recordLiveRoot 是镜像内的录像目录，测试台在本机映射到服务自己的临时目录。
	recordLiveRoot = recordRootDir + "/record/live/" + recordLiveStream + "/"
	// recordLiveWait 限制本地推流和收尾的等待时间，避免链路失败时长时间占用端口。
	recordLiveWait = 8 * time.Second
)

// TestRecord_rtmp 用真实双轨推流验证录制控制、回溯任务、通知和两个文件的音视频解码。
func TestRecord_rtmp(t *testing.T) {
	harness.RequireFFmpeg(t)
	h := harness.StartHookServer(t)
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "发布并录制 RTMP 双轨流", Start: harness.StartOptions{Hook: h, HookNames: []string{"on_record_mp4"}}})
	c.Doc("RTMP 录制和回溯", func(srv harness.Server) (any, error) {
		p, err := harness.PushRTMP(t.Context(), "rtmp://"+harness.ServerAddr(srv, srv.Ports().RTMP)+"/live/"+recordLiveStream, harness.StreamSpec{Video: "h264", Audio: "aac"})
		if err != nil {
			return nil, err
		}
		defer func() {
			if err := p.Stop(); err != nil {
				t.Errorf("推流失败 %v %s", err, p.Logs())
			}
		}()
		waitTracksReady(t, srv, recordLiveStream)
		checkRecordContract(t, srv)
		args := []string{"vhost", "__defaultVhost__", "app", "live", "stream", recordLiveStream}
		call := func(api, typ string) map[string]any { return shellAPI(t, srv, api, append(args, "type", typ)...) }
		flow := []any{call("isRecording", "1"), call("startRecord", "5"), call("startRecord", "1"), call("isRecording", "1")}
		task := shellAPI(t, srv, "startRecordTask", append(args, "path", "clip.mp4", "back_ms", "3000", "forward_ms", "0")...)
		flow = append(flow, call("stopRecord", "1"), call("isRecording", "1"))
		t.Logf("录制接口 %v 任务 %v", flow, task)
		data, ok := task["data"].(map[string]any)
		path, valid := data["path"].(string)
		if !ok || !valid || !strings.HasSuffix(path, "/mp4_root/record/live/"+recordLiveStream+"/clip.mp4") {
			t.Fatalf("任务录像路径错误 %v", task)
		}
		data["path"] = "mp4_root/record/live/" + recordLiveStream + "/clip.mp4"
		checkRecordDecode(t, srv, recordLiveRoot+"clip.mp4", 0)
		checkRecordNotice(t, srv, h)
		return []any{flow, task}, nil
	})
}

// checkRecordNotice 核对回调的路径和真实文件属性，避免仅凭接口成功就通过测试。
func checkRecordNotice(t *testing.T, srv harness.Server, h *harness.HookServer) {
	t.Helper()
	calls, err := h.WaitFor(recordHookPath, 1, recordLiveWait)
	if err != nil {
		t.Fatal(err)
	}
	checkRecordFile(t, srv, recordLiveStream, calls[0].Body)
}

// recordClip 保留回调中的录像时长，便于与本地文件的最后一帧时间核对。
type recordClip struct {
	path    string
	seconds float64
}

// checkRecordFile 逐个核对回调和实际文件，返回本地副本供检查分片结构。
func checkRecordFile(t *testing.T, srv harness.Server, stream string, body []byte) recordClip {
	t.Helper()
	var info struct {
		FilePath string  `json:"file_path"`
		FileName string  `json:"file_name"`
		Folder   string  `json:"folder"`
		URL      string  `json:"url"`
		Size     int64   `json:"file_size"`
		Duration float64 `json:"time_len"`
		Stream   string  `json:"stream"`
		App      string  `json:"app"`
	}
	if err := json.Unmarshal(body, &info); err != nil {
		t.Fatal(err)
	}
	rel := recordFileRE.FindString(info.FilePath)
	if rel == "" || info.FilePath != info.Folder+rel || info.FileName != filepath.Base(rel) || info.URL != "record/live/"+stream+"/"+rel || info.Size <= 0 || info.Duration <= 0 || info.Stream != stream || info.App != "live" {
		t.Fatalf("录制回调与推流不符 %s", body)
	}
	t.Logf("回调 %s %d 字节 %g 秒", info.URL, info.Size, info.Duration)
	return recordClip{path: checkRecordDecode(t, srv, recordRootDir+"/record/live/"+stream+"/"+rel, info.Size), seconds: info.Duration}
}

// checkRecordDecode 从服务器取回成品，分别检查双轨参数和完整解码，防止只有容器头的空文件通过。
func checkRecordDecode(t *testing.T, srv harness.Server, remote string, size int64) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), recordLiveWait)
	defer cancel()
	path := filepath.Join(t.TempDir(), "file.mp4")
	if err := srv.CopyFrom(ctx, remote, path); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if size != 0 && size != st.Size() {
		t.Fatalf("回调大小 %d，实际 %d", size, st.Size())
	}
	tracks, err := harness.Probe(ctx, path, recordLiveWait)
	if err != nil {
		t.Fatal(err)
	}
	var video, audio bool
	for _, tr := range tracks {
		video = video || tr.CodecName == "h264" && tr.Width == 320 && tr.Height == 240
		audio = audio || tr.CodecName == "aac" && tr.SampleRate == 44100
	}
	if len(tracks) != 2 || !video || !audio {
		t.Fatalf("录像轨道错误 %+v", tracks)
	}
	cmd := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-xerror", "-abort_on", "empty_output_stream", "-i", path, "-map", "0:v", "-map", "0:a", "-f", "null", "-")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("解码失败 %v %s", err, out)
	}
	t.Logf("%s %d 字节，解码成功 %+v", remote, st.Size(), tracks)
	return path
}

// recordPushCmd 让被测进程合成双轨直播，避免拉流任务依赖外部网络或绝对文件路径。
const recordPushCmd = "%s -re -f lavfi -i %s -f lavfi -i sine=sample_rate=44100 -c:v libx264 -preset ultrafast -tune zerolatency -g 15 -c:a aac -f flv %s"

// TestRecord_ffmpeg 验证本机回推打开 MP4 后不用再调 startRecord，结束子进程就能收到真实文件通知。
func TestRecord_ffmpeg(t *testing.T) {
	harness.RequireFFmpeg(t)
	h := harness.StartHookServer(t)
	opts := append(harness.FFmpegOverlays(t), harness.ConfigOverlay{Section: "ffmpeg", Key: "record_push", Value: recordPushCmd},
		harness.ConfigOverlay{Section: "protocol", Key: "continue_push_ms", Value: "0"})
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "FFmpeg 回推并录制", Start: harness.StartOptions{Hook: h, HookNames: []string{"on_record_mp4"}, ExtraOverlays: opts}})
	c.Doc("本机回推和删除", func(srv harness.Server) (any, error) {
		dst := "rtmp://" + harness.ServerAddr(srv, srv.Ports().RTMP) + "/live/" + recordLiveStream
		add := shellAPI(t, srv, "addFFmpegSource", "src_url", "testsrc2=size=320x240:rate=15", "dst_url", dst, "ffmpeg_cmd_key", "ffmpeg.record_push", "timeout_ms", "5000", "enable_mp4", "1")
		data, ok := add["data"].(map[string]any)
		key, valid := data["key"].(string)
		if !ok || !valid || key == "" {
			t.Fatalf("回推失败 %v", add)
		}
		waitTracksReady(t, srv, recordLiveStream)
		state := shellAPI(t, srv, "isRecording", "vhost", "__defaultVhost__", "app", "live", "stream", recordLiveStream, "type", "1")
		del := shellAPI(t, srv, "delFFmpegSource", "key", key)
		t.Logf("回推状态 %v 删除 %v", state, del)
		if state["status"] != true {
			t.Fatalf("自动录制没有开启 %v", state)
		}
		checkRecordNotice(t, srv, h)
		return []any{add["code"], state, del}, nil
	})
}

// checkRecordContract 核对真实进程的录制目录配置，避免把清单中的路径模板当成已支持的配置。
func checkRecordContract(t *testing.T, srv harness.Server) {
	t.Helper()
	data, ok := shellAPI(t, srv, "getServerConfig")["data"].([]any)
	if !ok || len(data) != 1 {
		t.Fatal("配置响应异常")
	}
	cfg, ok := data[0].(map[string]any)
	_, hasPath := cfg["record.filePath"]
	if !ok || hasPath || cfg["protocol.mp4_save_path"] != "./mp4_root" {
		t.Fatalf("录像路径配置异常，模板存在=%v，实际路径=%v", hasPath, cfg["protocol.mp4_save_path"])
	}
	t.Log("未提供 record.filePath，protocol.mp4_save_path=./mp4_root")
}
