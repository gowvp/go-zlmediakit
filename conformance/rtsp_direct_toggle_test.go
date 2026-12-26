package conformance

import (
	"context"
	"errors"
	"io"
	"net"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
)

const (
	// toggleReadWait 给旧连接三秒收包，区分断开和连接仍在但没有媒体的情况。
	toggleReadWait = 3 * time.Second
	// toggleFreshWindow 在新流起播后额外观察一秒，避免把积压的旧包误判为持续播放。
	toggleFreshWindow = time.Second
	// toggleMinFrames 为 25 帧每秒的三秒窗口留出接入关键帧前的等待时间。
	toggleMinFrames = 60
	// toggleMinTimeUS 允许末帧时间戳与三秒终点相差一帧。
	toggleMinTimeUS = (3*time.Second - time.Second/25) / time.Microsecond
)

// toggleSource 保存发布时的描述，判断切换时存量流的轨道是否被改写。
type toggleSource struct {
	name, raw, sdp string
	push           *harness.Pusher
}

// setDirectProxy 只修改隔离测试实例，确认每次切换都真正更新了配置。
func setDirectProxy(t *testing.T, s harness.Server, value string) {
	t.Helper()
	r := shellAPI(t, s, "setServerConfig", "rtsp.directProxy", value)
	t.Log("切换", value, r)
	if r["code"] != float64(0) || r["changed"] != float64(1) {
		t.Fatal(r)
	}
}

// startToggleSource 用 FFmpeg 推双轨，并用控制地址区分 FFmpeg 原始 SDP 和服务端生成的 SDP。
func startToggleSource(t *testing.T, s harness.Server, name, mode string) toggleSource {
	t.Helper()
	addr := harness.ServerAddr(s, s.Ports().RTSP)
	raw := "rtsp://" + addr + "/live/" + name
	p, err := harness.PushRTSP(t.Context(), raw, harness.StreamSpec{Video: "h264", Audio: "aac", FPS: 25}, "tcp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Stop(); err != nil {
			t.Log("回收已结束的发布者", name, err)
		}
	})
	shellWaitFor(t, "双协议上线", func() bool { return cameraOnline(t, s, name, "rtsp") && cameraOnline(t, s, name, "rtmp") })
	checkOwnerPlayback(t, s, name, raw)
	desc := describeBridge(t, addr, raw)
	control := "a=control:trackID="
	if mode == "1" {
		control = "a=control:streamid="
	}
	if !strings.Contains(desc, "H264/90000") || !strings.Contains(strings.ToLower(desc), "mpeg4-generic/44100") ||
		!strings.Contains(desc, control+"0") || !strings.Contains(desc, control+"1") {
		t.Fatalf("%s 未使用模式 %s 的双轨描述", name, mode)
	}
	return toggleSource{name: name, raw: raw, sdp: desc, push: p}
}

// TestRTSPDirectProxyContinuity 复现连续两次切换，Go 要保留三路原描述并逐路解码；官方的首路注销单独验证。
func TestRTSPDirectProxyContinuity(t *testing.T) {
	harness.RequireFFmpeg(t)
	s := ownerServer(t)
	addr := harness.ServerAddr(s, s.Ports().RTSP)
	first := startToggleSource(t, s, "remuxa", "0")
	setDirectProxy(t, s, "1")
	direct := startToggleSource(t, s, "direct", "1")
	reader := toggleReader(t, s, direct)
	setDirectProxy(t, s, "0")
	last := startToggleSource(t, s, "remuxb", "0")
	checkToggleReader(t, s, direct, reader, "0")
	if s.Target() == harness.TargetOracle {
		checkToggleGone(t, s, first)
		decodeToggleSource(t, last.raw)
		return
	}
	for _, src := range []toggleSource{first, direct, last} {
		if describeBridge(t, addr, src.raw) != src.sdp {
			t.Error("切换后描述变化", src.name)
		}
		decodeToggleSource(t, src.raw)
	}
}

// decodeToggleSource 强制解码音视频三秒，检查 FFmpeg 完成标志与最后一次进度的丢帧计数。
func decodeToggleSource(t *testing.T, raw string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), cameraTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-xerror", "-nostdin", "-rtsp_transport", "tcp", "-analyzeduration", "1000000", "-i", raw, "-t", "3", "-map", "0:v", "-map", "0:a", "-progress", "pipe:1", "-f", "null", "-").CombinedOutput()
	t.Log("双轨解码", raw, err, string(out))
	progress := string(out)
	if err != nil || !strings.Contains(progress, "progress=end") || !strings.Contains(progress, "drop_frames=0") ||
		progressInt(progress, "drop_frames") != 0 || progressInt(progress, "frame") < toggleMinFrames ||
		progressInt(progress, "out_time_us") < int64(toggleMinTimeUS) {
		t.Fatal("双轨解码失败")
	}
}

// toggleReader 提前播放视频，必须沿用同一连接读到切换之后的媒体才能验证存量读者。
func toggleReader(t *testing.T, s harness.Server, src toggleSource) *rtspwire.Player {
	t.Helper()
	p, err := rtspwire.NewPlayer(harness.ServerAddr(s, s.Ports().RTSP), src.raw)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = p.Close() // 尽力清理：测试结束释放播放连接
	})
	desc, base, err := p.Describe()
	if err != nil || desc != src.sdp {
		t.Fatal("旧描述不一致", err)
	}
	control := "trackID=0"
	if strings.Contains(desc, "a=control:streamid=0") {
		control = "streamid=0"
	}
	if ch, err := p.Setup(strings.TrimSuffix(base, "/")+"/"+control, 0); err != nil || ch != 0 {
		t.Fatal("视频通道", ch, err)
	}
	if err := p.Play(src.raw); err != nil {
		t.Fatal(err)
	}
	t.Log("切换前视频 SSRC", cameraSSRC(t, p, 0))
	return p
}

// readToggleVideo 持续消费旧连接，忽略控制包和已在套接字缓冲中的数据，保留实际停流错误。
func readToggleVideo(p *rtspwire.Player) error {
	start := time.Now()
	for {
		f, err := p.ReadFrame(toggleReadWait)
		if err != nil {
			return err
		}
		if f.Channel == 0 && len(f.Data) > 12 && time.Since(start) >= toggleFreshWindow {
			return nil
		}
		if time.Since(start) > toggleReadWait {
			return errors.New("超时前只收到控制包")
		}
	}
}

// checkToggleGone 核对固定镜像中首路注销和原来三秒内无法再次取得描述的现象。
func checkToggleGone(t *testing.T, s harness.Server, src toggleSource) {
	t.Helper()
	if cameraOnline(t, s, src.name, "rtsp") || cameraOnline(t, s, src.name, "rtmp") {
		t.Fatal("原重封装流未注销")
	}
	c, err := rtspwire.Dial(harness.ServerAddr(s, s.Ports().RTSP))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = c.Close() // 尽力清理：结束没有上线来源的播放请求
	}()
	if err := c.Write(rtspwire.Request("DESCRIBE", src.raw, 1, nil, "")); err != nil {
		t.Fatal(err)
	}
	var timeout net.Error
	if r, err := c.ReadResponse(toggleReadWait); !errors.As(err, &timeout) || !timeout.Timeout() {
		t.Fatalf("旧来源 DESCRIBE 应在三秒内无响应，实际 %v %v", r, err)
	}
	t.Log("原重封装来源已注销，DESCRIBE 三秒无响应")
}

// checkToggleReader 明确区分原读者断开、停包和继续收包，不能用在线标记替代实收。
func checkToggleReader(t *testing.T, s harness.Server, src toggleSource, p *rtspwire.Player, to string) {
	t.Helper()
	err := readToggleVideo(p)
	t.Log("切换后原视频连接", err)
	if s.Target() == harness.TargetOracle && to == "1" {
		if !errors.Is(err, io.EOF) {
			t.Fatal("原重封装流未断开", err)
		}
		checkToggleGone(t, s, src)
		return
	}
	if !cameraOnline(t, s, src.name, "rtsp") || !cameraOnline(t, s, src.name, "rtmp") {
		t.Fatal("存量来源意外注销")
	}
	if describeBridge(t, harness.ServerAddr(s, s.Ports().RTSP), src.raw) != src.sdp {
		t.Fatal("原描述发生变化")
	}
	if s.Target() == harness.TargetOracle {
		var timeout net.Error
		if !errors.As(err, &timeout) || !timeout.Timeout() {
			t.Fatal("原直通流没有出现三秒停包", err)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	checkOwnerPlayback(t, s, src.name, src.raw)
}

// closeToggleSource 按实际注册状态检查首次关闭和重复关闭，等待两个协议都注销后再复用流名。
func closeToggleSource(t *testing.T, s harness.Server, src toggleSource, hits int) {
	t.Helper()
	for _, want := range []int{hits, 0} {
		r := shellAPI(t, s, "close_streams", append(ownerArgs(src.name), "force", "1")...)
		t.Log("主动关闭", src.name, r)
		if r["code"] != float64(0) || r["count_hit"] != float64(want) || r["count_closed"] != float64(want) {
			t.Fatal("关闭数不符", r)
		}
		shellWaitFor(t, "双协议注销", func() bool { return !cameraOnline(t, s, src.name, "rtsp") && !cameraOnline(t, s, src.name, "rtmp") })
	}
	if err := src.push.Stop(); err != nil {
		t.Log("被服务端关闭的发布者", src.name, err)
	}
}

// TestRTSPDirectProxyToggle 每个方向独立起服，核对存量读者、新流、同名重推以及回收隔离。
func TestRTSPDirectProxyToggle(t *testing.T) {
	harness.RequireFFmpeg(t)
	for _, tc := range []struct{ from, to string }{{"0", "1"}, {"1", "0"}} {
		t.Run(tc.from+"to"+tc.to, func(t *testing.T) {
			s := ownerServer(t)
			if tc.from == "1" {
				setDirectProxy(t, s, tc.from)
			}
			old := startToggleSource(t, s, "old", tc.from)
			reader := toggleReader(t, s, old)
			setDirectProxy(t, s, tc.to)
			fresh := startToggleSource(t, s, "new", tc.to)
			checkToggleReader(t, s, old, reader, tc.to)
			hits := 1
			if s.Target() == harness.TargetOracle && tc.to == "1" {
				hits = 0
			}
			closeToggleSource(t, s, old, hits)
			next := startToggleSource(t, s, old.name, tc.to)
			checkOwnerPlayback(t, s, fresh.name, fresh.raw)
			closeToggleSource(t, s, fresh, 1)
			checkOwnerPlayback(t, s, next.name, next.raw)
			closeToggleSource(t, s, next, 1)
		})
	}
}
