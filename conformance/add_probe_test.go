package conformance

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
)

const (
	// probeTick 用固定节奏输入双轨，窗口边缘受网络调度影响。
	probeTick = 40 * time.Millisecond
	// probeTimeout 限制单次 API 请求的等待时间，超时不能算空结果。
	probeTimeout = 4 * time.Second
)

type probeReply struct {
	Code    int              `json:"code"`
	Msg     string           `json:"msg"`
	Data    []map[string]any `json:"data"`
	err     error
	elapsed time.Duration
}

// startProbe 在独立连接上等待 HTTP 响应，使测试可以边探测边推流。
func startProbe(ctx context.Context, srv harness.Server, stream, ms, secret string) <-chan probeReply {
	q := url.Values{"vhost": {"__defaultVhost__"}, "app": {"live"}, "stream": {stream}, "probe_ms": {ms}}
	if secret != "" {
		q.Set("secret", secret)
	}
	ch := make(chan probeReply, 1)
	go func() {
		start := time.Now()
		var r probeReply
		defer func() { r.elapsed = time.Since(start); ch <- r }()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.HTTPBaseURL()+"/index/api/addProbe?"+q.Encode(), nil)
		if err != nil {
			r.err = err
			return
		}
		res, err := (&http.Client{Timeout: probeTimeout}).Do(req)
		if err != nil {
			r.err = err
			return
		}
		defer func() {
			_ = res.Body.Close() // 尽力清理：响应内容已经读完
		}()
		r.err = json.NewDecoder(res.Body).Decode(&r)
	}()
	return ch
}

// probePush 发送带合成时间差的关键帧、普通帧和音频，原始时间戳从非零值开始以识别改戳。
func probePush(t *testing.T, s *w.Session, ts uint32) {
	t.Helper()
	video := w.H264Frame(true, 7, w.H264IDR())
	if ts%80 != 0 {
		video = w.H264Inter()
	}
	s.Send(w.Msg{Type: w.TypeVideo, Stream: w.MediaStream, Timestamp: ts, Payload: video}, 7)
	s.Send(w.Msg{Type: w.TypeAudio, Stream: w.MediaStream, Timestamp: ts + 2, Payload: w.AACFrame()}, 6)
	if s.Err() != nil {
		t.Fatal(s.Err())
	}
}

// TestAddProbeLive 通过实际发布连接检验窗口和摘要，避免只有模拟来源能够回包。
func TestAddProbeLive(t *testing.T) {
	srv := harness.StartServer(t, harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{{Section: "protocol", Key: "continue_push_ms", Value: "0"}}})
	s := rtmpPublisher(t, srv, "probe")
	for _, batch := range []string{"meta", "config", "key", "audio"} {
		rtmpBatch(t, s, batch)
	}
	for ts := uint32(80); ts < 640; ts += 40 {
		probePush(t, s, ts)
	}
	waitTracksReady(t, srv, "probe")
	t.Run("RTMP", func(t *testing.T) { probeTrain(t, srv, s, 8000) })
	t.Run("auth", func(t *testing.T) {
		for _, secret := range []string{"", "bad"} {
			checkProbeCode(t, <-startProbe(t.Context(), srv, "probe", "100", secret), -100)
		}
	})
	for name, ms := range map[string]string{"zero": "0", "bad": "oops", "idle": "150"} {
		t.Run(name, func(t *testing.T) {
			r := <-startProbe(t.Context(), srv, "probe", ms, srv.Secret())
			checkProbeCode(t, r, 0)
			if ms == "150" && r.elapsed < 130*time.Millisecond {
				t.Errorf("空闲窗口提前返回 %v", r.elapsed)
			}
		})
	}
	t.Run("parallel", func(t *testing.T) { probeOverlap(t, srv, s) })
	t.Run("cancel", func(t *testing.T) { probeCancel(t, srv, s) })
	t.Run("repeat", func(t *testing.T) { probeTrain(t, srv, s, 16000) })
	t.Run("close", func(t *testing.T) { probeClose(t, srv, s) })
	t.Run("missing", func(t *testing.T) {
		checkProbeCode(t, <-startProbe(t.Context(), srv, "absent", "100", srv.Secret()), -500)
	})
}

// checkProbeCode 确认无数据时省略 data 字段，防止错误和空数组混为一谈。
func checkProbeCode(t *testing.T, r probeReply, code int) {
	t.Helper()
	if r.err != nil || r.Code != code || r.Data != nil {
		t.Fatalf("预期 code=%d 并省略 data，实际 %+v", code, r)
	}
}

// probeTrain 在探测窗口正中每 40 毫秒发送一对音视频，边缘各留调度余量，精确断言所有 18 帧。
func probeTrain(t *testing.T, srv harness.Server, s *w.Session, base uint32) {
	t.Helper()
	ch := startProbe(t.Context(), srv, "probe", "600", srv.Secret())
	tick := time.NewTicker(probeTick)
	defer tick.Stop()
	for i := 0; ; i++ {
		select {
		case <-tick.C:
			if i >= 2 && i < 8 {
				probePush(t, s, base+uint32(i-2)*40)
			}
		case r := <-ch:
			if r.err != nil || r.Code != 0 || len(r.Data) != 18 || r.elapsed < 570*time.Millisecond || r.elapsed > 2*time.Second {
				t.Fatalf("窗口或帧数异常 %+v", r)
			}
			checkProbeFrames(t, r.Data, base)
			t.Logf("双轨耗时 %v，帧数 %d，首帧 %v", r.elapsed, len(r.Data), r.Data[0])
			return
		}
	}
}

// checkProbeFrames 对照固定样片的 SPS、PPS、IDR、AAC、普通帧及第二帧 AAC，只有接收时间随调度变化。
func checkProbeFrames(t *testing.T, frames []map[string]any, base uint32) {
	t.Helper()
	prev := float64(-1)
	for i, row := range frames {
		j := i % 6
		dts := float64(base+uint32(i/6)*80) + []float64{0, 0, 0, 2, 40, 42}[j]
		pts := dts
		if j == 2 {
			pts += 7
		}
		name, typ, index := "H264", "video", float64(0)
		if j == 3 || j == 5 {
			name, typ, index = "mpeg4-generic", "audio", 1
		}
		stamp, ok := row["recv_stamp"].(float64)
		want := map[string]any{"dts": dts, "pts": pts, "codec": name, "track_type": typ, "index": index, "frame_size": []float64{27, 9, 22, 158, 10, 158}[j], "key_frame": j == 2, "config_frame": j < 2, "recv_stamp": stamp}
		if !ok || stamp < 0 || stamp < prev || stamp > 600 || !maps.Equal(row, want) {
			t.Fatalf("第 %d 帧 %v，预期 %v", i, row, want)
		}
		prev = stamp
	}
	if prev == 0 {
		t.Error("接收时间未推进")
	}
}

// probeOverlap 模拟官方的单槽行为，第二个请求会替换采样目标，先到期的请求会清空采样槽。
func probeOverlap(t *testing.T, srv harness.Server, s *w.Session) {
	t.Helper()
	first := startProbe(t.Context(), srv, "probe", "600", srv.Secret())
	tick := time.NewTicker(150 * time.Millisecond)
	defer tick.Stop()
	<-tick.C
	probePush(t, s, 12000)
	<-tick.C
	second := startProbe(t.Context(), srv, "probe", "700", srv.Secret())
	<-tick.C
	probePush(t, s, 12080)
	a := <-first
	probePush(t, s, 12160)
	b := <-second
	for i, r := range []probeReply{a, b} {
		if r.err != nil || r.Code != 0 || len(r.Data) != 4 || r.Data[0]["dts"] != float64(12000+i*80) || r.elapsed < time.Duration(570+i*100)*time.Millisecond {
			t.Fatalf("并发请求 %d 错误 %+v", i, r)
		}
	}
}

// probeCancel 取消旧请求后继续采样。官方旧窗口到期仍清空同一路采样槽，后发的一组帧不应出现。
func probeCancel(t *testing.T, srv harness.Server, s *w.Session) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancel()
	if r := <-startProbe(ctx, srv, "probe", "600", srv.Secret()); !errors.Is(r.err, context.DeadlineExceeded) {
		t.Fatalf("客户端未取消 %+v", r)
	}
	ch := startProbe(t.Context(), srv, "probe", "900", srv.Secret())
	tick := time.NewTicker(220 * time.Millisecond)
	defer tick.Stop()
	<-tick.C
	probePush(t, s, 13040)
	<-tick.C
	<-tick.C
	probePush(t, s, 13120)
	r := <-ch
	if r.err != nil || r.Code != 0 || len(r.Data) != 4 || r.Data[0]["dts"] != float64(13040) || r.elapsed < 870*time.Millisecond {
		t.Fatalf("取消后的窗口错误 %+v", r)
	}
}

// probeClose 在窗口中途停推，已经收到的帧不能丢，也不能提前返回。
func probeClose(t *testing.T, srv harness.Server, s *w.Session) {
	t.Helper()
	ch := startProbe(t.Context(), srv, "probe", "600", srv.Secret())
	tick := time.NewTicker(150 * time.Millisecond)
	defer tick.Stop()
	<-tick.C
	probePush(t, s, 20000)
	<-tick.C
	rtmpEnd(t, s)
	r := <-ch
	if r.err != nil || r.Code != 0 || len(r.Data) != 4 || r.elapsed < 570*time.Millisecond || r.Data[0]["dts"] != float64(20000) {
		t.Fatalf("关流结果异常 %+v", r)
	}
	shellWaitFor(t, "探测源注销", func() bool { return !cameraOnline(t, srv, "probe", "rtmp") })
}

// TestAddProbeInputs 检查真实 RTSP 和国标 PS 两路来源，避免只接通 RTMP。
func TestAddProbeInputs(t *testing.T) {
	harness.RequireFFmpeg(t)
	srv := harness.StartServer(t, harness.StartOptions{})
	stop := cameraPush(t, srv, "probe", false)
	defer stop()
	pkts := gbPSPackets(t)
	res := shellAPI(t, srv, "openRtpServer", "stream_id", "probe", "port", "0", "tcp_mode", "0")
	if res["code"] != float64(0) {
		t.Fatal(res)
	}
	stopGB := gbPush(t, "udp", int(res["port"].(float64)), pkts)
	defer stopGB()
	shellWaitFor(t, "国标源登记", func() bool {
		return shellAPI(t, srv, "isMediaOnline", "schema", "rtsp", "app", "rtp", "vhost", "__defaultVhost__", "stream", "probe")["online"] == true
	})
	for _, app := range []string{"live", "rtp"} {
		got := shellAPI(t, srv, "addProbe", "probe_ms", "550", "app", app, "vhost", "__defaultVhost__", "stream", "probe")
		rows, ok := got["data"].([]any)
		if !ok || len(rows) < 4 || got["code"] != float64(0) {
			t.Fatalf("%s 探测失败 %v", app, got)
		}
		want := map[any]any{"H264": float64(0), "mpeg4-generic": float64(1)}
		if app == "rtp" {
			want = map[any]any{"H264": float64(224), "mpeg4-generic": float64(192)}
		}
		seen := map[any]any{}
		for _, raw := range rows {
			row := raw.(map[string]any)
			if row["index"] != want[row["codec"]] {
				t.Fatalf("%s 索引异常 %v", app, row)
			}
			seen[row["codec"]] = row["index"]
		}
		if !maps.Equal(seen, want) {
			t.Fatalf("%s 缺少轨道 %v", app, seen)
		}
		t.Logf("%s 帧数 %d，索引 %v，首帧 %v", app, len(rows), seen, rows[0])
	}
}

// TestAddProbeMute 仅推视频，检查实际补出的静音轨和 128 毫秒间隔，避免把普通 AAC 当成补轨。
func TestAddProbeMute(t *testing.T) {
	harness.RequireFFmpeg(t)
	srv := harness.StartServer(t, harness.StartOptions{})
	addr := "rtmp://" + harness.ServerAddr(srv, srv.Ports().RTMP) + "/live/mute"
	p, err := harness.PushRTMP(t.Context(), addr, harness.StreamSpec{Video: "h264", Width: 320, Height: 240, FPS: 15})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := p.Stop(); err != nil {
			t.Error(err)
		}
	}()
	waitTracksReady(t, srv, "mute")
	r := <-startProbe(t.Context(), srv, "mute", "750", srv.Secret())
	if r.err != nil || r.Code != 0 {
		t.Fatalf("纯视频探测失败 %+v", r)
	}
	var stamps []float64
	for _, f := range r.Data {
		if f["codec"] != "mpeg4-generic" {
			continue
		}
		dts := f["dts"].(float64)
		if f["index"] != float64(65535) || f["pts"] != dts || int(dts)%128 != 0 || len(stamps) > 0 && dts-stamps[len(stamps)-1] != 128 {
			t.Fatalf("静音帧异常 %v", f)
		}
		stamps = append(stamps, dts)
	}
	if len(stamps) < 3 || len(stamps) == len(r.Data) {
		t.Fatalf("静音帧 %v，总帧数 %d", stamps, len(r.Data))
	}
	t.Logf("静音时间戳 %v，总帧数 %d", stamps, len(r.Data))
}
