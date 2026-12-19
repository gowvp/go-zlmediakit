package webapi

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/ffmpeg"
	"github.com/gowvp/go-zlmediakit/internal/hls"
	"github.com/gowvp/go-zlmediakit/internal/media"
)

// postFFmpegForm 发送 POST 表单请求。
func postFFmpegForm(t *testing.T, reqURL string, form url.Values) map[string]any {
	t.Helper()
	resp, err := http.PostForm(reqURL, form)
	if err != nil {
		t.Fatalf("POST 失败: %v", err)
	}
	defer resp.Body.Close()

	var res map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		t.Fatalf("JSON 解码失败: %v", err)
	}
	return res
}

// TestAPI_FFmpegAPIs 测试 FFmpegSource 相关 HTTP 接口行为。
// 允许超长：集中测试缺参格式、空列表无 data 字段、协议拒绝错误与删除接口。
func TestAPI_FFmpegAPIs(t *testing.T) {
	e := startAPI(t, "", nil)

	// 1. 必填校验：验证逗号后无空格的错误提示
	res := postFFmpegForm(t, e.base+"/index/api/addFFmpegSource", url.Values{
		"secret":  {testSecret},
		"src_url": {"rtsp://127.0.0.1/live"},
	})
	if int(res["code"].(float64)) != codeInvalidArgs {
		t.Fatalf("缺必填期望 %d，实际 %v", codeInvalidArgs, res["code"])
	}
	wantMsg := `Required parameter missed: "src_url","dst_url","timeout_ms"`
	if res["msg"] != wantMsg {
		t.Fatalf("错误信息期望 %q，实际 %q", wantMsg, res["msg"])
	}

	// 2. 空列表检查：确认没有 data 键
	res = postFFmpegForm(t, e.base+"/index/api/listFFmpegSource", url.Values{"secret": {testSecret}})
	if int(res["code"].(float64)) != codeSuccess {
		t.Fatalf("listFFmpegSource 失败: %+v", res)
	}
	if _, ok := res["data"]; ok {
		t.Fatalf("空列表时不应出现 data 键: %+v", res)
	}

	// 3. 协议拒绝校验
	res = postFFmpegForm(t, e.base+"/index/api/addFFmpegSource", url.Values{
		"secret":     {testSecret},
		"src_url":    {"rtsp://127.0.0.1/in"},
		"dst_url":    {"http://127.0.0.1/out"},
		"timeout_ms": {"1000"},
	})
	if int(res["code"].(float64)) != codeOtherFailed || !strings.Contains(res["msg"].(string), "本服务只支持rtmp/rtsp/srt推流") {
		t.Fatalf("非推流协议应报错: %+v", res)
	}

	// 4. 删除不存在的任务：flag 应为 false
	res = postFFmpegForm(t, e.base+"/index/api/delFFmpegSource", url.Values{
		"secret": {testSecret},
		"key":    {"nonexistent_key"},
	})
	if int(res["code"].(float64)) != codeSuccess {
		t.Fatalf("delFFmpegSource 失败: %+v", res)
	}
	delData := res["data"].(map[string]any)
	if delData["flag"] != false {
		t.Fatalf("删除不存在任务 flag 应为 false: %+v", delData)
	}
}

// ffmpegOrigin 对外仍是普通推流来源，录制请求必须转给它的真实转协议器。
type ffmpegOrigin struct {
	apiOrigin
	mux *media.Muxer
}

// Muxer 返回本路流的转协议器，测试通过工厂观察真正发出的录制请求。
func (o *ffmpegOrigin) Muxer() *media.Muxer { return o.mux }

// TestRegistryChild 在子进程中等父进程终止，超时只为父进程意外退出时兜底。
func TestRegistryChild(t *testing.T) {
	if os.Getenv("FFMPEG_REGISTRY_CHILD") == "1" {
		<-time.After(2 * waitLimit)
	}
}

// sourceRegistryAPI 构造独立注册表和受控的真实子进程，避免用网络拉流干扰注册时序。
func sourceRegistryAPI(t *testing.T) (*testEnv, *ffmpeg.SourceManager, *media.Registry) {
	t.Helper()
	t.Setenv("FFMPEG_REGISTRY_CHILD", "1")
	reg := media.NewRegistry(nil)
	mgr := ffmpeg.NewSourceManager(nil)
	mgr.SetBin(os.Args[0])
	mgr.SetTemplate("%s -test.run=^TestRegistryChild$ -- %s %s")
	e := startAPI(t, "", func(o *Options) { o.Media = reg; o.FFmpeg = mgr })
	return e, mgr, reg
}

// IsRecording 读取转协议器当前实际持有的输出，不能依赖请求参数判断是否录制。
func (o *ffmpegOrigin) IsRecording(k media.RecordKind) bool {
	if k == media.RecordHLS {
		return o.mux.IsRecording(media.OutputHLS)
	}
	return o.mux.IsRecording(media.OutputMP4)
}

// TestSourceRegistry 以实际注册事件驱动成功和关闭，缺录制器时不能凭开关返回已录制。
func TestSourceRegistry(t *testing.T) {
	for _, tc := range []struct {
		hls, mp4         string
		wantHLS, wantMP4 int32
	}{
		{"1", "1", 1, 1}, {"2abc", "true", 1, 0}, {"0", "-2", 0, 1},
	} {
		t.Run(tc.hls+"_"+tc.mp4, func(t *testing.T) {
			var hls, mp4 atomic.Int32
			src := media.NewSource("rtmp", media.MediaTuple{App: "live", Stream: "reg"}, false, nil)
			mux := media.NewMuxer(src.Tuple(), media.ProtocolOption{MaxTrack: 2}, map[media.OutputKind]media.OutputFactory{
				media.OutputHLS: func(media.MediaTuple, media.ProtocolOption) media.Output { hls.Add(1); return nil },
				media.OutputMP4: func(media.MediaTuple, media.ProtocolOption) media.Output { mp4.Add(1); return nil },
			}, media.MuxerConfig{Sink: media.SinkConfig{WaitTrackReady: waitLimit}}, media.MuxerEvents{})
			defer mux.Close()
			origin := &ffmpegOrigin{apiOrigin: apiOrigin{typ: media.OriginRTMPPush, closeOK: true}, mux: mux}
			src.SetOrigin(origin)
			checkSourceRegistry(t, src, tc.hls, tc.mp4)
			if hls.Load() != tc.wantHLS || mp4.Load() != tc.wantMP4 || origin.closed.Load() != 1 {
				t.Fatalf("录制请求 HLS=%d MP4=%d，来源关闭次数=%d", hls.Load(), mp4.Load(), origin.closed.Load())
			}
		})
	}
}

// checkSourceRegistry 延迟注册超过 250 毫秒，验证 HTTP 来源字段和原始推流控制都还有效。
func checkSourceRegistry(t *testing.T, src *media.Source, hls, mp4 string) {
	t.Helper()
	e, mgr, reg := sourceRegistryAPI(t)
	const delay = 350 * time.Millisecond
	now := time.Now()
	registered := make(chan error, 1)
	timer := time.AfterFunc(delay, func() { registered <- reg.Register(src) })
	defer timer.Stop()
	res := e.apiJSON(t, "/index/api/addFFmpegSource?src_url=live-in&dst_url=rtmp://127.0.0.1/live/reg&timeout_ms=1600&enable_hls="+hls+"&enable_mp4="+mp4)
	elapsed := time.Since(now)
	if err := <-registered; err != nil {
		t.Fatal(err)
	}
	defer reg.Unregister(src)
	if res["code"] != float64(0) || elapsed < delay {
		t.Fatalf("提前返回或未注册 %v %v", res, elapsed)
	}
	key := res["data"].(map[string]any)["key"].(string)
	defer mgr.DelSource(key)
	info := e.apiJSON(t, "/index/api/getMediaInfo?schema=rtmp&vhost=__defaultVhost__&app=live&stream=reg")
	if info["originTypeStr"] != "ffmpeg_pull" || info["originUrl"] != "live-in" || info["isRecordingHLS"] != false || info["isRecordingMP4"] != false {
		t.Errorf("来源或录制状态错误 %v", info)
	}
	if !src.Close(true) || mgr.ListSource() != nil || src.OriginType() != media.OriginRTMPPush {
		t.Errorf("关闭后仍绑定 %v", mgr.ListSource())
	}
}

// TestSourceRegistryReplace 验证旧流注销后恢复原来源，重加同一目标时旧流的关闭事件不能误删新任务。
func TestSourceRegistryReplace(t *testing.T) {
	e, mgr, reg := sourceRegistryAPI(t)
	tuple := media.MediaTuple{App: "live", Stream: "same"}
	const path = "/index/api/addFFmpegSource?dst_url=rtmp://127.0.0.1/live/same&timeout_ms=1600&src_url="
	var old *media.Source
	for _, name := range []string{"one", "two"} {
		src := media.NewSource(media.SchemaRTMP, tuple, false, nil)
		src.SetOrigin(&apiOrigin{typ: media.OriginRTMPPush, closeOK: true})
		if err := reg.Register(src); err != nil {
			t.Fatal(err)
		}
		reply := e.apiJSON(t, path+name)
		if reply["code"] != float64(0) {
			t.Fatal(reply)
		}
		key := reply["data"].(map[string]any)["key"].(string)
		defer mgr.DelSource(key)
		if src.OriginURL() != name {
			t.Fatalf("来源=%s 期望=%s", src.OriginURL(), name)
		}
		if old != nil && (!old.Close(true) || len(mgr.ListSource()) != 1) {
			t.Fatal("旧流误删了新任务")
		}
		if !reg.Unregister(src) || src.OriginType() != media.OriginRTMPPush {
			t.Fatal("注销时未恢复原始来源")
		}
		if !mgr.DelSource(key) || mgr.ListSource() != nil {
			t.Fatal("注销不应删除拉流任务，主动删除应成功")
		}
		old = src
	}
}

// TestSourceRegistryHLS 接入现有 HLS 录制器，核对有输出和缺少工厂时返回的实际状态。
func TestSourceRegistryHLS(t *testing.T) {
	e, mgr, reg := sourceRegistryAPI(t)
	env := &hls.Env{Config: e.cfg, Registry: reg, AbsolutePath: func(rel, root string) string { return filepath.Join(e.dir, rel) }}
	src := media.NewSource(media.SchemaRTMP, media.MediaTuple{App: "live", Stream: "hls"}, false, nil)
	mux := media.NewMuxer(src.Tuple(), media.ProtocolOption{MaxTrack: 2}, map[media.OutputKind]media.OutputFactory{
		media.OutputHLS: env.Factory(),
	}, media.MuxerConfig{Sink: media.SinkConfig{WaitTrackReady: waitLimit}}, media.MuxerEvents{})
	defer mux.Close()
	src.SetOrigin(&ffmpegOrigin{apiOrigin: apiOrigin{typ: media.OriginRTMPPush}, mux: mux})
	if err := reg.Register(src); err != nil {
		t.Fatal(err)
	}
	defer reg.Unregister(src)
	if mux.HasOutputs() {
		t.Fatal("没有请求录制前不应有输出")
	}
	reply := e.apiJSON(t, "/index/api/addFFmpegSource?dst_url=rtmp://127.0.0.1/live/hls&timeout_ms=1500&src_url=input&enable_hls=1&enable_mp4=1")
	if reply["code"] != float64(0) {
		t.Fatal(reply)
	}
	key := reply["data"].(map[string]any)["key"].(string)
	defer mgr.DelSource(key)
	info := e.apiJSON(t, "/index/api/getMediaInfo?schema=rtmp&vhost=__defaultVhost__&app=live&stream=hls")
	if info["isRecordingHLS"] != true || info["isRecordingMP4"] != false || !mux.IsRecording(media.OutputHLS) {
		t.Errorf("录制状态有误 %v", info)
	}
	if src.Close(true) || len(mgr.ListSource()) != 1 {
		t.Error("来源拒绝关闭时仍应保留任务")
	}
	if !mgr.DelSource(key) || src.OriginType() != media.OriginRTMPPush {
		t.Error("主动删除后应解除绑定")
	}
}
