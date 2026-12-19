package conformance

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
	"github.com/gowvp/go-zlmediakit/internal/rtsp"
)

// clientSDP 让两端按同样的控制路径协商两条轨道，取值来自 rtmpwire 的配置帧。
const clientSDP = "v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=cam\r\nt=0 0\r\na=control:*\r\n" +
	"m=video 0 RTP/AVP 96\r\na=rtpmap:96 H264/90000\r\na=fmtp:96 packetization-mode=1; sprop-parameter-sets=Z0LACtkEewEQAAADABAAAAMDIPEiZIA=,aMuDyyA=\r\na=control:trackID=0\r\n" +
	"m=audio 0 RTP/AVP 97\r\na=rtpmap:97 mpeg4-generic/44100/1\r\na=fmtp:97 streamtype=5;mode=AAC-hbr;config=1208;sizelength=13;indexlength=3;indexdeltalength=3\r\na=control:trackID=1\r\n"

// TestRTSPClientWire 由同一个 TCP 对端收取两种客户端的握手，端口、宿主别名和头顺序随环境变化。
func TestRTSPClientWire(t *testing.T) {
	target, err := harness.TargetFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	var srv harness.Server
	if target == harness.TargetOracle {
		srv = harness.StartServer(t, harness.StartOptions{})
	} else if _, err := harness.RecordingEnabled(target); err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"pull", "push"} {
		t.Run(op, func(t *testing.T) {
			if op == "push" && srv != nil {
				seedRTSPClient(t, srv)
			}
			recordRTSPClient(t, srv, op)
		})
	}
}

// seedRTSPClient 用真实的 RTMP 双轨源触发官方版转协议推流，避免依赖静态 SDP。
func seedRTSPClient(t *testing.T, srv harness.Server) {
	ctx, cancel := context.WithCancel(t.Context())
	f := &clientFrames{ready: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		done <- rtmp.NewPusher("rtmp://"+harness.ServerAddr(srv, srv.Ports().RTMP)+"/live/push").Run(ctx, f)
	}()
	select {
	case err := <-done:
		cancel()
		t.Fatal(err)
	case <-f.ready:
		t.Cleanup(func() {
			cancel()
			if err := <-done; err != context.Canceled {
				t.Errorf("停止推流 %v", err)
			}
		})
	}
	if ok, tracks := waitMediaInfoTracks(srv, "push"); !ok || len(tracks) != 2 {
		t.Fatalf("官方源未就绪 %v", tracks)
	}
}

// startOracleClient 只负责触发官方客户端，终端收齐控制命令后断开连接。
func startOracleClient(ctx context.Context, srv harness.Server, op, raw string) error {
	q := url.Values{"secret": {srv.Secret()}, "vhost": {"__defaultVhost__"}, "app": {"live"}, "stream": {op}, "retry_count": {"0"}, "rtp_type": {"0"}}
	name := "addStreamProxy"
	if op == "push" {
		name = "addStreamPusherProxy"
		q.Set("schema", "rtsp")
		q.Set("dst_url", raw)
	} else {
		q.Set("url", raw)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.HTTPBaseURL()+"/index/api/"+name+"?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() {
		_ = res.Body.Close() // 尽力清理：请求结果不需要复用连接
	}()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		return err
	}
	return fmt.Errorf("官方接口提前返回 %s", b)
}

// 允许超长：同一次连接的监听、关闭与收包必须按固定顺序完成。
// recordRTSPClient 将真实请求只按头名字排序，留下头名大小写、空格、路径、参数和全文 SDP。
func recordRTSPClient(t *testing.T, srv harness.Server, op string) {
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = ln.Close() // 尽力清理：回收测试监听端口
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	if err := ln.SetDeadline(time.Now().Add(8 * time.Second)); err != nil {
		t.Fatal(err)
	}
	name := "127.0.0.1"
	if srv != nil {
		name = "host.docker.internal"
	}
	host := net.JoinHostPort(name, strconv.Itoa(ln.Addr().(*net.TCPAddr).Port))
	raw := "rtsp://" + host + "/live/cam"
	done := make(chan error, 1)
	go func() {
		if srv != nil {
			done <- startOracleClient(ctx, srv, op, raw)
			return
		}
		f := &clientFrames{ready: make(chan struct{}), seen: make(map[string]bool), cancel: cancel}
		if op == "push" {
			done <- rtsp.NewPusher(raw).Run(ctx, f)
		} else {
			done <- rtsp.NewPuller(raw).Run(ctx, f)
		}
	}()
	c, err := ln.Accept()
	if err != nil {
		t.Fatalf("接受客户端 %v，客户端 %v", err, <-done)
	}
	defer func() {
		_ = c.Close() // 尽力清理：复现握手后对端断开
	}()
	if err := c.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	wire, err := clientExchange(c, raw)
	if err != nil {
		t.Fatalf("%v，已收到 %q", err, wire)
	}
	got := strings.ReplaceAll(wire, host, "<host>")
	path := "../testdata/golden/rtsp/client_" + op + ".txt"
	if os.Getenv("ZLM_RECORD") == "1" {
		if err := os.WriteFile(path, []byte(got), 0644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil || got != string(want) {
		t.Fatalf("报文不一致 %v\n%s", err, got)
	}
}

// 允许超长：按线上的读写顺序收集原始请求，便于定位首次不一致的命令。
// clientExchange 对每次 SETUP 回显传输方式，保留完整的请求行、头和正文。
func clientExchange(c net.Conn, raw string) (string, error) {
	r := textproto.NewReader(bufio.NewReader(c))
	var out strings.Builder
	for range 8 {
		line, err := r.ReadLine()
		if err != nil {
			return out.String(), err
		}
		out.WriteString(line + "\n")
		h := make(map[string]string)
		var lines []string
		for {
			s, err := r.ReadLine()
			if err != nil {
				return out.String(), err
			}
			if s == "" {
				break
			}
			lines = append(lines, s)
			k, v, _ := strings.Cut(s, ":")
			h[strings.ToLower(k)] = strings.TrimSpace(v)
		}
		slices.Sort(lines)
		out.WriteString(strings.Join(lines, "\n") + "\n\n")
		if v := h["content-length"]; v != "" {
			n, err := strconv.ParseUint(v, 10, 16)
			if err != nil {
				return out.String(), err
			}
			if _, err := io.CopyN(&out, r.R, int64(n)); err != nil {
				return out.String(), err
			}
		}
		method, _, _ := strings.Cut(line, " ")
		headers := ""
		switch method {
		case "DESCRIBE":
			headers = fmt.Sprintf("Content-Base: %s/\r\nContent-Type: application/sdp\r\nContent-Length: %d\r\n\r\n%s", raw, len(clientSDP), clientSDP)
		case "SETUP":
			headers = "Transport: " + h["transport"] + "\r\nSession: abc123\r\n\r\n"
		case "PLAY", "RECORD":
			return out.String(), nil
		default:
			headers = "\r\n"
		}
		if _, err := fmt.Fprintf(c, "RTSP/1.0 200 OK\r\nCSeq: %s\r\n%s", h["cseq"], headers); err != nil {
			return out.String(), err
		}
	}
	return out.String(), fmt.Errorf("握手请求太多")
}
