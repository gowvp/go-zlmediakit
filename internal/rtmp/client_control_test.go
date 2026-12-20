package rtmp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"testing"
	"time"
)

const (
	// clientWait 限制本机测试的等待时间，防止取消失效时拖住整个测试进程。
	clientWait = time.Second
	// clientParams 故意混合转义字符和重复参数，以便发现重编码或丢失参数。
	clientParams = "token=x%2By&vhost=v.com&token=2"
)

// TestClientURLBounds 验证无效地址不会静默连到默认端口，也不会泄露凭据。
func TestClientURLBounds(t *testing.T) {
	for _, addr := range []string{"rtmp:///live/s", "rtmp://h:0/live/s", "rtmp://h:70000/live/s", "rtmp://h//s", "rtmp://h/a/", "rtmp://u:p@h:abc/a/b"} {
		if _, err := ParseClientURL(addr); err == nil || err.Error() != "rtmp url非法" {
			t.Errorf("%s 返回 %v", addr, err)
		}
	}
	u, err := ParseClientURL("rtmp://u:p@h:1935/app/sub/id?" + clientParams)
	if err != nil || u.App != "app/sub" || u.Stream != "id" || u.RawQuery != clientParams || u.TcURL != "rtmp://h:1935/app/sub" {
		t.Fatalf("解析结果 %+v, %v", u, err)
	}
}

// TestClientCancel 在客户端已经发出请求后取消，防止尚未建立连接就退出的假阳性。
func TestClientCancel(t *testing.T) {
	for _, stage := range []string{"tls", "handshake", "connect"} {
		for _, push := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/push=%t", stage, push), func(t *testing.T) {
				t.Parallel()
				testSilentPeer(t, stage, push)
			})
		}
	}
}

// testSilentPeer 在独立端口模拟无响应的服务器，确保并发用例不会互相干扰。
func testSilentPeer(t *testing.T, stage string, push bool) {
	t.Helper()
	l, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := l.SetDeadline(time.Now().Add(clientWait)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	url := "rtmp://" + l.Addr().String() + "/live/s"
	if stage == "tls" {
		url = "rtmps" + url[4:]
	}
	done := make(chan error, 1)
	go func() {
		if push {
			done <- NewPusher(url).Run(ctx, &clientMockSource{})
			return
		}
		done <- NewPuller(url).Run(ctx, &clientMockSink{})
	}()
	conn, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	stallClient(t, conn, stage)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(clientWait):
		t.Fatal("取消后 Run 仍然阻塞")
	}
}

// stallClient 只完成指定阶段之前的交互，确认客户端确实进入目标阶段。
func stallClient(t *testing.T, conn net.Conn, stage string) {
	t.Helper()
	if err := conn.SetDeadline(time.Now().Add(clientWait)); err != nil {
		t.Fatal(err)
	}
	if stage == "connect" {
		c := make([]byte, c0c1Size)
		if _, err := io.ReadFull(conn, c); err != nil {
			t.Fatal(err)
		}
		reply, err := serverHandshake(c)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = conn.Write(reply); err != nil {
			t.Fatal(err)
		}
		if _, err = io.ReadFull(conn, c[:handshakeBlock]); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := io.ReadFull(conn, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
}

// rejectClientHandler 记录实际到达鉴权层的参数，再分别拒绝播放和发布。
type rejectClientHandler struct {
	clientTestHandler
	info chan MediaInfo
}

// Publish 模拟重复发布，核对客户端是否保留了状态码。
func (h *rejectClientHandler) Publish(_ context.Context, info MediaInfo, _ Peer) (Publisher, error) {
	h.info <- info
	return nil, ErrAlreadyPublishing
}

// AuthPlay 在查找流之前拒绝播放，验证错误能和流不存在区分。
func (h *rejectClientHandler) AuthPlay(_ context.Context, info MediaInfo, _ Peer) error {
	h.info <- info
	return errors.New("deny")
}

// TestClientReject 复用两个客户端各运行两次，核对代理重试时的查询串和错误信息。
func TestClientReject(t *testing.T) {
	h := &rejectClientHandler{info: make(chan MediaInfo, 1)}
	addr := fmt.Sprintf("rtmp://127.0.0.1:%d/live/test?%s", startRTMP(t, NewServer(DefaultConfig(), h)), clientParams)
	pull, push := NewPuller(addr), NewPusher(addr)
	check := func(err error, want string) {
		t.Helper()
		if err == nil || err.Error() != want {
			t.Errorf("错误 %v，期望 %s", err, want)
		}
		if got := recv(t, h.info); got.Params != clientParams || got.Stream != "test" {
			t.Errorf("服务端收到 %+v", got)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*clientWait)
	defer cancel()
	for range 2 {
		check(pull.Run(ctx, &clientMockSink{}), "play 失败:error NetStream.Play.BadAuth")
		check(push.Run(ctx, &clientMockSource{}), "publish 失败:error NetStream.Publish.BadName")
	}
}

// TestClientHTTPHandshake 模拟 HTTP 端口提前返回短响应，自定义原因短语可查出硬编码整行的问题。
func TestClientHTTPHandshake(t *testing.T) {
	l, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := l.SetDeadline(time.Now().Add(clientWait)); err != nil {
		t.Fatal(err)
	}
	c, err := NewClient("rtmp://" + l.Addr().String() + "/live/s")
	if err != nil {
		t.Fatal(err)
	}
	c.handshakeTimeout = clientWait / 4
	done := make(chan error, 1)
	start := time.Now()
	go func() { done <- c.Dial(t.Context()) }()
	conn, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err = io.ReadFull(conn, make([]byte, c0c1Size)); err != nil {
		t.Fatal(err)
	}
	if _, err = io.WriteString(conn, "HTTP/1.1 400 Invalid Request\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil || err.Error() != "play rtmp timeout" || time.Since(start) < c.handshakeTimeout {
		t.Fatalf("错连 HTTP 耗时 %s，返回 %v", time.Since(start), err)
	}
}

// TestClientHandshakeShortReply 只接受可解析的 HTTP 400，避免普通断开和鉴权拒绝被改成超时。
func TestClientHandshakeShortReply(t *testing.T) {
	for _, reply := range []string{"", "\x03\x00", "HTTP/1.1 400", "HTTP/1.1 403 Forbidden\r\n\r\n"} {
		if httpHandshakeRejected([]byte(reply)) {
			t.Errorf("误判握手响应 %q", reply)
		}
	}
}

// playbackTestConn 只接收客户端的控制写入，让测试能精确安排应答顺序。
type playbackTestConn struct{ net.Conn }

// Write 模拟控制命令已成功送达，暂停状态仍要等待上游确认。
func (playbackTestConn) Write(data []byte) (int, error) { return len(data), nil }

// 允许超长：同一连接上连续发送与消费确认，必须保留完整操作顺序才能检查一次性匹配。
// TestClientPlaybackStatus 只允许消费当前流内对应请求的一次拒绝，其他错误仍须报告。
func TestClientPlaybackStatus(t *testing.T) {
	c := &Client{conn: playbackTestConn{}, streamID: 1, chunkOut: defaultChunkSize, requestID: playTransaction}
	p := new(Puller)
	p.client.Store(c)
	reply := func(stream uint32, id int, level, code string, wantErr bool) {
		t.Helper()
		body := EncodeAMF0("onStatus", id, nil, Object{"level": level, "code": code})
		err := c.deliverClientMessage(&message{typ: TypeCmd, stream: stream, body: body}, &clientMockSink{})
		if (err != nil) != wantErr {
			t.Fatalf("流 %d 事务 %d %s，错误 %v", stream, id, code, err)
		}
	}
	if err := p.Pause(true); err != nil {
		t.Fatal(err)
	}
	if c.paused.Load() {
		t.Fatal("上游尚未确认暂停")
	}
	reply(1, 0, "error", "NetStream.Play.BadAuth", true)
	reply(1, 0, "error", "NetStream.Play.Failed", true)
	reply(1, 0, "error", "NetStream.Seek.Failed", true)
	reply(2, 0, "error", "NetStream.Pause.Failed", true)
	reply(1, 5, "error", "NetStream.Pause.Failed", true)
	reply(1, 4, "error", "NetStream.Pause.Failed", false)
	reply(1, 0, "error", "NetStream.Pause.Failed", true)
	if c.paused.Load() {
		t.Fatal("拒绝后错误进入暂停状态")
	}
	if err := p.Pause(true); err != nil {
		t.Fatal(err)
	}
	reply(1, 0, "status", "NetStream.Pause.Notify", false)
	if !c.paused.Load() {
		t.Fatal("确认后没有暂停")
	}
	if err := p.Pause(false); err != nil {
		t.Fatal(err)
	}
	reply(1, 0, "error", "NetStream.Pause.Failed", true)
	if !c.paused.Load() {
		t.Fatal("恢复失败后错误清除了暂停状态")
	}
}

// TestClientPendingControls 验证不回应的上游不会让待确认请求无限增长，已确认的槽位可以复用。
func TestClientPendingControls(t *testing.T) {
	c := &Client{conn: playbackTestConn{}, streamID: 1, chunkOut: defaultChunkSize, requestID: playTransaction}
	p := new(Puller)
	p.client.Store(c)
	for range maxPendingControls {
		if err := p.SeekTo(10); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.SeekTo(20); err != nil {
		t.Fatal(err)
	}
	if len(c.pending) != maxPendingControls || c.pending[0].id != playTransaction+2 {
		t.Fatal("未限制待确认队列或错误丢弃新命令")
	}
	body := EncodeAMF0("onStatus", 0, nil, Object{"level": "error", "code": "NetStream.Seek.Failed"})
	if err := c.deliverClientMessage(&message{typ: TypeCmd, stream: 1, body: body}, &clientMockSink{}); err != nil {
		t.Fatal(err)
	}
	if err := p.SeekTo(20); err != nil {
		t.Fatal(err)
	}
}
