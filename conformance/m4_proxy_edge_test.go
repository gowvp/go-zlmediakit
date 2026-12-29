package conformance

import (
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// m4MuteRate 是已录制静音 AAC 金样中单声道音频的采样率。
const m4MuteRate = 8000

// TestM4ProxyEarlyReader 等缺流通知到达才创建代理，原来的播放请求必须能直接解码，不靠重连补救。
func TestM4ProxyEarlyReader(t *testing.T) {
	harness.RequireFFmpeg(t)
	h := harness.StartHookServer(t)
	srv := harness.StartServer(t, harness.StartOptions{Hook: h, HookNames: []string{"on_stream_not_found"}})
	raw, camera := proxyCamera(t, srv, "rtsp")
	var reader sync.WaitGroup
	reader.Go(func() { cameraDecode(t, srv.HTTPBaseURL()+"/live/"+m4Stream+".live.flv") })
	defer reader.Wait()
	calls, err := h.WaitFor(owlPrefix+"on_stream_not_found", 1, rtmpReportWait)
	if err != nil || len(calls) != 1 {
		t.Fatalf("缺流通知次数 %d，错误 %v", len(calls), err)
	}
	var missing struct{ App, Stream string }
	if err := json.Unmarshal(calls[0].Body, &missing); err != nil || missing.App != "live" || missing.Stream != m4Stream {
		t.Fatalf("缺流通知归属错误 %v %v", missing, err)
	}
	m4EdgeProxy(t, srv, raw, "0")
	reader.Wait()
	m4RemoveProxy(t, srv)
	if err := camera.Stop(); err != nil {
		t.Fatal(err)
	}
}

// TestM4ProxyMute 固定无音频的 RTSP 摄像头，分别用开和关的代理验证静音轨由哪一端生成。
func TestM4ProxyMute(t *testing.T) {
	harness.RequireFFmpeg(t)
	for _, muted := range []string{"0", "1"} {
		t.Run(muted, func(t *testing.T) {
			srv := harness.StartServer(t, harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{
				hlsOverlay("protocol", "add_mute_audio", "0"), hlsOverlay("rtsp", "directProxy", "0"),
			}})
			raw := "rtsp://" + harness.ServerAddr(srv, srv.Ports().RTSP) + "/live/m4video"
			src, err := harness.PushRTSP(t.Context(), raw, harness.StreamSpec{Video: "h264", Width: 320, Height: 240, FPS: 15}, "tcp")
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := src.Stop(); err != nil {
					t.Error(err)
				}
			}()
			if ok, tracks := waitMediaInfoTracks(srv, "m4video"); !ok || len(tracks) != 1 {
				t.Fatalf("摄像头应当只有一条视频轨 %v", tracks)
			}
			m4EdgeProxy(t, srv, raw, muted)
			m4CheckMute(t, srv, muted == "1")
			m4RemoveProxy(t, srv)
		})
	}
}

// m4EdgeProxy 只改变代理的补音选项，避免改到摄像头的配置而误判。
func m4EdgeProxy(t *testing.T, srv harness.Server, raw, muted string) {
	t.Helper()
	add := shellAPI(t, srv, "addStreamProxy", "app", "live", "stream", m4Stream, "vhost", pusherVhost,
		"url", raw, "enable_hls", "0", "enable_audio", "1", "add_mute_audio", muted)
	if add["code"] != float64(0) {
		t.Fatalf("创建 RTSP 代理失败 %v", add)
	}
}

// m4CheckMute 截取两秒真实播放内容，检查视频可解码，并逐个比较静音包间隔和解码后的音量。
func m4CheckMute(t *testing.T, srv harness.Server, want bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), cameraTimeout)
	defer cancel()
	path := filepath.Join(t.TempDir(), "play.mp4")
	raw := "rtsp://" + harness.ServerAddr(srv, srv.Ports().RTSP) + "/live/" + m4Stream
	out, err := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-rtsp_transport", "tcp", "-i", raw, "-map", "0", "-t", "2", "-c", "copy", path).CombinedOutput()
	if err != nil {
		t.Fatalf("截取 RTSP 播放内容失败 %v %s", err, out)
	}
	out, err = exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-xerror", "-i", path, "-map", "0:v", "-f", "null", "-").CombinedOutput()
	if err != nil {
		t.Fatalf("解码 RTSP 视频失败 %v %s", err, out)
	}
	out, err = exec.CommandContext(ctx, "ffprobe", "-v", "error", "-count_frames", "-show_entries", "stream=codec_name,width,height,nb_read_frames:frame=media_type,key_frame,pts_time", "-of", "compact", path).CombinedOutput()
	if err != nil {
		t.Fatalf("统计解码帧失败 %v %s", err, out)
	}
	checkCodecFrames(t, "RTSP", string(out), "video", "stream|codec_name=h264|width=320|height=240|nb_read_frames=")
	clip := muteAnalyze(t, path)
	t.Logf("RTSP 输出轨道 %v，音频包间隔 %v ms", clip.Streams, clip.AudioDeltaMs)
	if !slices.Contains(clip.Streams, muteStream{Type: "video", Codec: "h264"}) {
		t.Fatalf("没有 H.264 视频 %v", clip.Streams)
	}
	if !want {
		if len(clip.Streams) != 1 {
			t.Fatalf("禁用补音后仍有额外轨道 %v", clip.Streams)
		}
		return
	}
	audio := muteStream{Type: "audio", Codec: "aac", SampleRate: m4MuteRate, Channels: 1}
	if len(clip.Streams) != 2 || !slices.Contains(clip.Streams, audio) || !slices.Equal(clip.AudioDeltaMs, []int64{muteFrameMS}) || clip.Quiet == nil || !*clip.Quiet {
		t.Fatalf("补出的音频不是 128 毫秒一帧的静音 AAC %v", clip)
	}
}

// m4RemoveProxy 在播放器退出后删除代理，确认两种输出都已下线。
func m4RemoveProxy(t *testing.T, srv harness.Server) {
	t.Helper()
	del := shellAPI(t, srv, "delStreamProxy", "key", pusherVhost+"/live/"+m4Stream)
	if del["code"] != float64(0) {
		t.Fatalf("删除代理失败 %v", del)
	}
	for _, schema := range []string{"rtsp", "rtmp"} {
		waitRecordSource(t, srv, m4Stream, schema, false)
	}
}
