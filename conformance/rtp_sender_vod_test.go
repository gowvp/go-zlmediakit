package conformance

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/internal/mpegps"
)

const (
	// 一秒半采集结束后仍有三秒半窗口，让并行构建时的首停请求赶在录像结束前送达。
	vodSampleDuration = 5 * time.Second
	// 采集一个半 GOP，允许客户端错过起播时的第一个关键帧。
	vodCaptureTicks = 90000 * 3 / 2
	// 只接收本用例的发送器，避免串流后碰巧解出同规格的画面。
	vodSSRC = "12345"
	// 一秒半里有约 65 个 AAC 帧，门槛给首次接入和缓冲留余量。
	vodAudioFrames = 40
)

// TestRTPSenderVOD 每个入口都从空注册表中的独立流名开始，防止已有媒体源掩盖查流失败。
func TestRTPSenderVOD(t *testing.T) {
	harness.RequireFFmpeg(t)
	target, err := harness.TargetFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if target.External() {
		t.Skip("需要独立的录像目录和本机收包端口")
	}
	srv := harness.StartServer(t, harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{
		hlsOverlay("protocol", "mp4_save_path", "./fixture"),
		hlsOverlay("protocol", "continue_push_ms", "0"),
		hlsOverlay("record", "appName", "live"),
	}})
	senderVODFixture(t, srv)
	t.Run("Active", func(t *testing.T) { senderVODMedia(t, srv, "active.mp4", false, true) })
	t.Run("Passive", func(t *testing.T) { senderVODMedia(t, srv, "passive.mp4", true, true) })
	t.Run("EOF", func(t *testing.T) { senderVODMedia(t, srv, "end.mp4", false, false) })
	t.Run("Talk", func(t *testing.T) { senderVODTalk(t, srv) })
	t.Run("Live", func(t *testing.T) {
		push := recordLivePush(t, srv, "same.mp4")
		senderVODRequest(t, srv, "startSendRtpPassive", "same.mp4", "from_mp4", "1")
		m := senderVODRequest(t, srv, "getMediaInfo", "same.mp4", "schema", "rtmp")
		if m["originTypeStr"] != "rtmp_push" {
			t.Fatalf("同名推流被替换 %v", m)
		}
		senderVODRequest(t, srv, "stopSendRtp", "same.mp4")
		if err := push.Stop(); err != nil {
			t.Fatal(err)
		}
		senderVODGone(t, srv, "same.mp4")
	})
}

// senderVODGone 等到所有协议都注销，避免只看 RTMP 而漏掉残留的发送源。
func senderVODGone(t *testing.T, srv harness.Server, stream string) {
	t.Helper()
	// 官方版在逐个销毁复用器期间读取完整列表可能报 totalReaderCount 未实现，先按协议等注销。
	for _, schema := range []string{"rtmp", "rtsp", "ts", "fmp4", "hls", "hls.fmp4"} {
		waitRecordSource(t, srv, stream, schema, false)
	}
	if senderVODRequest(t, srv, "getMediaList", stream)["data"] != nil {
		t.Fatalf("%s 播放结束后仍有登记", stream)
	}
}

// senderVODFixture 只生成一次双轨录像，每条流各用一份，避免测试之间共享播放进度。
func senderVODFixture(t *testing.T, srv harness.Server) {
	dir := filepath.Join(t.TempDir(), "fixture")
	app := filepath.Join(dir, "live")
	if err := os.MkdirAll(app, 0755); err != nil {
		t.Fatal(err)
	}
	spec := harness.StreamSpec{Duration: vodSampleDuration, Video: "h264", Audio: "aac", Width: 320, Height: 240, FPS: 15, SampleRate: 44100}
	file := filepath.Join(app, "active.mp4")
	if err := harness.GenerateFile(t.Context(), file, spec); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"passive.mp4", "end.mp4", "talk.mp4", "target.mp4", "same.mp4"} {
		if err := os.WriteFile(filepath.Join(app, name), data, 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := harness.InstallFixture(t.Context(), srv, dir); err != nil {
		t.Fatal(err)
	}
}

// senderVODRequest 按同一流名调用接口，先检查成功再读取业务字段。
func senderVODRequest(t *testing.T, srv harness.Server, api, stream string, extra ...string) map[string]any {
	t.Helper()
	q := []string{"vhost", "__defaultVhost__", "app", "live", "stream", stream, "ssrc", vodSSRC}
	m := shellAPI(t, srv, api, append(q, extra...)...)
	if m["code"] != float64(0) {
		t.Fatalf("%s %s 未成功 %v", api, stream, m)
	}
	return m
}

// senderVODReject 先探测无权、未开启和文件缺失的情况，最后确认都没有登记媒体源。
func senderVODReject(t *testing.T, srv harness.Server, api, stream string, extra ...string) {
	t.Helper()
	q := append([]string{"vhost", "__defaultVhost__", "app", "live", "stream", stream, "ssrc", vodSSRC}, extra...)
	for _, secret := range []string{"", "wrong"} {
		m := shellAPI(t, srv, api, append(q, "from_mp4", "1", "secret", secret)...)
		if m["code"] != float64(-100) {
			t.Fatalf("未拒绝错误密钥 %v", m)
		}
	}
	for _, tail := range [][]string{nil, {"from_mp4", "0"}, {"from_mp4", "bad"}, {"from_mp4", "1", "stream", "missing.mp4"}} {
		m := shellAPI(t, srv, api, append(q, tail...)...)
		if m["code"] != float64(-500) || m["msg"] != "can not find the source stream" {
			t.Fatalf("%s %v 未按预期拒绝 %v", api, tail, m)
		}
	}
	if senderVODRequest(t, srv, "isMediaOnline", stream, "schema", "rtmp")["online"] != false {
		t.Fatalf("拒绝后仍登记了 %s", stream)
	}
}

// senderVODTalk 目标文件存在但没有发布时不能按需加载，再用已登记的点播源区分没有 RTP 处理器。
func senderVODTalk(t *testing.T, srv harness.Server) {
	const api, stream = "startSendRtpTalk", "talk.mp4"
	senderVODReject(t, srv, api, stream, "recv_stream_id", "target.mp4")
	for _, pair := range [][2]string{{"target.mp4", "can not find the target stream"}, {stream, "get rtp processor from target stream failed"}} {
		m := shellAPI(t, srv, api, "vhost", "__defaultVhost__", "app", "live", "stream", stream, "ssrc", vodSSRC, "recv_stream_id", pair[0], "from_mp4", "1")
		if m["code"] != float64(-1) || m["local_port"] != float64(0) || m["msg"] != pair[1] {
			t.Fatalf("目标 %s 返回 %v", pair[0], m)
		}
	}
	if senderVODRequest(t, srv, "isMediaOnline", "target.mp4", "schema", "rtmp")["online"] != false {
		t.Fatal("对讲误加载了目标录像")
	}
	if senderVODRequest(t, srv, "listRtpSender", stream)["data"] != nil {
		t.Fatal("对讲失败后残留发送器")
	}
	senderVODGone(t, srv, stream)
}

// senderVODMedia 先验证停止或自然结束，再解码当次收包，避免启动 ffprobe 耗尽停止窗口。
func senderVODMedia(t *testing.T, srv harness.Server, stream string, passive, stop bool) {
	start := time.Now()
	var conn net.Conn
	if passive {
		senderVODReject(t, srv, "startSendRtpPassive", stream)
		m := senderVODRequest(t, srv, "startSendRtpPassive", stream, "from_mp4", "1")
		conn = senderDial(t, int(m["local_port"].(float64)), true)
	} else {
		conn = senderVODActive(t, srv, stream)
	}
	ticks := uint32(vodCaptureTicks)
	if !stop {
		// 自然结束时验证到最后半秒，按实际媒体时钟判断，避免把构建负载造成的阻塞当作播放时长。
		ticks *= 3
	}
	video, audio := senderVODCapture(t, conn, ticks)
	if stop {
		senderVODRequest(t, srv, "stopSendRtp", stream)
		t.Logf("%s 从准备请求到首停成功耗时 %v", stream, time.Since(start))
		m := shellAPI(t, srv, "stopSendRtp", "vhost", "__defaultVhost__", "app", "live", "stream", stream, "ssrc", vodSSRC)
		if m["code"] != float64(-1) || m["msg"] != "stopSendRtp failed" {
			t.Fatalf("重复停止 %v", m)
		}
	}
	if err := conn.SetReadDeadline(time.Now().Add(senderWait)); err != nil {
		t.Fatal(err)
	}
	tail, err := io.Copy(io.Discard, conn)
	if err != nil {
		t.Fatalf("%s TCP 未正常关闭 %v", stream, err)
	}
	if !stop && tail == 0 {
		t.Fatalf("录像提前断开，耗时 %v，后续收到 %d 字节", time.Since(start), tail)
	}
	t.Logf("%s TCP 已关闭，采集后又收到 %d 字节", stream, tail)
	senderVODProbe(t, "h264", video, "h264,320,240", captureFrames)
	senderVODProbe(t, "aac", audio, "aac,44100", vodAudioFrames)
	senderVODGone(t, srv, stream)
}

// senderVODActive 由测试端监听，容器和宿主进程分别使用能回连的主机名。
func senderVODActive(t *testing.T, srv harness.Server, stream string) net.Conn {
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close() // 尽力清理：只接受一条外发连接
	port := ln.Addr().(*net.TCPAddr).Port
	host, _, err := net.SplitHostPort(originHost(t, port))
	if err != nil {
		t.Fatal(err)
	}
	q := []string{"dst_url", host, "dst_port", strconv.Itoa(port), "is_udp", "0"}
	senderVODReject(t, srv, "startSendRtp", stream, q...)
	senderVODRequest(t, srv, "startSendRtp", stream, append(q, "from_mp4", "1")...)
	if err := ln.SetDeadline(time.Now().Add(senderWait)); err != nil {
		t.Fatal(err)
	}
	conn, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() }) // 尽力清理：主动模式接收端
	return conn
}

// senderVODCapture 按发送端时钟采集并拆出两轨原始负载，留给连接释放后的解码检查。
func senderVODCapture(t *testing.T, conn net.Conn, ticks uint32) ([]byte, []byte) {
	var video, audio bytes.Buffer
	demux := mpegps.NewDemuxer(func(p mpegps.Packet) {
		switch p.CodecID {
		case mpegps.StreamH264:
			video.Write(p.Data)
		case mpegps.StreamAAC:
			audio.Write(p.Data)
		}
	}, nil)
	var start uint32
	var seq uint16
	for i := range 4 * capturePackets {
		packet := senderRead(t, conn, true, 96)
		stamp := binary.BigEndian.Uint32(packet[4:])
		if i == 0 {
			start = stamp
			seq = binary.BigEndian.Uint16(packet[2:])
		}
		if binary.BigEndian.Uint16(packet[2:]) != seq+uint16(i) {
			t.Fatal("TCP RTP 序号不连续")
		}
		if _, err := demux.Input(packet[12:]); err != nil {
			t.Fatal(err)
		}
		if int32(stamp-start) >= int32(ticks) {
			return video.Bytes(), audio.Bytes()
		}
	}
	t.Fatalf("未收齐 %d 个时钟周期的 RTP 数据", ticks)
	return nil, nil
}

// senderVODProbe 逐帧解码验证轨道参数和帧数，防止只有配置帧也算成功。
func senderVODProbe(t *testing.T, format string, data []byte, want string, minFrames int) {
	cmd := exec.CommandContext(t.Context(), "ffprobe", "-v", "error", "-f", format, "-i", "pipe:0", "-count_frames", "-show_entries", "stream=codec_name,width,height,sample_rate,nb_read_frames", "-of", "csv=p=0")
	cmd.Stdin = bytes.NewReader(data)
	out, err := cmd.Output()
	line := strings.TrimSpace(string(out))
	n, e := strconv.Atoi(strings.TrimPrefix(line, want+","))
	if err != nil || e != nil || n < minFrames {
		t.Fatalf("解码 %s %d 字节 %v，结果 %q", format, len(data), err, line)
	}
	t.Logf("RTP 解码 %s", line)
}
