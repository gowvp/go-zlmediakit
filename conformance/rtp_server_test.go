package conformance

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/internal/rtpserver/rtptest"
)

const (
	// rtpIngestUnits 是每次推送的 H264 接入单元数，足够让官方版和 Go 版都解出视频轨道。
	rtpIngestUnits = 30
	// rtpPollTimeout 是等待收流状态出现的最长时间。
	rtpPollTimeout = 20 * time.Second
	// rtpPollInterval 是轮询间隔，只用于等条件成立，条件由接口返回内容判断。
	rtpPollInterval = 100 * time.Millisecond
	// rtpNegativeWindow 是「某件事不应发生」的观察窗口，窗口内一直不出现才算通过。
	rtpNegativeWindow = 1500 * time.Millisecond
	// rtpTimeoutSec 是超时用例里 rtp_proxy.timeoutSec 的取值，缩短到两秒以便快速触发。
	rtpTimeoutSec = "2"
)

// rtpHTTP 发一次接口请求并记录观测：正常结束的响应都带随机的 Set-Cookie，统一加上规则。
func rtpHTTP(c *harness.Case, req harness.Request, rules ...harness.Rule) harness.Response {
	return c.HTTP(req, append(rules, apiCommonRules()...)...)
}

// rtpMediaRules 是收流后返回体里随运行变化的字段：对端地址取决于 docker 网络，端口由系统分配。
func rtpMediaRules() []harness.Rule {
	return []harness.Rule{
		volatileRule("peer_ip", `[0-9a-f.:]+`, "ip", "推流端地址取决于 docker 网络，官方版看到的是网关地址"),
		volatileRule("peer_port", `[0-9]+`, "port", "推流端临时端口"),
		volatileRule("local_ip", `[0-9a-f.:]+`, "ip", "官方版在容器里，Go 版在本机，地址不同"),
		volatileRule("local_port", `[0-9]+`, "port", "端口由测试台分配"),
		ignoredNumberBodyLengthRule("对端和本端的地址、端口"),
	}
}

// rtpPackets 读取测试素材并生成 PS 封装的 RTP 包。
func rtpPackets(t *testing.T, ssrc uint32) [][]byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "testdata", "media", "h264_320x240_15.h264"))
	if err != nil {
		t.Fatal(err)
	}
	pkts, err := rtptest.PSRTP(rtptest.H264AccessUnits(data)[:rtpIngestUnits], rtptest.Options{SSRC: ssrc, FPS: 15})
	if err != nil {
		t.Fatal(err)
	}
	return pkts
}

// rtpOpen 调 openRtpServer 并返回随机分配的端口，响应里的端口只验证为数字。
func rtpOpen(c *harness.Case, kv ...string) int {
	c.Server()
	resp := rtpHTTP(c, harness.API("openRtpServer", kv...), rtpPortRules()...)
	s, ok := resp.JSONString("port")
	port, err := strconv.Atoi(s)
	if !ok || err != nil {
		c.Fatalf("openRtpServer 没有返回端口：%s", resp.Body)
	}
	return port
}

// rtpUDPConn 返回连到收流端口的 UDP 连接。
func rtpUDPConn(t *testing.T, port int) net.Conn {
	t.Helper()
	conn, err := net.Dial("udp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() }) // 尽力清理：测试结束
	return conn
}

// rtpSend 把包逐个写进连接。
func rtpSend(t *testing.T, conn net.Conn, pkts [][]byte, tcp bool) {
	t.Helper()
	for _, p := range pkts {
		if tcp {
			p = rtptest.TCPFrame(p)
		}
		if _, err := conn.Write(p); err != nil {
			t.Fatal(err)
		}
	}
}

// rtpWaitInfo 轮询 getRtpInfo 直到 exist 为 want，不记录观测；超时就让用例失败。
func rtpWaitInfo(t *testing.T, c *harness.Case, stream string, want bool) {
	t.Helper()
	deadline := time.Now().Add(rtpPollTimeout)
	for time.Now().Before(deadline) {
		if rtpQuery(t, c, "getRtpInfo", "stream_id", stream)["exist"] == want {
			return
		}
		time.Sleep(rtpPollInterval) // 轮询间隔，不是等结果：条件由返回内容判断，上面有总超时
	}
	t.Fatalf("流 %s 的 exist 在 %v 内没有变成 %v", stream, rtpPollTimeout, want)
}

// rtpObserve 记录收流后的对外状态：谁在推、列表里有什么、两个协议是否上线。
func rtpObserve(c *harness.Case, stream string) {
	rtpHTTP(c, harness.API("getRtpInfo", "stream_id", stream), rtpMediaRules()...)
	rtpHTTP(c, harness.API("listRtpServer"), volatileRule("data[*].port", `[0-9]+`, "port", "端口由系统随机分配"),
		ignoredNumberBodyLengthRule("端口位数"))
	for _, schema := range []string{"rtmp", "rtsp"} {
		rtpHTTP(c, harness.API("isMediaOnline", "schema", schema, "vhost", "__defaultVhost__", "app", "rtp", "stream", stream))
	}
}

// TestRTP_udpIngest UDP 推 PS 流：openRtpServer 开端口，推流后 getRtpInfo、listRtpServer、isMediaOnline 与官方版一致；
// closeRtpServer 命中一次，之后 exist 变回 false。
func TestRTP_udpIngest(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{Mutates: "开 RTP 收流端口 rtp/udp1"})
	port := rtpOpen(c, "port", "0", "stream_id", "udp1")
	rtpSend(t, rtpUDPConn(t, port), rtpPackets(t, 0x1001), false)
	rtpWaitInfo(t, c, "udp1", true)
	rtpObserve(c, "udp1")
	rtpHTTP(c, harness.API("closeRtpServer", "stream_id", "udp1"))
	rtpHTTP(c, harness.API("getRtpInfo", "stream_id", "udp1"))
}

// TestRTP_tcpPassiveIngest TCP 被动模式：客户端连上收流端口推 2 字节长度前缀的 RTP，推完断开后服务被移除。
func TestRTP_tcpPassiveIngest(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{Mutates: "开 RTP 收流端口 rtp/tcp1（TCP 被动）"})
	port := rtpOpen(c, "port", "0", "stream_id", "tcp1", "tcp_mode", "1")
	conn, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		t.Fatal(err)
	}
	rtpSend(t, conn, rtpPackets(t, 0x2001), true)
	rtpWaitInfo(t, c, "tcp1", true)
	rtpObserve(c, "tcp1")
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	rtpWaitListEmpty(t, c)
	rtpHTTP(c, harness.API("listRtpServer"))
}

// rtpWaitListEmpty 轮询 listRtpServer 直到没有 data 字段。
func rtpWaitListEmpty(t *testing.T, c *harness.Case) {
	t.Helper()
	deadline := time.Now().Add(rtpPollTimeout)
	for time.Now().Before(deadline) {
		if _, has := rtpQuery(t, c, "listRtpServer")["data"]; !has {
			return
		}
		time.Sleep(rtpPollInterval) // 轮询间隔，不是等结果：条件由返回内容判断，上面有总超时
	}
	t.Fatalf("listRtpServer 在 %v 内没有变空", rtpPollTimeout)
}

// TestRTP_tcpActiveIngest TCP 主动模式：服务从自己的 RTP 端口连到测试台起的 TCP 监听，测试台在这条连接上推流。
func TestRTP_tcpActiveIngest(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{Mutates: "开 RTP 收流端口 rtp/act1（TCP 主动）"})
	ln, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() }) // 尽力清理：测试结束
	accepted := make(chan net.Conn, 1)
	go func() {
		if conn, err := ln.Accept(); err == nil {
			accepted <- conn
		}
	}()
	rtpOpen(c, "port", "0", "stream_id", "act1", "tcp_mode", "2")
	dstPort := strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
	c.SetVar("dst_port", dstPort)
	rtpHTTP(c, harness.Request{Method: "GET", Target: "/index/api/connectRtpServer?secret={{secret}}&stream_id=act1&dst_url={{hook.hostname}}&dst_port={{dst_port}}"})
	var conn net.Conn
	select {
	case conn = <-accepted:
	case <-time.After(rtpPollTimeout):
		t.Fatal("服务没有主动连过来")
	}
	defer conn.Close() //nolint:errcheck // 尽力清理：测试结束
	rtpSend(t, conn, rtpPackets(t, 0x3001), true)
	rtpWaitInfo(t, c, "act1", true)
	rtpObserve(c, "act1")
}

// TestRTP_ssrcFilter 配置了 SSRC 时，不匹配的包被丢弃，exist 一直是 false；匹配的包才能建流。
func TestRTP_ssrcFilter(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{Mutates: "开 RTP 收流端口 rtp/ssrc1"})
	port := rtpOpen(c, "port", "0", "stream_id", "ssrc1", "ssrc", "4097")
	conn := rtpUDPConn(t, port)
	rtpSend(t, conn, rtpPackets(t, 0x9999), false)
	deadline := time.Now().Add(rtpNegativeWindow)
	for time.Now().Before(deadline) {
		if v := rtpQuery(t, c, "getRtpInfo", "stream_id", "ssrc1")["exist"]; v != false {
			t.Fatalf("SSRC 不匹配的包不应建流：exist=%v", v)
		}
		time.Sleep(rtpPollInterval) // 观察窗口内的采样间隔
	}
	rtpHTTP(c, harness.API("getRtpInfo", "stream_id", "ssrc1"))
	rtpSend(t, conn, rtpPackets(t, 0x1001), false)
	rtpWaitInfo(t, c, "ssrc1", true)
	rtpHTTP(c, harness.API("getRtpInfo", "stream_id", "ssrc1"), rtpMediaRules()...)
}

// TestRTP_multiplex 多路复用端口：UDP 会话不使用流 ID，按第一个包的 SSRC 用 8 位大写十六进制命名，同一端口可以收多路流。
func TestRTP_multiplex(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{Mutates: "开多路复用 RTP 收流端口"})
	resp := rtpHTTP(c, harness.API("openRtpServerMultiplex", "port", "0", "stream_id", "mux1"), rtpPortRules()...)
	s, ok := resp.JSONString("port")
	port, err := strconv.Atoi(s)
	if !ok || err != nil {
		t.Fatalf("没有返回端口：%s", resp.Body)
	}
	rtpSend(t, rtpUDPConn(t, port), rtpPackets(t, 0x4001), false)
	rtpWaitInfo(t, c, "00004001", true)
	rtpObserve(c, "00004001")
}

// TestRTP_timeoutHook 超过 rtp_proxy.timeoutSec 一直没有数据：服务被移除并回调 on_rtp_server_timeout。
func TestRTP_timeoutHook(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{
		Mutates: "开 RTP 收流端口 rtp/idle1 后不推流",
		Start: harness.StartOptions{
			HookNames:     []string{"on_rtp_server_timeout"},
			ExtraOverlays: []harness.ConfigOverlay{{Section: "rtp_proxy", Key: "timeoutSec", Value: rtpTimeoutSec}},
		},
	})
	rtpOpen(c, "port", "0", "stream_id", "idle1", "ssrc", "77", "re_use_port", "1", "tcp_mode", "1")
	c.HookWait("/index/hook/on_rtp_server_timeout", 1, rtpPollTimeout,
		harness.Rule{In: harness.InHeader("Host"), Equals: "{{hook.host}}", Reason: "容器访问宿主 Hook 的主机名与端口"},
		harness.Rule{In: harness.InHeader("Content-Length"), Shape: `[0-9]+`, Tag: "content_length", Reason: "体里的 mediaServerId 长度固定，这里只验证有这个头"},
		harness.Rule{In: harness.InBody, Path: "mediaServerId", Equals: "{{mediaServerId}}", Reason: "mediaServerId 与配置一致"},
		harness.Rule{In: harness.InBody, Path: "local_port", Shape: `[0-9]+`, Tag: "rtp_port", Reason: "端口由服务随机分配"},
	)
	rtpWaitListEmpty(t, c)
	rtpHTTP(c, harness.API("listRtpServer"))
}

// rtpQuery 直接调一次接口并解析成 map，不记入观测：轮询用的请求次数不固定，不能进金样。
func rtpQuery(t *testing.T, c *harness.Case, name string, kv ...string) map[string]any {
	t.Helper()
	srv := c.Server()
	q := url.Values{"secret": {srv.Secret()}}
	for i := 0; i+1 < len(kv); i += 2 {
		q.Set(kv[i], kv[i+1])
	}
	resp, err := http.Get(srv.HTTPBaseURL() + "/index/api/" + name + "?" + q.Encode())
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close() //nolint:errcheck // 尽力清理：只读响应体
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatalf("响应不是 JSON：%v\n%s", err, body)
	}
	return m
}
