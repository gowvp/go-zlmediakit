package conformance

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

const (
	// senderHook 是发送异常退出时的通知地址，正常停止也要检查是否误报。
	senderHook = "/index/hook/on_send_rtp_stopped"
	// senderWait 限制本地连接与收包时间，失效的发送器不能拖住整套测试。
	senderWait = 5 * time.Second
	// senderPrime 是建立 H264 源的起始包数，和审查复现脚本一致。
	senderPrime = 8
)

// senderAPI 补齐同一条真实收流源的标识，避免各操作误用不同的流。
func senderAPI(name string, kv ...string) harness.Request {
	return harness.API(name, append([]string{"vhost", "__defaultVhost__", "app", "rtp", "stream", "sender"}, kv...)...)
}

// TestRTPSenderArgs 逐个删除必填字段，并检查鉴权优先级与找不到源时的错误文本。
func TestRTPSenderArgs(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{Mutates: "对不存在的流检查五个外发接口"})
	for _, api := range []struct {
		name string
		args []string
	}{
		{"startSendRtp", []string{"ssrc", "1", "dst_url", "127.0.0.1", "dst_port", "9", "is_udp", "1"}},
		{"startSendRtpPassive", []string{"ssrc", "1"}},
		{"startSendRtpTalk", []string{"ssrc", "1", "recv_stream_id", "target"}},
		{"listRtpSender", nil}, {"stopSendRtp", nil},
	} {
		req := senderAPI(api.name, api.args...)
		c.HTTP(req)
		parts := strings.Split(req.Target, "&")
		for i := 1; i < len(parts); i++ {
			miss := req
			miss.Target = strings.Join(slices.Delete(slices.Clone(parts), i, i+1), "&")
			c.HTTP(miss)
		}
		for _, secret := range []string{"", "?secret=wrong"} {
			rtpHTTP(c, harness.Request{Method: "GET", Target: "/index/api/" + api.name + secret}, wrongSecretRules()...)
		}
	}
}

// senderSource 先等媒体源真正发布再启动外发，避免只检测到收流套接字就调用接口。
func senderSource(t *testing.T, c *harness.Case, stream string, packets [][]byte, tcp bool) net.Conn {
	only := "0"
	if stream == "voice" {
		only = "1"
	}
	port := rtpOpen(c, "port", "0", "stream_id", stream, "tcp_mode", "1", "only_track", only)
	conn := senderDial(t, port, tcp)
	rtpSend(t, conn, packets, tcp)
	deadline := time.After(senderWait)
	for {
		if rtpQuery(t, c, "isMediaOnline", "vhost", "__defaultVhost__", "app", "rtp", "stream", stream, "schema", "rtsp")["online"] == true {
			return conn
		}
		select {
		case <-deadline:
			t.Fatalf("%s 未发布：%s", stream, c.Server().Logs())
		case <-time.After(rtpPollInterval):
		}
	}
}

// senderDial 按给定传输连接本机映射端口，收流和被动外发共用这条路径。
func senderDial(t *testing.T, port int, tcp bool) net.Conn {
	if !tcp {
		return rtpUDPConn(t, port)
	}
	conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), senderWait)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() }) // 尽力清理：服务端可能已断开
	return conn
}

// senderStart 只屏蔽操作系统分配的端口，仍要求非零且在有效范围内。
func senderStart(t *testing.T, c *harness.Case, req harness.Request) int {
	resp := rtpHTTP(c, req, volatileRule("local_port", "[1-9][0-9]{0,4}", "port", "服务端自动选择本地端口"), ignoredNumberBodyLengthRule("端口位数"))
	s, ok := resp.JSONString("local_port")
	port, err := strconv.Atoi(s)
	if !ok || err != nil || port <= 0 || port > 65535 {
		t.Fatalf("外发未启动：%s", resp.Body)
	}
	return port
}

// senderHooks 用独立接收器核实通知次数和时机，避免并发用例相互干扰。
func senderHooks(t *testing.T) (*harness.Case, *harness.HookServer) {
	h := harness.StartHookServer(t)
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "创建 RTP 收流和外发并检查停止通知", Start: harness.StartOptions{Hook: h, HookNames: []string{"on_send_rtp_stopped"}}})
	senderSource(t, c, "sender", rtpPackets(t, 1)[:senderPrime], false)
	return c, h
}

// senderObserveHook 对比完整通知，只替换容器访问宿主机的地址与配置生成的实例名。
func senderObserveHook(c *harness.Case, n int) {
	c.HookWait(senderHook, n, senderWait,
		harness.Rule{In: harness.InHeader("Host"), Equals: "{{hook.host}}", Reason: "测试台 Hook 地址随端口变化"},
		harness.Rule{In: harness.InBody, Path: "mediaServerId", Equals: "{{mediaServerId}}", Reason: "实例 ID 来自配置"})
}

// TestRTPSenderStopped 对比等待超时、TCP 断开、主动停止和源流关闭，确认无重复通知。
func TestRTPSenderStopped(t *testing.T) {
	c, h := senderHooks(t)
	for i, udp := range []string{"0", "1"} {
		senderStart(t, c, senderAPI("startSendRtpPassive", "ssrc", "101", "is_udp", udp, "close_delay_ms", "250"))
		senderObserveHook(c, i+1)
		rtpHTTP(c, senderAPI("listRtpSender"))
	}
	port := senderStart(t, c, senderAPI("startSendRtpPassive", "ssrc", "102"))
	peer := senderDial(t, port, true)
	if err := peer.Close(); err != nil {
		t.Fatal(err)
	}
	senderObserveHook(c, 3)
	rtpHTTP(c, senderAPI("listRtpSender"))
	senderStart(t, c, senderAPI("startSendRtpPassive", "ssrc", "103"))
	rtpHTTP(c, senderAPI("stopSendRtp", "ssrc", "103"))
	rtpHTTP(c, senderAPI("stopSendRtp", "ssrc", "103"))
	port = senderStart(t, c, senderAPI("startSendRtpPassive", "ssrc", "104"))
	peer = senderDial(t, port, true)
	rtpHTTP(c, harness.API("closeRtpServer", "stream_id", "sender"))
	rtpWaitInfo(t, c, "sender", false)
	if err := peer.SetReadDeadline(time.Now().Add(senderWait)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, peer); err != nil {
		t.Fatalf("源关闭后 TCP 未释放：%v", err)
	}
	if calls, err := h.WaitFor(senderHook, 4, rtpNegativeWindow); err == nil {
		t.Fatalf("主动停止或源关闭误报：%v", calls)
	}
}

// TestRTPSenderErrors 在有效源上覆盖错误不会被找不到源的提前返回遮挡。
func TestRTPSenderErrors(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "建立收流源以验证外发失败响应"})
	senderSource(t, c, "sender", rtpPackets(t, 1)[:senderPrime], false)
	rtpHTTP(c, senderAPI("startSendRtpTalk", "ssrc", "123", "recv_stream_id", "missing"))
	rtpHTTP(c, senderAPI("startSendRtp", "ssrc", "123", "dst_url", "127.0.0.1", "dst_port", "1", "is_udp", "0"))
	c.HTTP(senderAPI("startSendRtpPassive", "ssrc", ""))
	for _, ssrc := range []string{"中文", "@", strings.Repeat("9", 100)} {
		rtpHTTP(c, senderAPI("startSendRtpPassive", "ssrc", ssrc))
	}
	for _, ssrc := range []string{"0", "-1", "4294967296"} {
		senderStart(t, c, senderAPI("startSendRtpPassive", "ssrc", ssrc))
		rtpHTTP(c, senderAPI("stopSendRtp", "ssrc", ssrc))
	}
	rtpHTTP(c, senderAPI("stopSendRtp", "ssrc", "123"))
	port := senderStart(t, c, senderAPI("startSendRtpPassive", "ssrc", "300"))
	c.SetVar("occupied", strconv.Itoa(port))
	req := senderAPI("startSendRtpPassive", "ssrc", "301")
	req.Target += "&src_port={{occupied}}"
	rtpHTTP(c, req, harness.Rule{In: harness.InBody, Regex: "port: ([0-9]+),", Equals: "{{occupied}}", Reason: "端口由上一步分配"})
}

// senderRead 处理 TCP 长度前缀和 UDP 单报文，校验线上版本、MTU、SSRC 和负载类型。
func senderRead(t *testing.T, conn net.Conn, tcp bool, pt byte) []byte {
	p := senderPacket(t, conn, tcp, pt)
	if binary.BigEndian.Uint32(p[8:]) != 12345 {
		t.Fatalf("SSRC 错误：%x", p[:12])
	}
	return p
}

// senderPacket 按线上的 TCP 长度前缀或 UDP 数据报读取，先校验固定头再交给对应媒体用例。
func senderPacket(t *testing.T, conn net.Conn, tcp bool, pt byte) []byte {
	var data [2048]byte
	if err := conn.SetReadDeadline(time.Now().Add(senderWait)); err != nil {
		t.Fatal(err)
	}
	var n int
	var err error
	if tcp {
		if _, err = io.ReadFull(conn, data[:2]); err != nil {
			t.Fatal(err)
		}
		n = int(binary.BigEndian.Uint16(data[:2]))
		if n > len(data) {
			t.Fatalf("TCP RTP 长度异常 %d", n)
		}
		_, err = io.ReadFull(conn, data[:n])
	} else {
		n, err = conn.Read(data[:])
	}
	if err != nil {
		t.Fatal(err)
	}
	if n <= 12 || n > 1400 || data[0] != 0x80 || data[1]&127 != pt {
		t.Fatalf("RTP 长度或包头错误 n=%d header=%x", n, data[:12])
	}
	return bytes.Clone(data[:n])
}

// TestRTPSenderConcurrent 按固定顺序登记，随后并发停止两路外发，同时验证同一 SSRC 的替换和多发语义。
func TestRTPSenderConcurrent(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "同一媒体源上并发操作两个 RTP 发送器"})
	senderSource(t, c, "sender", rtpPackets(t, 1)[:senderPrime], false)
	for _, id := range []string{"111", "222"} {
		senderStart(t, c, senderAPI("startSendRtpPassive", "ssrc", id))
	}
	rtpHTTP(c, senderAPI("listRtpSender"))
	results := make(chan error, 2)
	for _, id := range []string{"111", "222"} {
		go func() { results <- senderStop(c.Server(), senderAPI("stopSendRtp", "ssrc", id)) }()
	}
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	rtpHTTP(c, senderAPI("listRtpSender"))
	for _, multi := range []string{"0", "0", "1"} {
		senderStart(t, c, senderAPI("startSendRtpPassive", "ssrc", "100", "ssrc_multi_send", multi))
		rtpHTTP(c, senderAPI("listRtpSender"))
	}
	rtpHTTP(c, senderAPI("stopSendRtp", "ssrc", "100"))
	rtpHTTP(c, senderAPI("listRtpSender"))
}

// senderStop 为并发停止使用独立连接，严格检查完整成功响应，避免调度顺序影响金样。
func senderStop(srv harness.Server, req harness.Request) error {
	url := srv.HTTPBaseURL() + strings.Replace(req.Target, "{{secret}}", srv.Secret(), 1)
	client := http.Client{Timeout: senderWait}
	res, err := client.Get(url)
	if err != nil {
		return err
	}
	defer res.Body.Close() // 尽力清理：并发客户端结束
	body, err := io.ReadAll(res.Body)
	if err != nil {
		return err
	}
	if res.StatusCode != http.StatusOK || string(body) != "{\n\t\"code\" : 0\n}\n" {
		return fmt.Errorf("停发失败，HTTP %d %s", res.StatusCode, body)
	}
	return nil
}
