package conformance

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/format/rtph264"
	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
	"github.com/pion/rtp"
)

const (
	// 以十帧每秒录制二十秒，每帧的亮度减去 24 就是帧号，间隔两秒插一个关键帧。
	markerWidth   = 64
	markerSize    = markerWidth * markerWidth * 3 / 2
	markerTimeout = 4 * time.Second
)

// TestRTSPVOD 在实际服务上用同一个播放器连续发控制请求，避免每次重连都回到首帧。
func TestRTSPVOD(t *testing.T) {
	harness.RequireFFmpeg(t)
	srv := harness.StartServer(t, harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{
		{Section: "protocol", Key: "mp4_save_path", Value: "./fixture"},
		// 缩短读取周期，避免默认的半秒批量发包把倍速测量误差放大。
		{Section: "record", Key: "sampleMS", Value: "40"},
	}})
	installMarker(t, srv)
	addr := harness.ServerAddr(srv, srv.Ports().RTSP)
	t.Run("control", func(t *testing.T) {
		testVODControl(t, addr)
		waitVODEnd(t, srv, "control.mp4")
	})
	t.Run("shared", func(t *testing.T) { testVODShared(t, addr, srv) })
	t.Run("session", func(t *testing.T) {
		for _, id := range []string{"", "invalid"} {
			p := openMarker(t, addr, "/record/session.mp4")
			p.id = id
			p.request("PLAY", 454, [2]string{"Range", "npt=10-"})
		}
	})
	t.Run("live", func(t *testing.T) { testVODLive(t, addr, srv) })
}

type markerReader struct {
	*rtspwire.Client
	t              *testing.T
	url, id, track string
	first          string
	seq            int
	dec            rtph264.Decoder
	video          bytes.Buffer
}

// openMarker 用单条 TCP 连接协商视频，保留会话编号以便验证连续控制。
func openMarker(t *testing.T, addr, path string) *markerReader {
	c, err := rtspwire.Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = c.Close() // 尽力清理：用例结束时释放连接
	})
	p := &markerReader{Client: c, t: t, url: "rtsp://" + addr + path, dec: rtph264.Decoder{PacketizationMode: 1}}
	if err := p.dec.Init(); err != nil {
		t.Fatal(err)
	}
	d := p.request("DESCRIBE", 200)
	_, video, ok := strings.Cut(d.Body, "m=video")
	_, control, found := strings.Cut(video, "a=control:")
	if !ok || !found {
		t.Fatalf("缺少视频轨 %s", d.Body)
	}
	p.track, _, _ = strings.Cut(control, "\r\n")
	if strings.HasPrefix(path, "/record/") && !strings.Contains(d.Body, "a=range:npt=0-20\r\n") {
		t.Errorf("SDP 缺少录像时长 %s", d.Body)
	}
	r := p.request("SETUP", 200, [2]string{"Transport", "RTP/AVP/TCP;unicast;interleaved=0-1"})
	id, hasID := r.Header("Session")
	if !hasID || id == "" {
		t.Fatal("SETUP 没有 Session")
	}
	p.id, _, _ = strings.Cut(id, ";")
	return p
}

// request 保留控制头原值，使非法会话和无效速率都能按同一条路径验证。
func (p *markerReader) request(method string, code int, h ...[2]string) *rtspwire.Response {
	p.t.Helper()
	p.seq++
	uri := p.url
	if method == "SETUP" {
		uri += "/" + p.track
	}
	if p.id != "" {
		h = append(h, [2]string{"Session", p.id})
	}
	if err := p.Write(rtspwire.Request(method, uri, p.seq, h, "")); err != nil {
		p.t.Fatal(err)
	}
	r, err := p.ReadControl(markerTimeout)
	if err != nil || r.Status != code {
		p.t.Fatalf("%s %v: %v %+v", method, h, err, r)
	}
	return r
}

// play 检查点播响应中的起点、总时长和原样回显的倍速。
func (p *markerReader) play(start, scale string) float64 {
	p.t.Helper()
	var h [][2]string
	if start != "" {
		h = append(h, [2]string{"Range", "npt=" + start + "-"})
	}
	if scale != "" {
		h = append(h, [2]string{"Scale", scale})
	}
	r := p.request("PLAY", 200, h...)
	span, hasSpan := r.Header("Range")
	speed, hasSpeed := r.Header("Scale")
	info, hasInfo := r.Header("RTP-Info")
	if !hasSpan || !hasInfo || hasSpeed != (scale != "") {
		p.t.Fatalf("PLAY 控制头不符 %+v", r.Headers)
	}
	p.t.Logf("请求 %v 得 %s Scale=%q %s", h, span, speed, info)
	p.first = info
	pos, err := strconv.ParseFloat(strings.TrimSuffix(strings.TrimPrefix(span, "npt="), "-20.00"), 64)
	if err != nil || span != fmt.Sprintf("npt=%.2f-20.00", pos) || speed != scale || info == "" {
		p.t.Errorf("控制头不符 %v %v", r, err)
	}
	return pos
}

// frames 从收到的 RTP 解包 H.264，持续保留解码参考帧以检查暂停和恢复间的连续性。
func (p *markerReader) frames(n int) time.Duration {
	p.t.Helper()
	var then time.Time
	for n > 0 {
		f, err := p.ReadFrame(markerTimeout)
		if err != nil {
			p.t.Fatal(err)
		}
		if f.Channel != 0 {
			continue
		}
		pkt := p.packet(f)
		units, err := p.dec.Decode(&pkt)
		if errors.Is(err, rtph264.ErrMorePacketsNeeded) {
			continue
		}
		if err != nil {
			p.t.Fatal(err)
		}
		frame := false
		for _, unit := range units {
			p.video.Write([]byte{0, 0, 0, 1})
			p.video.Write(unit)
			if kind := unit[0] & 31; kind == 1 || kind == 5 {
				frame = true
			}
		}
		if frame {
			if then.IsZero() {
				then = time.Now()
				p.t.Logf("首帧 RTP %d %d", pkt.SequenceNumber, pkt.Timestamp)
			}
			n--
		}
	}
	return time.Since(then)
}

// check 解码整段接收数据并检查最后一帧亮度，使用两个帧间隔容纳定时和压缩误差。
func (p *markerReader) check(want float64) {
	p.t.Helper()
	cmd := exec.CommandContext(p.t.Context(), "ffmpeg", "-v", "error", "-f", "h264", "-i", "pipe:0", "-f", "rawvideo", "-pix_fmt", "yuv420p", "pipe:1")
	cmd.Stdin = bytes.NewReader(p.video.Bytes())
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil || len(out) < markerSize || stderr.Len() != 0 {
		p.t.Fatalf("解码 %v %s", err, stderr.String())
	}
	got := (float64(out[len(out)-markerSize]) - 24) / 10
	p.t.Logf("64x64 累计%d帧 末帧 %.1fs 预期%.1fs", len(out)/markerSize, got, want)
	if math.Abs(got-want) > 0.21 {
		p.t.Errorf("位置不符 %.2f / %.2f", got, want)
	}
}

// quiet 要求暂停期间没有继续发视频，以读超时区分正常暂停和断流。
func (p *markerReader) quiet() {
	p.t.Helper()
	_, err := p.ReadFrame(650 * time.Millisecond)
	var ne net.Error
	if !errors.As(err, &ne) || !ne.Timeout() {
		p.t.Fatalf("暂停期间仍收包或断开 %v", err)
	}
}

// 允许超长：这组操作必须在同一个会话里按顺序验证，保留相邻请求的时钟关系。
// testVODControl 跨关键帧定位并测量真实到达间隔，排除只回显控制头的实现。
func testVODControl(t *testing.T, addr string) {
	p := openMarker(t, addr, "/record/control.mp4")
	if start := p.play("", ""); start != 0 {
		t.Fatalf("起点不符 %v", start)
	}
	p.frames(3)
	p.check(0.2)
	if pos := p.play("10", "2"); pos != 10 {
		t.Errorf("10 秒定位不符 %v", pos)
	}
	elapsed := p.frames(11)
	t.Logf("二倍速耗时 %v", elapsed)
	if elapsed < 280*time.Millisecond || elapsed > 750*time.Millisecond {
		t.Errorf("2 倍速异常 %v", elapsed)
	}
	p.check(11)
	restore := p.play("", "1")
	elapsed = p.frames(11)
	t.Logf("原速耗时 %v", elapsed)
	if elapsed < 780*time.Millisecond || elapsed > 1400*time.Millisecond {
		t.Errorf("原速异常 %v", elapsed)
	}
	p.request("PAUSE", 200)
	p.request("PAUSE", 200)
	p.check(restore + 1)
	p.quiet()
	pos := p.play("", "")
	p.frames(3)
	if delta := pos - restore; delta < 1 || delta > 1.45 {
		t.Errorf("暂停时进度异常 %.2f", delta)
	}
	p.check(pos + 0.2)
	if next := p.play("99", "bad"); next < pos || next > pos+0.8 {
		t.Fatalf("无效控制改变进度 %v", next)
	}
	p.frames(2)
	if pos := p.play("5.3", ""); pos != 6 {
		t.Errorf("未取最近同步样本 %v", pos)
	}
	p.frames(3)
	p.check(6.2)
	p.play("18", "4")
	if !p.IsClosed(markerTimeout) {
		t.Fatal("文件结束仍未断开")
	}
}

// waitVODEnd 轮询在线状态以验证连接关闭后文件源已经注销。
func waitVODEnd(t *testing.T, srv harness.Server, name string) {
	t.Helper()
	shellWaitFor(t, "点播注销", func() bool {
		m := shellAPI(t, srv, "isMediaOnline", "schema", "rtsp", "vhost", "__defaultVhost__", "app", "record", "stream", name)
		return m["code"] == float64(0) && m["online"] == false
	})
}

// testVODShared 让第二个读者恢复第一个读者暂停的文件，然后验证两边都收到跳转后的关键帧。
func testVODShared(t *testing.T, addr string, srv harness.Server) {
	a := openMarker(t, addr, "/record/shared.mp4")
	b := openMarker(t, addr, "/record/shared.mp4")
	a.play("", "")
	b.play("", "")
	a.frames(3)
	b.frames(3)
	a.request("PAUSE", 200)
	b.request("GET_PARAMETER", 200)
	b.quiet()
	b.play("10", "")
	b.frames(4)
	b.check(10.3)
	a.frames(4)
	a.check(10.3)
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	b.play("18", "4")
	b.frames(2)
	b.check(18.1)
	waitVODEnd(t, srv, "shared.mp4")
}

// testVODLive 让直播源收到点播控制参数，确认仍旧发包，且不会承诺跳转和调速。
func testVODLive(t *testing.T, addr string, srv harness.Server) {
	path := "/live/ignore122"
	push, err := harness.PushRTSP(t.Context(), "rtsp://"+addr+path, harness.StreamSpec{Video: "h264", Audio: "aac", FPS: 25}, "tcp")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := push.Stop(); err != nil {
			t.Errorf("结束直播 %v %s", err, push.Logs())
		}
	}()
	if ok, tracks := waitMediaInfoTracks(srv, "ignore122"); !ok || len(tracks) != 2 {
		t.Fatal(push.Logs())
	}
	p := openMarker(t, addr, path)
	for _, headers := range [][][2]string{nil, {{"Range", "npt=10-"}, {"Scale", "2"}}} {
		resp := p.request("PLAY", 200, headers...)
		span, hasSpan := resp.Header("Range")
		_, echo := resp.Header("Scale")
		if !hasSpan || span != "npt=0.00-" || echo {
			t.Fatal(resp)
		}
		p.frames(3)
	}
	p.request("TEARDOWN", 200)
	if !p.IsClosed(markerTimeout) {
		t.Fatal("未释放直播连接")
	}
}

// installMarker 在隔离录像目录生成固定亮度的样本，各场景独用一份，避免共享播放时钟。
func installMarker(t *testing.T, srv harness.Server) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "fixture")
	if err := os.MkdirAll(filepath.Join(dir, "record"), 0755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "record", "control.mp4")
	args := []string{"-v", "error", "-f", "lavfi", "-i", "nullsrc=s=64x64:r=10:d=20,geq=lum='24+N':cb=128:cr=128", "-c:v", "libx264", "-crf", "10", "-g", "20", "-bf", "0", "-x264-params", "scenecut=0:repeat-headers=1", path}
	if out, err := exec.CommandContext(t.Context(), "ffmpeg", args...).CombinedOutput(); err != nil {
		t.Fatalf("生成标记录像 %v %s", err, out)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"shared", "session"} {
		if err := os.WriteFile(filepath.Join(dir, "record", name+".mp4"), data, 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := harness.InstallFixture(t.Context(), srv, dir); err != nil {
		t.Fatal(err)
	}
}

// packet 对比第一包的序号和时间戳，确保 PLAY 回复对应真实发出的数据。
func (p *markerReader) packet(f rtspwire.RTPFrame) rtp.Packet {
	p.t.Helper()
	var pkt rtp.Packet
	if err := pkt.Unmarshal(f.Data); err != nil {
		p.t.Fatal(err)
	}
	if p.first != "" {
		want := fmt.Sprintf("url=%s/%s;seq=%d;rtptime=%d", p.url, p.track, pkt.SequenceNumber, pkt.Timestamp)
		if p.first != want {
			p.t.Fatalf("首包与响应不符 %s / %s", p.first, want)
		}
		p.first = ""
	}
	return pkt
}

// TestRTSPVODPausedClose 让最后一个读者暂停后直接断连，检查冻结的文件仍能按无人观看配置释放。
func TestRTSPVODPausedClose(t *testing.T) {
	harness.RequireFFmpeg(t)
	srv := harness.StartServer(t, harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{
		{Section: "protocol", Key: "mp4_save_path", Value: "./fixture"},
		{Section: "general", Key: "streamNoneReaderDelayMS", Value: "500"},
	}})
	installMarker(t, srv)
	addr := harness.ServerAddr(srv, srv.Ports().RTSP)
	p := openMarker(t, addr, "/record/control.mp4")
	p.play("10", "")
	p.frames(2)
	p.request("PAUSE", 200)
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	waitVODEnd(t, srv, "control.mp4")
}
