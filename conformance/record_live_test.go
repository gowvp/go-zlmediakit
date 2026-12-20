package conformance

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// recordLiveServer 关闭三种待测输出，避免自动创建的媒体源掩盖动态开启失败。
func recordLiveServer(t *testing.T) harness.Server {
	t.Helper()
	harness.RequireFFmpeg(t)
	return harness.StartServer(t, harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{
		hlsOverlay("protocol", "enable_hls_fmp4", "0"),
		hlsOverlay("protocol", "enable_ts", "0"),
		hlsOverlay("protocol", "enable_fmp4", "0"),
		hlsOverlay("protocol", "continue_push_ms", "0"),
		hlsOverlay("hls", "segDur", "1"),
		hlsOverlay("hls", "deleteDelaySec", "0"),
		hlsOverlay("general", "maxStreamWaitMS", "500"),
	}})
}

// recordLivePush 等到音视频轨道就绪再操作录制，确保后加的输出也能拿到轨道。
func recordLivePush(t *testing.T, srv harness.Server, stream string) *harness.Pusher {
	t.Helper()
	// 测试上下文会在清理前取消。推流先由 Stop 回收，再取消独立上下文。
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	push, err := harness.PushRTMP(ctx, "rtmp://"+harness.ServerAddr(srv, srv.Ports().RTMP)+"/live/"+stream, harness.StreamSpec{Video: "h264", Audio: "aac"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := push.Stop(); err != nil {
			t.Errorf("停止推流: %v %s", err, push.Logs())
		}
	})
	waitTracksReady(t, srv, stream)
	return push
}

// waitRecordSource 分别检查真实媒体源，避免只验证接口内部状态。
func waitRecordSource(t *testing.T, srv harness.Server, stream, schema string, want bool) {
	t.Helper()
	shellWaitFor(t, fmt.Sprintf("%s/%s online=%t", schema, stream, want), func() bool {
		res := shellAPI(t, srv, "isMediaOnline", "vhost", "__defaultVhost__", "app", "live", "stream", stream, "schema", schema)
		return res["code"] == float64(0) && res["online"] == want
	})
}

// recordLiveControl 逐字节检查控制接口的响应，防止只改状态却丢失错误信息。
func recordLiveControl(t *testing.T, srv harness.Server, stream, typ, api string) {
	t.Helper()
	want := "{\n\t\"code\" : 0,\n\t\"msg\" : \"success\",\n\t\"result\" : true\n}\n"
	if api == "on" || api == "off" {
		want = fmt.Sprintf("{\n\t\"code\" : 0,\n\t\"status\" : %t\n}\n", api == "on")
		api = "isRecording"
	}
	q := url.Values{"secret": {srv.Secret()}, "app": {"live"}, "stream": {stream}, "vhost": {"__defaultVhost__"}, "type": {typ}}
	if api == "startRecord" && typ == "2" && stream == "flv41" {
		q.Set("customized_path", "./www")
	}
	resp, err := hlsFetch(srv, "/index/api/"+api+"?"+q.Encode(), nil)
	if err != nil || resp.status != 200 || string(resp.body) != want {
		t.Fatalf("%s %s type=%s: HTTP %d %q，预期 %q，错误 %v", stream, api, typ, resp.status, resp.body, want, err)
	}
}

// TestRecordLive 同一推流上逐种开启和停止，保留旧读者以检查关输出时是否真的结束播放。
func TestRecordLive(t *testing.T) {
	srv := recordLiveServer(t)
	push := recordLivePush(t, srv, "flv41")
	for _, tc := range []struct{ typ, schema, path string }{
		{"2", "hls.fmp4", "/live/flv41/hls.fmp4.m3u8"},
		{"3", "fmp4", "/live/flv41.live.mp4"},
		{"4", "ts", "/live/flv41.live.ts"},
	} {
		t.Run(tc.schema, func(t *testing.T) {
			control := func(api string) { recordLiveControl(t, srv, "flv41", tc.typ, api) }
			control("off")
			waitRecordSource(t, srv, "flv41", tc.schema, false)
			control("startRecord")
			control("on")
			control("startRecord")
			waitRecordSource(t, srv, "flv41", tc.schema, true)
			checkEnd := recordLiveDecode(t, srv, tc.path)
			control("stopRecord")
			control("off")
			control("stopRecord")
			checkEnd()
			waitRecordSource(t, srv, "flv41", tc.schema, false)
			resp, err := hlsFetch(srv, tc.path, nil)
			if err != nil || resp.status != 404 {
				t.Fatalf("停止后 %s: HTTP %d %v", tc.path, resp.status, err)
			}
			waitRecordSource(t, srv, "flv41", "rtmp", true)
		})
	}
	if err := push.Stop(); err != nil {
		t.Fatal(err)
	}
	waitRecordSource(t, srv, "flv41", "rtmp", false)
}

// recordLiveDecode 复用真实 HLS 拼片和直播容器解码，保留直播连接直到服务端停止输出。
// 允许超长：取样与关流共用同一个响应体，避免断线重连掩盖旧读者没有退出的问题。
func recordLiveDecode(t *testing.T, srv harness.Server, path string) func() {
	t.Helper()
	var tracks []harness.ProbeStream
	checkEnd := func() {}
	if path == "/live/flv41/hls.fmp4.m3u8" {
		doc, err := checkHLSContainer(t, srv, "hls.fmp4.m3u8")
		if err != nil {
			t.Fatal(err)
		}
		tracks = doc.(map[string]any)["tracks"].([]harness.ProbeStream)
	} else {
		client := http.Client{Timeout: flvWait}
		resp, err := client.Get(srv.HTTPBaseURL() + path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = resp.Body.Close() // 尽力清理：读者保持到停流才释放连接
		})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s HTTP %d", path, resp.StatusCode)
		}
		clip := tsClip
		if path == "/live/flv41.live.mp4" {
			clip = mp4Clip
		}
		sample, err := clip(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		tracks, err = flvProbe(t, sample)
		if err != nil {
			t.Fatal(err)
		}
		checkEnd = func() {
			if n, err := io.Copy(io.Discard, resp.Body); err != nil {
				t.Fatalf("停止后读者未正常结束 %d: %v", n, err)
			}
		}
	}
	t.Logf("%s 解码轨道 %+v", path, tracks)
	// 动态开启时官方按现有轨道的查询顺序添加，和推流时自动创建的容器顺序不同。
	if len(tracks) != 2 || tracks[0].CodecName != "aac" || tracks[0].SampleRate != 44100 || tracks[1].CodecName != "h264" || tracks[1].Width != 320 || tracks[1].Height != 240 {
		t.Fatal("音视频轨道顺序或参数不一致")
	}
	return checkEnd
}

// TestRecordLiveErrors 真实流上检查越权、参数缺失、无流和不支持的类型，拒绝后不能开启或停止输出。
// 允许超长：各接口使用相同的参数表和错误码，按实际鉴权顺序逐一校验。
func TestRecordLiveErrors(t *testing.T) {
	srv := recordLiveServer(t)
	recordLivePush(t, srv, "flv41")
	for _, api := range recordAPIs {
		q := url.Values{"secret": {srv.Secret()}, "type": {"3"}, "vhost": {"__defaultVhost__"}, "app": {"live"}, "stream": {"flv41"}}
		check := func(key, value string, code int) {
			t.Helper()
			old := q.Get(key)
			if value == "" {
				q.Del(key)
			} else {
				q.Set(key, value)
			}
			resp, err := hlsFetch(srv, "/index/api/"+api+"?"+q.Encode(), nil)
			q.Set(key, old)
			var res map[string]any
			if err != nil || json.Unmarshal(resp.body, &res) != nil || res["code"] != float64(code) {
				t.Fatalf("%s %s=%q HTTP %d %q %v", api, key, value, resp.status, resp.body, err)
			}
			if key == "type" && value != "" && res["result"] != false && res["status"] != false {
				t.Fatalf("非法类型 %s: %v", value, res)
			}
		}
		if api == "stopRecord" {
			recordLiveControl(t, srv, "flv41", "3", "startRecord")
		}
		check("secret", "", -100)
		check("secret", "wrong", -100)
		if api == "stopRecord" {
			recordLiveControl(t, srv, "flv41", "3", "on")
			recordLiveControl(t, srv, "flv41", "3", "stopRecord")
		}
		for _, k := range []string{"type", "vhost", "app", "stream"} {
			check(k, "", -300)
		}
		check("stream", "missing", -500)
		code := -1
		if api == "isRecording" {
			code = 0
		}
		for _, typ := range []string{"5", "99", "-1"} {
			check("type", typ, code)
		}
	}
	recordLiveControl(t, srv, "flv41", "3", "off")
}

// TestRecordLiveParallel 同时对两路流做重复开关，断开其中一路后仍要能控制另一路。
func TestRecordLiveParallel(t *testing.T) {
	srv := recordLiveServer(t)
	push := recordLivePush(t, srv, "first")
	recordLivePush(t, srv, "second")
	recordLiveControl(t, srv, "first", "2", "startRecord")
	hlsWaitFile(t, srv, hlsRootDir+"/live/first/hls.fmp4.m3u8", func(index string) bool {
		return strings.Contains(index, `#EXT-X-MAP:URI="init.mp4"`) && strings.Contains(index, "#EXTINF:")
	})
	hlsWaitFile(t, srv, hlsRootDir+"/live/first/init.mp4", func(data string) bool { return strings.Contains(data, "ftyp") })
	var wg sync.WaitGroup
	for _, stream := range []string{"first", "second"} {
		for range 3 {
			wg.Go(func() {
				q := "?secret=" + url.QueryEscape(srv.Secret()) + "&app=live&vhost=__defaultVhost__&stream=" + stream + "&type=4"
				resp, err := hlsFetch(srv, "/index/api/startRecord"+q, nil)
				var res map[string]any
				if err != nil || json.Unmarshal(resp.body, &res) != nil || res["result"] != true {
					t.Errorf("并发开启 %s: %v %q", stream, err, resp.body)
				}
			})
		}
	}
	wg.Wait()
	for _, stream := range []string{"first", "second"} {
		waitRecordSource(t, srv, stream, "ts", true)
	}
	if err := push.Stop(); err != nil {
		t.Fatal(err)
	}
	waitRecordSource(t, srv, "first", "ts", false)
	waitRecordSource(t, srv, "first", "hls.fmp4", false)
	waitRecordSource(t, srv, "second", "ts", true)
	recordLiveControl(t, srv, "second", "4", "stopRecord")
	waitRecordSource(t, srv, "second", "ts", false)
}
