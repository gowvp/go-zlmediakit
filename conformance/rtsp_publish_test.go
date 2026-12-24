package conformance

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
)

const (
	// cameraPolicy 缩短回收窗口，录制由发布回调显式开启。
	cameraPolicy = `{"code":0,"enable_mp4":true,"continue_push_ms":0}`
	// cameraTimeout 给播放器探测和解码双轨留出时间。
	cameraTimeout = 12 * time.Second
)

// cameraServer 把保活和切片周期缩短，让持续推流覆盖多个周期，按用例隔离文件。
func cameraServer(t *testing.T, policy string) (harness.Server, *harness.HookServer) {
	t.Helper()
	harness.RequireFFmpeg(t)
	h := harness.StartHookServer(t)
	h.SetHandler(authHookPath+"on_publish", harness.HookHandler{StatusCode: 200, Body: []byte(policy)})
	srv := harness.StartServer(t, harness.StartOptions{EnableRTSPS: true, Hook: h, HookNames: []string{"on_publish", "on_record_mp4"},
		ExtraOverlays: []harness.ConfigOverlay{
			hlsOverlay("hls", "segDur", "1"), hlsOverlay("hls", "deleteDelaySec", "1"),
			hlsOverlay("rtsp", "keepAliveSecond", "2"),
		}})
	return srv, h
}

// cameraPush 直接推送合成双轨，返回断电操作，强制中断进程以免发送 TEARDOWN。
func cameraPush(t *testing.T, srv harness.Server, name string, secure bool) func() {
	t.Helper()
	addr := "rtsp://" + harness.ServerAddr(srv, srv.Ports().RTSP)
	if secure {
		addr = "rtsps://" + harness.ServerAddr(srv, srv.Ports().Shell)
	}
	ctx, cancel := context.WithCancel(t.Context())
	args := []string{"-v", "error", "-re", "-f", "lavfi", "-i", "testsrc=size=320x240:rate=25", "-f", "lavfi", "-i", "sine=sample_rate=44100", "-c:v", "libx264", "-pix_fmt", "yuv420p", "-preset", "ultrafast", "-tune", "zerolatency", "-g", "25", "-bf", "0", "-c:a", "aac", "-f", "rtsp", "-rtsp_transport", "tcp"}
	// 镜像与本机均使用项目自签证书，只在测试台回环端口关闭验证。
	if secure {
		args = append(args, "-tls_verify", "0")
	}
	p := exec.CommandContext(ctx, "ffmpeg", append(args, addr+"/live/"+name)...)
	var logs strings.Builder
	p.Stderr = &logs
	if err := p.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	stop := sync.OnceFunc(func() {
		cancel()
		if err := p.Wait(); err == nil || logs.Len() != 0 {
			t.Errorf("推流异常结束 %v %s", err, logs.String())
		}
	})
	t.Cleanup(stop)
	if ok, tr := waitMediaInfoTracks(srv, name); !ok || len(tr) != 2 {
		t.Fatalf("RTSP 双轨未登记 %s", name)
	}
	return stop
}

// cameraOnline 用明确的在线状态判断回收结果，避免把查询失败当成注销。
func cameraOnline(t *testing.T, srv harness.Server, name, schema string) bool {
	t.Helper()
	r := shellAPI(t, srv, "isMediaOnline", "vhost", "__defaultVhost__", "app", "live", "stream", name, "schema", schema)
	online, ok := r["online"].(bool)
	if !ok || r["code"] != float64(0) {
		t.Fatalf("查询失败 %+v", r)
	}
	return online
}

// TestRTSPPublishOutputs 对两种输入分别并发拉四个出口，结束后解码真实录制成品。
func TestRTSPPublishOutputs(t *testing.T) {
	for _, name := range []string{"rtsp", "rtsps"} {
		t.Run(name, func(t *testing.T) {
			srv, h := cameraServer(t, cameraPolicy)
			stop := cameraPush(t, srv, name, name == "rtsps")
			waitTracksReady(t, srv, name)
			index := hlsRootDir + "/live/" + name + "/hls.m3u8"
			hlsWaitFile(t, srv, index, func(s string) bool { return strings.Contains(s, ".ts") })
			var readers sync.WaitGroup
			for _, u := range []string{
				"rtsp://" + harness.ServerAddr(srv, srv.Ports().RTSP) + "/live/" + name,
				"rtmp://" + harness.ServerAddr(srv, srv.Ports().RTMP) + "/live/" + name,
				srv.HTTPBaseURL() + "/live/" + name + ".live.flv",
				srv.HTTPBaseURL() + "/live/" + name + "/hls.m3u8",
			} {
				readers.Go(func() { cameraDecode(t, u) })
			}
			readers.Wait()
			stop()
			cameraRecording(t, srv, h, name)
			if err := hlsWaitGone(t, srv, index); err != nil {
				t.Fatal(err)
			}
			for _, schema := range []string{"rtsp", "rtmp", "hls"} {
				if cameraOnline(t, srv, name, schema) {
					t.Errorf("%s 没有注销", schema)
				}
			}
		})
	}
}

// cameraDecode 用一秒解码窗口比较轨道参数和有效帧，直播加入时刻不同，帧数只取下限。
func cameraDecode(t *testing.T, u string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), cameraTimeout)
	defer cancel()
	args := []string{"-v", "error", "-analyzeduration", "1000000", "-read_intervals", "%+1", "-count_frames", "-show_entries", "stream=codec_name,width,height,sample_rate,nb_read_frames", "-of", "compact"}
	if strings.HasPrefix(u, "rtsp://") {
		args = append(args, "-rtsp_transport", "tcp")
	}
	// 测试只连接隔离回环服务的自签名证书，和cameraPush一致。
	if strings.HasPrefix(u, "rtmps://127.0.0.1:") {
		args = append(args, "-tls_verify", "0")
	}
	out, err := exec.CommandContext(ctx, "ffprobe", append(args, u)...).CombinedOutput()
	t.Logf("%s 解码一秒 %v %s", u, err, out)
	for _, pattern := range []string{`codec_name=h264\|width=320\|height=240\|nb_read_frames=[1-9][0-9]+`, `codec_name=aac\|sample_rate=44100\|nb_read_frames=[1-9][0-9]+`} {
		if err != nil || !regexp.MustCompile(pattern).Match(out) {
			t.Errorf("%s 双轨解码失败 %v %s", u, err, out)
			return
		}
	}
}

// cameraRecording 同时核对回调归属、真实大小、全片解码和双轨帧数。
func cameraRecording(t *testing.T, srv harness.Server, h *harness.HookServer, name string) {
	t.Helper()
	calls, err := h.WaitFor(recordHookPath, 1, recordLiveWait)
	if err != nil {
		t.Fatal(err)
	}
	var info struct {
		URL      string  `json:"url"`
		Size     int64   `json:"file_size"`
		Duration float64 `json:"time_len"`
	}
	if err := json.Unmarshal(calls[0].Body, &info); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(info.URL, "record/live/"+name+"/") || info.Size <= 0 || info.Duration <= 0 {
		t.Fatalf("录制回调不符 %+v", info)
	}
	t.Logf("成片 %+v", info)
	path := recordRootDir + "/" + info.URL
	checkRecordDecode(t, srv, path, info.Size)
	local := filepath.Join(t.TempDir(), "camera.mp4")
	if err := srv.CopyFrom(t.Context(), path, local); err != nil {
		t.Fatal(err)
	}
	cameraDecode(t, local)
}

// 允许超长：按三个发布回调依次建立允许、拒绝和直通的连接，共用一台服务核对跨流隔离。
// TestRTSPPublishPolicy 同时保留一条允许的流，确认拒绝和禁用只影响对应来源，不能混录。
func TestRTSPPublishPolicy(t *testing.T) {
	srv, h := cameraServer(t, cameraPolicy)
	stop := cameraPush(t, srv, "allow", false)
	waitTracksReady(t, srv, "allow")
	addr := harness.ServerAddr(srv, srv.Ports().RTSP)
	h.SetHandler(authHookPath+"on_publish", harness.HookHandler{StatusCode: 200, Body: []byte(`{"code":-1,"msg":"no"}`)})
	denied, err := rtspwire.NewPublisher(addr, "rtsp://"+addr+"/live/rejected")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = denied.Close() // 尽力清理：释放未授权的会话
	}()
	if denied.Announce(rtspFramingSetupSDP) || denied.Steps[0].Status != 401 {
		t.Fatal(denied.Steps)
	}
	h.SetHandler(authHookPath+"on_publish", harness.HookHandler{StatusCode: 200, Body: []byte(`{"code":0,"enable_rtmp":false,"enable_hls":false,"enable_mp4":false,"continue_push_ms":0}`)})
	closeDirect := cameraPush(t, srv, "direct", true)
	cameraDecode(t, "rtsp://"+addr+"/live/direct")
	if cameraOnline(t, srv, "rejected", "rtsp") || !cameraOnline(t, srv, "allow", "rtmp") {
		t.Fatal("拒绝或放行状态不符")
	}
	if cameraOnline(t, srv, "direct", "rtmp") || cameraOnline(t, srv, "direct", "hls") {
		t.Fatal("禁用的出口在直推期间被登记")
	}
	closeDirect()
	shellWaitFor(t, "直通流注销", func() bool { return !cameraOnline(t, srv, "direct", "rtsp") })
	for _, name := range []string{"direct", "rejected"} {
		for _, schema := range []string{"rtmp", "hls"} {
			if cameraOnline(t, srv, name, schema) {
				t.Errorf("%s 错误登记 %s", name, schema)
			}
		}
		for _, dir := range []string{recordRootDir + "/record/live/", hlsRootDir + "/live/"} {
			if err := srv.CopyFrom(t.Context(), dir+name, filepath.Join(t.TempDir(), "copy")); !errors.Is(err, harness.ErrRemoteNotExist) {
				t.Errorf("%s%s 意外落盘或取证失败 %v", dir, name, err)
			}
		}
	}
	stop()
	cameraRecording(t, srv, h, "allow")
}

// cameraReader 只订阅原生视频，保留连接以检查续推前后的 SSRC。
func cameraReader(t *testing.T, srv harness.Server) *rtspwire.Player {
	t.Helper()
	addr := harness.ServerAddr(srv, srv.Ports().RTSP)
	url := "rtsp://" + addr + "/live/resume"
	p, err := rtspwire.NewPlayer(addr, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = p.Close() // 尽力清理：释放旧读者
	})
	_, base, err := p.Describe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Setup(strings.TrimSuffix(base, "/")+"/streamid=0", 0); err != nil {
		t.Fatal(err)
	}
	if err := p.Play(url); err != nil {
		t.Fatal(err)
	}
	return p
}

// cameraSSRC 只认可新进程的 RTP 标识，防止把旧缓存当成恢复成功。
func cameraSSRC(t *testing.T, p *rtspwire.Player, old uint32) uint32 {
	t.Helper()
	deadline := time.Now().Add(recordLiveWait)
	for time.Now().Before(deadline) {
		frame, err := p.ReadFrame(time.Until(deadline))
		if err != nil {
			t.Fatal(err)
		}
		if frame.Channel == 0 && len(frame.Data) > 12 {
			if id := binary.BigEndian.Uint32(frame.Data[8:]); id != old {
				return id
			}
		}
	}
	t.Fatal("旧读者未收到重推的包")
	return 0
}

// TestRTSPPublishResume 在窗口内换成加密连接，跨过原截止时间后再停推，超时应释放旧订阅。
func TestRTSPPublishResume(t *testing.T) {
	srv, h := cameraServer(t, `{"code":0,"continue_push_ms":1500,"enable_mp4":true}`)
	stop := cameraPush(t, srv, "resume", false)
	waitTracksReady(t, srv, "resume")
	reader := cameraReader(t, srv)
	old := cameraSSRC(t, reader, 0)
	stop()
	if !cameraOnline(t, srv, "resume", "rtsp") {
		t.Fatal("窗口内提前注销")
	}
	stop = cameraPush(t, srv, "resume", true)
	t.Logf("原 SSRC %d，新 SSRC %d", old, cameraSSRC(t, reader, old))
	cameraDecode(t, srv.HTTPBaseURL()+"/live/resume.live.flv")
	hlsWaitFile(t, srv, hlsRootDir+"/live/resume/hls.m3u8", func(s string) bool { return strings.Count(s, ".ts") >= 2 })
	stop()
	shellWaitFor(t, "过期注销", func() bool { return !cameraOnline(t, srv, "resume", "rtsp") && !cameraOnline(t, srv, "resume", "rtmp") })
	for {
		if _, err := reader.ReadFrame(recordLiveWait); err != nil {
			if !errors.Is(err, io.EOF) {
				t.Fatalf("旧读者未断开 %v", err)
			}
			break
		}
	}
	cameraRecording(t, srv, h, "resume")
	if err := hlsWaitGone(t, srv, hlsRootDir+"/live/resume/hls.m3u8"); err != nil {
		t.Fatal(err)
	}
	h.SetHandler(authHookPath+"on_publish", harness.HookHandler{StatusCode: 200, Body: []byte(`{"code":0,"continue_push_ms":0}`)})
	stop = cameraPush(t, srv, "resume", false)
	cameraDecode(t, srv.HTTPBaseURL()+"/live/resume.live.flv")
	stop()
	shellWaitFor(t, "重入后注销", func() bool { return !cameraOnline(t, srv, "resume", "rtsp") })
}
