package rtsp

import (
	"bufio"
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/auth"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/conn"

	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// TestClientURL 检查地址无效时提前返回，并保留默认端口和查询串的原始形式。
func TestClientURL(t *testing.T) {
	for _, raw := range []string{"", "rtsp://", "http://camera", "rtsp://host:0", "rtsp://host:65536", "rtsp://host/a\rb", "rtsp://host/" + strings.Repeat("a", clientURLLimit)} {
		if _, err := ParseClientURL(raw); err == nil {
			t.Errorf("接受非法地址 %q", raw)
		}
	}
	u, err := ParseClientURL("rtsps://admin:p%40ss@[::1]/live/1?token=a%2Bb")
	if err != nil || u.address() != "[::1]:322" || u.Raw != "rtsps://[::1]/live/1?token=a%2Bb" || u.Password != "p@ss" {
		t.Fatalf("地址未正确拆分 %v", err)
	}
	u, err = ParseClientURL("rtsp://cam:554/live/ch1")
	if err != nil || u.Raw != "rtsp://cam:554/live/ch1" || u.Port != 554 {
		t.Fatal("显式端口丢失")
	}
}

// peerFrames 只提供序列头，随后阻塞，检测推流断线能否打断源读取。
type peerFrames struct{ n, closed int }

// MetaData 用配置帧建轨，覆盖源缺少元数据的情况。
func (f *peerFrames) MetaData() (any, bool) { return nil, false }

// ReadPacket 送出两条真实配置，随后只等待取消。
func (f *peerFrames) ReadPacket(ctx context.Context) (uint8, uint32, []byte, error) {
	f.n++
	switch f.n {
	case 1:
		return rtmp.TypeVideo, 0, w.H264Config(), nil
	case 2:
		return rtmp.TypeAudio, 0, w.AACConfig(), nil
	}
	<-ctx.Done()
	return 0, 0, nil, context.Cause(ctx)
}

// SetMetaData 收到描述后继续握手，断开时另查关闭次数。
func (f *peerFrames) SetMetaData(any) error { return nil }

// WritePacket 只统计配置包，因为对端在播放后立即中断。
func (f *peerFrames) WritePacket(uint8, uint32, []byte) error { f.n++; return nil }

// Close 记录每次运行对应的释放次数，防止重复清理。
func (f *peerFrames) Close() error { f.closed++; return nil }

// 允许超长：两次复用同一个监听端口和客户端，检查每轮结束后的连接状态。
// TestClientAuthReuse 两次使用同一对象，检查鉴权、并发访问和断线时会话状态不会互相污染。
func TestClientAuthReuse(t *testing.T) {
	for _, op := range []string{"pull", "push"} {
		for _, mode := range []string{"basic", "digest", "wrong", "cancel", "timeout"} {
			t.Run(op+"/"+mode, func(t *testing.T) {
				t.Parallel()
				ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
				if err != nil {
					t.Fatal(err)
				}
				defer func() {
					_ = ln.Close() // 尽力清理：回收本用例的随机监听端口
				}()
				password := "pw"
				if mode == "wrong" {
					password = "wrong"
				}
				raw := "rtsp://cam:" + password + "@" + ln.Addr().String() + "/live/1"
				pull, push := NewPuller(raw), NewPusher(raw)
				for range 2 {
					f := &peerFrames{}
					timeout := 2 * time.Second
					if mode == "timeout" {
						timeout = 150 * time.Millisecond
					}
					ctx, cancel := context.WithTimeout(t.Context(), timeout)
					done := make(chan error, 1)
					go func() {
						if op == "push" {
							done <- push.Run(ctx, f)
						} else {
							done <- pull.Run(ctx, f)
						}
					}()
					testClientPeer(t, ln, mode, cancel)
					select {
					case err := <-done:
						checkClientExit(t, mode, err)
					case <-time.After(time.Second):
						cancel()
						t.Fatal("断开或取消后没有退出")
					}
					cancel()
					if op == "pull" && f.closed != 1 {
						t.Fatalf("关闭次数 %d", f.closed)
					}
				}
			})
		}
	}
}

// checkClientExit 区分网络中断、鉴权失败和超时，避免拿超时冒充鉴权成功。
func checkClientExit(t *testing.T, mode string, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("提前成功")
	}
	switch mode {
	case "wrong":
		if !strings.Contains(err.Error(), "401") {
			t.Fatal(err)
		}
	case "cancel":
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case "timeout":
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
	default:
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	}
}

// 允许超长：把同一条连接的握手、鉴权和中断放在一起，便于核对命令顺序。
// testClientPeer 以本机 TCP 连接复现静默、401 和播放中断，读写共用一条有界的连接。
func testClientPeer(t *testing.T, ln *net.TCPListener, mode string, cancel context.CancelFunc) {
	t.Helper()
	if err := ln.SetDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	c, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = c.Close() // 尽力清理：模拟设备中断连接
	}()
	if err := c.SetDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	wire := conn.NewConn(bufio.NewReader(c), c)
	for i := range 8 {
		req, err := wire.ReadRequest()
		if err != nil {
			t.Fatal(err)
		}
		if req.URL.User != nil {
			t.Fatal("请求行泄露凭据")
		}
		if mode == "cancel" || mode == "timeout" {
			if mode == "cancel" {
				cancel()
			}
			if _, err := wire.Read(); err == nil || errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("未按时断开 %v", err)
			}
			return
		}
		res := authReply(t, req, i, mode)
		if err := wire.WriteResponse(res); err != nil {
			t.Fatal(err)
		}
		if i > 0 && (mode == "wrong" || req.Method == base.Play || req.Method == base.Record) {
			return
		}
	}
	t.Fatal("握手命令过多")
}

// authReply 每条后续命令都重新验证 URI 和凭据，确保客户端没有漏发鉴权头。
func authReply(t *testing.T, req *base.Request, i int, mode string) *base.Response {
	t.Helper()
	h := base.Header{"CSeq": req.Header["CSeq"]}
	res := &base.Response{StatusCode: base.StatusOK, Header: h}
	if i == 0 || mode == "wrong" {
		res.StatusCode = base.StatusUnauthorized
		h["WWW-Authenticate"] = base.HeaderValue{MakeChallenge("test", mode == "basic", "1234")}
		if i == 0 {
			return res
		}
	}
	if err := auth.Verify(req, "cam", "pw", nil, "test", "1234"); (err != nil) != (mode == "wrong") {
		t.Fatalf("%s 鉴权失败 %v", req.Method, err)
	}
	switch req.Method {
	case base.Describe:
		h["Content-Type"] = base.HeaderValue{"application/sdp"}
		res.Body = []byte("v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=cam\r\nt=0 0\r\na=control:*\r\nm=video 0 RTP/AVP 96\r\na=rtpmap:96 H264/90000\r\na=control:trackID=0\r\n")
	case base.Setup:
		h["Transport"] = req.Header["Transport"]
		h["Session"] = base.HeaderValue{"abcd"}
	}
	return res
}
