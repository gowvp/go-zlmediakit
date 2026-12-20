package rtspserver

import (
	"encoding/base64"
	"strconv"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
)

// TestTunnelSplit 让首个编码字符和请求头粘包，等收到握手确认才发其余字节，确保服务端读到了不完整的四字符组。
func TestTunnelSplit(t *testing.T) {
	addr, registry := startServer(t, nil)
	get := testTunnelSide(t, addr, "GET / HTTP/1.0\r\nx-sessioncookie: split\r\n\r\n")
	url := "rtsp://localhost/live/split"
	first := base64.StdEncoding.EncodeToString(rtspwire.Request("OPTIONS", url, 1, nil, ""))
	next := base64.StdEncoding.EncodeToString(rtspwire.Request("OPTIONS", url, 2, nil, ""))
	post := testTunnelSide(t, addr, "POST / HTTP/1.0\r\nx-sessioncookie: split\r\nContent-Length: 32767\r\n\r\n"+first[:1])
	if err := post.Write([]byte(first[1:] + next)); err != nil {
		t.Fatal(err)
	}
	for _, seq := range []int{1, 2} {
		r, err := get.ReadResponse(testWait)
		if err != nil || r.Version != "RTSP/1.0" || r.Status != 200 {
			t.Fatalf("控制响应错误 %v %+v", err, r)
		}
		if got, ok := r.Header("CSeq"); !ok || got != strconv.Itoa(seq) {
			t.Fatalf("收到序号 %s，期望 %d", got, seq)
		}
	}
	if len(registry.List("", "", "", "")) != 0 {
		t.Fatal("OPTIONS 不应注册媒体")
	}
}

// testTunnelSide 通过真实 TCP 连接握手，用确认响应划分两次发送的边界。
func testTunnelSide(t *testing.T, addr, wire string) *rtspwire.Client {
	t.Helper()
	side, err := rtspwire.Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = side.Close() // 尽力清理：关闭测试连接
	})
	if err := side.Write([]byte(wire)); err != nil {
		t.Fatal(err)
	}
	r, err := side.ReadResponse(testWait)
	if err != nil || r.Version != "HTTP/1.0" || r.Status != 200 {
		t.Fatalf("隧道握手失败 %v %+v", err, r)
	}
	return side
}

// TestTunnelIsolation 在同一服务并发读写多组隧道，每组连续取不同范围的序号，防止复用读缓冲导致串流。
func TestTunnelIsolation(t *testing.T) {
	addr, registry := startServer(t, nil)
	t.Run("并发控制", func(t *testing.T) {
		for i := range 8 {
			t.Run(strconv.Itoa(i), func(t *testing.T) {
				t.Parallel()
				head := " / HTTP/1.0\r\nx-sessioncookie: " + strconv.Itoa(i) + "\r\n\r\n"
				get := testTunnelSide(t, addr, "GET"+head)
				post := testTunnelSide(t, addr, "POST"+head)
				for j := range 16 {
					seq := 100*i + j + 1
					req := rtspwire.Request("OPTIONS", "rtsp://localhost/live/a", seq, nil, "")
					if err := post.Write([]byte(base64.StdEncoding.EncodeToString(req))); err != nil {
						t.Fatal(err)
					}
					r, err := get.ReadResponse(testWait)
					if err != nil || r.Status != 200 {
						t.Fatalf("控制失败 %v %+v", err, r)
					}
					if got, ok := r.Header("CSeq"); !ok || got != strconv.Itoa(seq) {
						t.Fatalf("响应序号 %s，期望 %d", got, seq)
					}
				}
			})
		}
	})
	if len(registry.List("", "", "", "")) != 0 {
		t.Fatal("OPTIONS 不应注册媒体")
	}
}
