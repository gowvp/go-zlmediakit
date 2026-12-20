package conformance

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/conn"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/gowvp/go-zlmediakit/conformance/harness"
	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

const (
	// 录像每秒十帧，持续十二秒，便于按图像内容核对第十秒的落点。
	remotePeriod = 100 * time.Millisecond
	remoteFrames = 120
	remoteWait   = 4 * time.Second
)

// remoteClip 让两种协议发送相同的录像，每帧都能独立解码。
type remoteClip struct {
	live   bool
	config []byte
	sdp    string
	frames [][]byte
}

// makeRemoteClip 用真实编码器生成运动画面，保留原始 IDR 以便逐帧检查代理是否跳到了正确位置。
func makeRemoteClip(t *testing.T) *remoteClip {
	t.Helper()
	raw, err := exec.CommandContext(t.Context(), "ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=96x64:r=10:d=12", "-c:v", "libx264", "-profile:v", "baseline", "-g", "1", "-threads", "1", "-f", "flv", "pipe:1").Output()
	if err != nil {
		t.Fatal(err)
	}
	tags, err := parseFLV(raw)
	if err != nil || len(tags) < remoteFrames+1 {
		t.Fatalf("录像 %d %v", len(tags), err)
	}
	clip := new(remoteClip)
	for _, tag := range tags {
		v, err := hex.DecodeString(tag.Data)
		if err != nil {
			t.Fatal(err)
		}
		switch v[1] {
		case 0:
			clip.config = v
			end := 13 + int(binary.BigEndian.Uint16(v[11:]))
			sps := base64.StdEncoding.EncodeToString(v[13:end])
			pps := base64.StdEncoding.EncodeToString(v[end+3:])
			clip.sdp = "v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=cam\r\nt=0 0\r\na=control:*\r\na=range:npt=0-12\r\nm=video 0 RTP/AVP 96\r\na=rtpmap:96 H264/90000\r\na=fmtp:96 packetization-mode=1; sprop-parameter-sets=" + sps + "," + pps + "\r\na=control:trackID=0\r\n"
		case 1:
			var nals h264.AVCC
			if err := nals.Unmarshal(v[5:]); err != nil {
				t.Fatal(err)
			}
			clip.frames = append(clip.frames, nals[len(nals)-1])
		}
	}
	if len(clip.frames) != remoteFrames || bytes.Equal(clip.frames[0], clip.frames[100]) {
		t.Fatal("录像没有可识别的第十秒画面")
	}
	return clip
}

// remotePeer 通过真实 TCP 连接接收播放控制，命令和画面分别记录，避免用接口返回值推断生效。
type remotePeer struct {
	*remoteClip
	net.Conn
	rtsp     bool
	seq      uint16
	commands chan string
	done     chan error
}

// 允许超长：同一读循环按握手、会话校验和控制应答的顺序推进，保留完整报文顺序。
// remoteRTSP 对 PLAY 和 PAUSE 独立回包，保留完整的 Range 和 Scale，避免把跳转前的多余暂停漏掉。
func (p *remotePeer) remoteRTSP() error {
	c := conn.NewConn(bufio.NewReader(p), p)
	for {
		msg, err := c.Read()
		if err != nil {
			return err
		}
		req, ok := msg.(*base.Request)
		if !ok {
			continue
		}
		res := &base.Response{StatusCode: base.StatusOK, Header: base.Header{"CSeq": req.Header["CSeq"]}}
		var command string
		switch req.Method {
		case base.Describe:
			res.Header["Content-Type"] = base.HeaderValue{"application/sdp"}
			res.Body = []byte(p.sdp)
		case base.Setup:
			res.Header["Session"] = base.HeaderValue{"recorder"}
			res.Header["Transport"] = req.Header["Transport"]
		case base.Play, base.Pause:
			if p.live && req.Method == base.Pause {
				res.StatusCode = 455
			}
			if strings.Join(req.Header["Session"], "") != "recorder" {
				return fmt.Errorf("会话不符 %v", req.Header)
			}
			command = string(req.Method)
			for _, key := range []string{"Range", "Scale"} {
				if values := req.Header[key]; len(values) > 0 {
					command += " " + key + " " + values[0]
				}
			}
		}
		if err := c.WriteResponse(res); err != nil {
			return err
		}
		if command != "" {
			p.commands <- command
		}
	}
}

// sendRTMP 用标准分块规则发送一条消息，避免上游模拟器依赖被测客户端的内部实现。
func (p *remotePeer) sendRTMP(typ uint8, ts uint32, body []byte) error {
	_, err := p.Write(w.Chunks(w.Msg{Type: typ, Stream: 1, Timestamp: ts, Payload: body}, 5, w.DefaultChunkSize))
	return err
}

// remoteRTMP 用简单握手和真实分块读取客户端命令，确认暂停与跳转确实送到了网络。
func (p *remotePeer) remoteRTMP() error {
	var b [4096]byte
	if _, err := io.ReadFull(p, b[:1537]); err != nil {
		return err
	}
	if _, err := p.Write(append(append([]byte{3}, w.SimpleC1()...), b[1:1537]...)); err != nil {
		return err
	}
	if _, err := io.ReadFull(p, b[:1536]); err != nil {
		return err
	}
	decode := w.NewMessageDecoder()
	for {
		n, err := p.Read(b[:])
		if err != nil {
			return err
		}
		for _, m := range decode(b[:n]) {
			if m.Type != w.TypeCmd {
				continue
			}
			args, err := rtmp.DecodeAMF0(m.Payload)
			if err != nil {
				return err
			}
			if err := p.respondRTMP(args); err != nil {
				return err
			}
		}
	}
}

// respondRTMP 提供录像时长并逐条确认控制，便于检查暂停后的恢复和越界定位。
func (p *remotePeer) respondRTMP(args []any) error {
	status := rtmp.Object{"level": "status", "code": "NetStream.Play.Start"}
	switch args[0] {
	case "connect":
		status["code"] = "NetConnection.Connect.Success"
		return p.sendRTMP(w.TypeCmd, 0, rtmp.EncodeAMF0("_result", args[1], nil, status))
	case "createStream":
		return p.sendRTMP(w.TypeCmd, 0, rtmp.EncodeAMF0("_result", args[1], nil, 1))
	case "play":
		reset := rtmp.Object{"level": "status", "code": "NetStream.Play.Reset"}
		if err := p.sendRTMP(w.TypeCmd, 0, rtmp.EncodeAMF0("onStatus", 0, nil, reset)); err != nil {
			return err
		}
		if err := p.sendRTMP(w.TypeCmd, 0, rtmp.EncodeAMF0("onStatus", 0, nil, status)); err != nil {
			return err
		}
		duration := 12
		if p.live {
			duration = 0
		}
		if err := p.sendRTMP(w.TypeData, 0, rtmp.EncodeAMF0("onMetaData", rtmp.Object{"duration": duration, "videocodecid": 7, "width": 96, "height": 64})); err != nil {
			return err
		}
		if err := p.sendRTMP(w.TypeVideo, 0, p.config); err != nil {
			return err
		}
		p.commands <- "play"
		return nil
	case "pause", "seek":
		return p.respondControl(args)
	default:
		return fmt.Errorf("意外的 RTMP 指令 %v", args)
	}
}

// respondControl 用事务号为零的异步通知模拟真实上游，直播拒绝控制后依旧发送媒体。
func (p *remotePeer) respondControl(args []any) error {
	status := rtmp.Object{"level": "status"}
	switch args[0] {
	case "pause":
		status["code"] = "NetStream.Pause.Notify"
		if args[3] == false {
			status["code"] = "NetStream.Unpause.Notify"
		}
	case "seek":
		status["code"] = "NetStream.Seek.Notify"
	}
	if p.live {
		status["level"] = "error"
		status["code"] = map[any]string{"pause": "NetStream.Pause.Failed", "seek": "NetStream.Seek.Failed"}[args[0]]
	}
	if err := p.sendRTMP(w.TypeCmd, 0, rtmp.EncodeAMF0("onStatus", 0, nil, status)); err != nil {
		return err
	}
	p.commands <- fmt.Sprint(args[0], " ", args[3])
	return nil
}

// sendFrame 将同一录像的指定帧分别封装成 RTP 或 RTMP，时间戳始终使用原始播放位置。
func (p *remotePeer) sendFrame(seq uint16, index int) error {
	nal := p.frames[index]
	if !p.rtsp {
		body := binary.BigEndian.AppendUint32([]byte{0x17, 1, 0, 0, 0}, uint32(len(nal)))
		return p.sendRTMP(w.TypeVideo, uint32(index)*100, append(body, nal...))
	}
	packet := rtpDepPacket(96, rtpDepInput{Seq: seq, TS: uint32(index+1) * 9000, Marker: true}, nal)
	data, err := (base.InterleavedFrame{Channel: 0, Payload: packet}).Marshal()
	if err != nil {
		return err
	}
	_, err = p.Write(data)
	return err
}

// expect 按先后顺序取指令，读到意外命令立即失败，避免错误的倍速命令被覆盖。
func (p *remotePeer) expect(t *testing.T, want string) string {
	t.Helper()
	select {
	case got := <-p.commands:
		t.Logf("上游 %s", got)
		if got != want && !(want == "恢复" && strings.HasPrefix(got, "PLAY Range npt=")) {
			t.Fatalf("期望 %q，收到 %q", want, got)
		}
		return got
	case err := <-p.done:
		t.Fatal(err)
	case <-time.After(remoteWait):
		t.Fatalf("未收到 %s", want)
	}
	return ""
}

// 允许超长：监听、接收首帧和等待注销共用同一连接，放在一起便于核对清理顺序。
// startRemotePeer 将代理接到独立的回放端，并在媒体注册之前持续发送初始帧。
func startRemotePeer(t *testing.T, srv harness.Server, clip *remoteClip, scheme string) *remotePeer {
	t.Helper()
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = ln.Close() // 尽力清理：本用例只接受一个代理连接
	}()
	if err := ln.SetDeadline(time.Now().Add(remoteWait)); err != nil {
		t.Fatal(err)
	}
	host := "127.0.0.1"
	if srv.Target() == harness.TargetOracle {
		host = "host.docker.internal"
	}
	raw := scheme + "://" + net.JoinHostPort(host, strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)) + "/vod/test"
	add := make(chan error, 1)
	go func() { add <- addRemoteProxy(t.Context(), srv, raw) }()
	c, err := ln.Accept()
	if err != nil {
		t.Fatalf("代理连接 %v，接口 %v", err, <-add)
	}
	p := &remotePeer{remoteClip: clip, Conn: c, rtsp: scheme == "rtsp", commands: make(chan string, 16), done: make(chan error, 1)}
	t.Cleanup(func() {
		shellAPI(t, srv, "delStreamProxy", "key", "__defaultVhost__/live/remote")
		shellWaitFor(t, "代理的所有输出都已注销", func() bool {
			res := shellAPI(t, srv, "getMediaList", "vhost", "__defaultVhost__", "app", "live", "stream", "remote")
			tracks, ok := res["data"].([]any)
			return res["code"] == float64(0) && (res["data"] == nil || ok && len(tracks) == 0)
		})
		_ = c.Close() // 尽力清理：关闭测试回放端
	})
	if p.rtsp {
		go func() { p.done <- p.remoteRTSP() }()
		p.expect(t, "PLAY")
	} else {
		go func() { p.done <- p.remoteRTMP() }()
		p.expect(t, "play")
	}
	p.prime(t, add)
	return p
}

// addRemoteProxy 在等待首包期间允许测试对端接收连接，原始失败响应保留给调用方。
func addRemoteProxy(ctx context.Context, srv harness.Server, raw string) error {
	q := url.Values{"secret": {srv.Secret()}, "vhost": {"__defaultVhost__"}, "app": {"live"}, "stream": {"remote"}, "url": {raw}, "retry_count": {"0"}, "enable_hls": {"0"}, "enable_audio": {"0"}, "modify_stamp": {"0"}}
	req, err := http.NewRequestWithContext(ctx, "GET", srv.HTTPBaseURL()+"/index/api/addStreamProxy?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	client := http.Client{Timeout: 2 * remoteWait}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() {
		_ = res.Body.Close() // 尽力清理：释放添加请求的连接
	}()
	var result map[string]any
	if err := json.NewDecoder(res.Body).Decode(&result); err != nil {
		return err
	}
	if result["code"] != float64(0) {
		return fmt.Errorf("添加失败 %v", result)
	}
	return nil
}

// prime 等到代理注册，确保收包循环和控制都已就绪。
func (p *remotePeer) prime(t *testing.T, add <-chan error) {
	t.Helper()
	ticker := time.NewTicker(remotePeriod)
	defer ticker.Stop()
	for i := 0; i < remoteFrames; i++ {
		if err := p.sendFrame(uint16(i+1), i); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-add:
			if err != nil {
				t.Fatal(err)
			}
			p.seq = uint16(i + 2)
			return
		case <-ticker.C:
		case err := <-p.done:
			t.Fatal(err)
		}
	}
	t.Fatal("代理没有就绪")
}

// remoteAPI 发出与外部调用方相同的 JSON 请求，确保控制来自真实 API。
func remoteAPI(t *testing.T, srv harness.Server, name, field string) {
	t.Helper()
	body := "{\"vhost\":\"__defaultVhost__\",\"app\":\"live\",\"stream\":\"remote\"," + field + "}"
	client := http.Client{Timeout: remoteWait}
	res, err := client.Post(srv.HTTPBaseURL()+"/index/api/"+name+"?secret="+url.QueryEscape(srv.Secret()), "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = res.Body.Close() // 尽力清理：释放控制请求的连接
	}()
	var result map[string]any
	if err := json.NewDecoder(res.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	if result["code"] != float64(0) || result["msg"] != "success" {
		t.Fatalf("%s %v", name, result)
	}
}

// remoteFrame 保存实际到达的图像、播放时间戳和墙钟，分开检查三者。
type remoteFrame struct {
	nal []byte
	ts  uint32
	at  time.Time
}

// remoteViewer 只接收代理名下的图像，避免直接从原始录像取样导致误判。
type remoteViewer struct {
	clientFrames
	frames chan remoteFrame
}

// SetMetaData 此处只比较媒体负载，忽略不同转协议路径下的元数据差异。
func (v *remoteViewer) SetMetaData(any) error { return nil }

// WritePacket 去除 AVC 长度前缀，保留解码前的真实图像字节。
func (v *remoteViewer) WritePacket(typ uint8, ts uint32, b []byte) error {
	if typ == rtmp.TypeVideo && len(b) > 5 && b[1] == 1 {
		var nals h264.AVCC
		if err := nals.Unmarshal(b[5:]); err != nil {
			return err
		}
		v.frames <- remoteFrame{nals[len(nals)-1], ts, time.Now()}
	}
	return nil
}

// view 连接代理输出，等待媒体开始，结束时必须能主动取消读取。
func (p *remotePeer) view(t *testing.T, srv harness.Server) <-chan remoteFrame {
	t.Helper()
	v := &remoteViewer{frames: make(chan remoteFrame, 128)}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	raw := "rtmp://" + harness.ServerAddr(srv, srv.Ports().RTMP) + "/live/remote"
	go func() { done <- rtmp.NewPuller(raw).Run(ctx, v) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("播放退出 %v", err)
		}
	})
	ticker := time.NewTicker(remotePeriod)
	defer ticker.Stop()
	deadline := time.After(remoteWait)
	for {
		select {
		case <-v.frames:
			return v.frames
		case <-ticker.C:
			if err := p.sendFrame(p.seq, int(p.seq)); err != nil {
				t.Fatal(err)
			}
			p.seq++
		case <-deadline:
			t.Fatal("没有播放帧")
		}
	}
}

// TestProxyRemoteControl 同一张带时间标记的录像通过两种上游协议送入代理，检查下游帧内容和实际收包间隔。
func TestProxyRemoteControl(t *testing.T) {
	harness.RequireFFmpeg(t)
	clip := makeRemoteClip(t)
	srv := harness.StartServer(t, harness.StartOptions{})
	for _, scheme := range []string{"rtsp", "rtmp"} {
		t.Run(strings.ToUpper(scheme), func(t *testing.T) {
			p := startRemotePeer(t, srv, clip, scheme)
			viewer := p.view(t, srv)
			remoteAPI(t, srv, "pauseStream", `"pause":true`)
			p.expect(t, map[bool]string{true: "PAUSE", false: "pause true"}[p.rtsp])
			remoteAPI(t, srv, "pauseStream", `"pause":false`)
			p.expect(t, map[bool]string{true: "恢复", false: "pause false"}[p.rtsp])
			p.checkResume(t, viewer)
			for _, pos := range []int{0, 99, 10, 10} {
				remoteAPI(t, srv, "seekStream", fmt.Sprintf(`"position":%d`, pos))
				want := fmt.Sprintf("seek %d", min(12, pos)*1000)
				if p.rtsp {
					want = fmt.Sprintf("PLAY Range npt=%d.00-", min(12, pos))
				}
				p.expect(t, want)
			}
			remoteAPI(t, srv, "setStreamSpeed", `"speed":2`)
			period := remotePeriod
			if p.rtsp {
				p.expect(t, "PLAY Scale 2")
				period /= 2
			}
			p.checkPlayback(t, viewer, period)
		})
	}
}

// 允许超长：发送间隔、实际到达时间和录像帧号必须在同一段播放窗口中核对。
// checkPlayback 从第十秒按上游实际速率送出十帧，验证代理输出的时间戳和图像没有被二次变速。
func (p *remotePeer) checkPlayback(t *testing.T, viewer <-chan remoteFrame, period time.Duration) {
	t.Helper()
	ticker := time.NewTicker(period)
	defer ticker.Stop()
	for i := 100; i < 110; i++ {
		<-ticker.C
		if err := p.sendFrame(p.seq, i); err != nil {
			t.Fatal(err)
		}
		p.seq++
	}
	var first remoteFrame
	var video bytes.Buffer
	deadline := time.After(remoteWait)
	for i := 100; i < 109; {
		select {
		case f := <-viewer:
			if i == 100 && !bytes.Equal(f.nal, p.frames[i]) {
				continue
			}
			if !bytes.Equal(f.nal, p.frames[i]) {
				t.Fatalf("第 %d 帧不符", i)
			}
			video.Write([]byte{0, 0, 0, 1})
			video.Write(f.nal)
			if i == 100 {
				first = f
			}
			if i == 108 {
				dt := f.at.Sub(first.at)
				t.Logf("首帧 10s，9 帧间隔 %v，时间戳增量 %dms", dt, f.ts-first.ts)
				if dt < 6*period || dt > 10*period || f.ts-first.ts != 800 {
					t.Fatalf("节奏或时间戳不符")
				}
			}
			i++
		case command := <-p.commands:
			t.Fatalf("意外指令 %s", command)
		case <-deadline:
			t.Fatalf("未收到第 %d 帧", i)
		}
	}
	p.decode(t, video.Bytes())
}

// decode 用真实解码器检查下游画面，原录像的参数集只用于补回单独传输的序列头。
func (p *remotePeer) decode(t *testing.T, video []byte) {
	t.Helper()
	end := 13 + int(binary.BigEndian.Uint16(p.config[11:]))
	prefix := []byte{0, 0, 0, 1}
	cmd := exec.CommandContext(t.Context(), "ffprobe", "-v", "error", "-count_frames", "-show_entries", "stream=width,height,nb_read_frames", "-of", "csv=p=0", "-f", "h264", "pipe:0")
	cmd.Stdin = bytes.NewReader(bytes.Join([][]byte{nil, p.config[13:end], p.config[end+3:]}, prefix))
	cmd.Stdin = io.MultiReader(cmd.Stdin, bytes.NewReader(video))
	out, err := cmd.CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "96,64,9" {
		t.Fatalf("解码 %v %s", err, out)
	}
	t.Log("下游 H264 96x64，解码 9 帧，录像仅含视频")
}

// checkResume 等到下游确实收到恢复后的新帧，再发下一条命令，避免和上游异步暂停确认交错。
func (p *remotePeer) checkResume(t *testing.T, viewer <-chan remoteFrame) {
	t.Helper()
	for i := 0; i < 4; i++ {
		if err := p.sendFrame(p.seq, 10+i); err != nil {
			t.Fatal(err)
		}
		p.seq++
	}
	timeout := time.After(remoteWait)
	for {
		select {
		case f := <-viewer:
			if bytes.Equal(f.nal, p.frames[11]) {
				return
			}
		case <-timeout:
			t.Fatal("恢复后没有收到新画面")
		}
	}
}

// TestProxyRemotePause 暂停期间不送媒体，跨过五秒无媒体期限后必须在原连接恢复，不能靠重连重播。
func TestProxyRemotePause(t *testing.T) {
	harness.RequireFFmpeg(t)
	clip := makeRemoteClip(t)
	srv := harness.StartServer(t, harness.StartOptions{})
	for _, scheme := range []string{"rtsp", "rtmp"} {
		t.Run(scheme, func(t *testing.T) {
			p := startRemotePeer(t, srv, clip, scheme)
			remoteAPI(t, srv, "pauseStream", `"pause":true`)
			p.expect(t, map[bool]string{true: "PAUSE", false: "pause true"}[p.rtsp])
			key := "__defaultVhost__/live/remote"
			before := shellAPI(t, srv, "getProxyInfo", "key", key)["data"].(map[string]any)
			select {
			case err := <-p.done:
				t.Fatalf("暂停断开 %v", err)
			case cmd := <-p.commands:
				t.Fatalf("意外控制 %s", cmd)
			case <-time.After(5*time.Second + 3*remotePeriod):
			}
			after := shellAPI(t, srv, "getProxyInfo", "key", key)["data"].(map[string]any)
			t.Logf("暂停 5.3s，上游总字节 %v 至 %v，重拉 %v", before["totalBytes"], after["totalBytes"], after["rePullCount"])
			if after["rePullCount"] != float64(0) || after["status"] != float64(0) {
				t.Fatal(after)
			}
			remoteAPI(t, srv, "pauseStream", `"pause":false`)
			p.expect(t, map[bool]string{true: "恢复", false: "pause false"}[p.rtsp])
			p.checkResume(t, p.view(t, srv))
		})
	}
}

// TestProxyRemoteLive 在直播上游拒绝暂停的情况下继续发送视频，确保代理不会自行丢帧。
func TestProxyRemoteLive(t *testing.T) {
	harness.RequireFFmpeg(t)
	clip := makeRemoteClip(t)
	clip.live = true
	clip.sdp = strings.Replace(clip.sdp, "npt=0-12", "npt=now-", 1)
	srv := harness.StartServer(t, harness.StartOptions{})
	p := startRemotePeer(t, srv, clip, "rtsp")
	viewer := p.view(t, srv)
	remoteAPI(t, srv, "pauseStream", `"pause":true`)
	p.expect(t, "PAUSE")
	p.checkResume(t, viewer)
}

// TestProxyRemoteReject 检查 RTMP 直播拒绝暂停或定位后，原连接仍能传递新画面且没有误发恢复。
func TestProxyRemoteReject(t *testing.T) {
	harness.RequireFFmpeg(t)
	clip := makeRemoteClip(t)
	clip.live = true
	srv := harness.StartServer(t, harness.StartOptions{})
	for _, name := range []string{"pauseStream", "seekStream"} {
		t.Run(name, func(t *testing.T) {
			p := startRemotePeer(t, srv, clip, "rtmp")
			viewer := p.view(t, srv)
			if name == "pauseStream" {
				remoteAPI(t, srv, name, `"pause":true`)
				p.expect(t, "pause true")
				p.checkResume(t, viewer)
			}
			remoteAPI(t, srv, "seekStream", `"position":10`)
			p.expect(t, "seek 0")
			p.checkPlayback(t, viewer, remotePeriod)
		})
	}
}
