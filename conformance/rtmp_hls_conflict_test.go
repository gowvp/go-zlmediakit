package conformance

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

const (
	// conflictWindow 沿用双推实测的七秒窗口，跨过至少三个默认切片周期。
	conflictWindow = 7 * time.Second
	// conflictDir 让内存索引和实际切片都可以通过 HTTP 获取。
	conflictDir = "/live/dest/"
	// conflictRoot 是两种被测进程映射到的实际磁盘目录。
	conflictRoot = "/opt/media/bin/www" + conflictDir
)

// TestRTMPHLSConflict 关闭其他派生协议，只保留一种 HLS，避免其他协议的同名保护先触发。
func TestRTMPHLSConflict(t *testing.T) {
	harness.RequireFFmpeg(t)
	for _, schema := range []string{"hls", "hls.fmp4"} {
		t.Run(schema, func(t *testing.T) {
			hook := harness.StartHookServer(t)
			reply := fmt.Sprintf(`{"code":0,"stream_replace":"dest","continue_push_ms":0,"hls_save_path":"./www","enable_hls":%t,"enable_hls_fmp4":%t,"enable_rtsp":false,"enable_ts":false,"enable_fmp4":false}`, schema == "hls", schema == "hls.fmp4")
			hook.SetHandler("/index/hook/on_publish", harness.HookHandler{Body: []byte(reply)})
			c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "两个发布者竞争同一个 HLS 名称", Start: harness.StartOptions{Hook: hook, HookNames: []string{"on_publish"}}})
			c.Doc("在播时同名竞争，关闭后重用", func(srv harness.Server) (any, error) {
				first := conflictPublisher(t, srv, "second", 320)
				before := waitConflictHLS(t, srv, schema, "second", 320)
				late := conflictPublisher(t, srv, "first", 160)
				waitConflictExit(t, late)
				after := conflictRecovery(t, srv, schema)
				if err := first.Stop(); err != nil {
					return nil, err
				}
				waitRecordSource(t, srv, "dest", schema, false)
				next := conflictPublisher(t, srv, "first", 160)
				reused := waitConflictHLS(t, srv, schema, "first", 160)
				if err := next.Stop(); err != nil {
					return nil, err
				}
				waitRecordSource(t, srv, "dest", schema, false)
				return []any{before, after, reused}, srv.Alive()
			})
		})
	}
}

// conflictPublisher 仅改变视频尺寸，让解码结果能区分同名目标的两个输入。
func conflictPublisher(t *testing.T, srv harness.Server, name string, width int) *harness.Pusher {
	t.Helper()
	spec := mediaTracksStreams[0].spec
	spec.Width, spec.Height = width, width*3/4
	p, err := harness.PushRTMP(t.Context(), "rtmp://"+harness.ServerAddr(srv, srv.Ports().RTMP)+"/live/"+name, spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Stop() }) // 尽力清理：竞争失败的 FFmpeg 会收到断开的连接
	return p
}

// waitConflictExit 只接受竞争者在服务端关连接后异常退出，不能由测试主动停推来模拟成功。
func waitConflictExit(t *testing.T, p *harness.Pusher) {
	done := make(chan error, 1)
	go func() { done <- p.Wait() }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("竞争者自行正常退出")
		}
	case <-time.After(conflictWindow):
		t.Fatal("七秒后竞争者仍在推流")
	}
}

// waitConflictHLS 先等新源上线，再核对两条登记和实际切片，避免上一次关流后的旧文件误通过。
func waitConflictHLS(t *testing.T, srv harness.Server, schema, name string, width int) string {
	waitRecordSource(t, srv, "dest", schema, true)
	checkConflictOwner(t, srv, schema, name)
	remote, err := hlsFetch(srv, conflictDir+schema+".m3u8", nil)
	if err != nil || remote.status != 200 || !bytes.Contains(remote.body, []byte("#EXTINF")) {
		t.Fatalf("播放清单 HTTP %d %v", remote.status, err)
	}
	index := hlsWaitFile(t, srv, conflictRoot+schema+".m3u8", func(text string) bool {
		return strings.Contains(text, "#EXTINF") && !strings.Contains(text, "#EXT-X-ENDLIST")
	})
	checkConflictFrames(t, srv, schema, index, width)
	return name
}

// checkConflictOwner 限定同一应用、两个协议和真实输入地址，排除多余发布者。
func checkConflictOwner(t *testing.T, srv harness.Server, schema, name string) {
	rows, ok := shellAPI(t, srv, "getMediaList", "app", "live")["data"].([]any)
	expected := map[string]string{"rtmp": name, schema: "dest"}
	if !ok || len(rows) != len(expected) {
		t.Fatalf("来源数量错误 %v", rows)
	}
	for _, raw := range rows {
		r := raw.(map[string]any)
		kind := r["schema"].(string)
		if expected[kind] != r["stream"] || r["originUrl"] != "rtmp://__defaultVhost__/live/"+name {
			t.Fatalf("来源错误 %v", r)
		}
		delete(expected, kind)
	}
}

// conflictRecovery 官方第一份冲突切片可能无法解码。等持有者再写两片，逐片检查媒体内容，不能只看内存索引。
func conflictRecovery(t *testing.T, srv harness.Server, schema string) string {
	checkConflictOwner(t, srv, schema, "second")
	path := conflictRoot + schema + ".m3u8"
	last := hlsWaitFile(t, srv, path, func(index string) bool {
		return strings.Contains(index, "#EXTINF") && !strings.Contains(index, "#EXT-X-ENDLIST")
	})
	for range 2 {
		last = hlsWaitFile(t, srv, path, func(index string) bool {
			return strings.Contains(index, "#EXTINF") && !strings.Contains(index, "#EXT-X-ENDLIST") && latestConflictSegment(index) != latestConflictSegment(last)
		})
		checkConflictFrames(t, srv, schema, last, 320)
	}
	checkConflictOwner(t, srv, schema, "second")
	return "second"
}

// latestConflictSegment 取末条非注释路径。直播窗口最多几条，按清单行数线性处理。
func latestConflictSegment(index string) string {
	var last string
	for line := range strings.Lines(index) {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			last = line
		}
	}
	return last
}

// checkConflictFrames 从磁盘清单选取末片，通过 HTTP 读取真实数据。按解码帧核对尺寸，防止只看到初始化段的参数。
func checkConflictFrames(t *testing.T, srv harness.Server, schema, index string, width int) {
	t.Helper()
	seg := latestConflictSegment(index)
	items := []string{seg}
	if schema == "hls.fmp4" {
		items = []string{"init.mp4", seg}
	}
	var buf bytes.Buffer
	for _, item := range items {
		part, err := hlsFetch(srv, conflictDir+item, nil)
		if err != nil || part.status != 200 {
			t.Fatalf("%s HTTP %d %v", item, part.status, err)
		}
		buf.Write(part.body)
	}
	ctx, cancel := context.WithTimeout(t.Context(), flvWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-show_entries", "frame=media_type,width,height", "-of", "csv=p=0", "pipe:0")
	cmd.Stdin = &buf
	out, err := cmd.Output()
	video := fmt.Sprintf("video,%d,%d", width, width*3/4)
	frames := bytes.Count(out, []byte(video))
	if err != nil || frames == 0 || bytes.Count(out, []byte("video,")) != frames || !bytes.Contains(out, []byte("audio")) {
		t.Fatalf("切片 %s 解码失败，期望 %s，实际 %q，错误 %v", seg, video, out, err)
	}
	t.Logf("%s %s 有效视频帧 %d", seg, video, frames)
}
