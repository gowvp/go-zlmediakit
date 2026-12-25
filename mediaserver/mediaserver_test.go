package mediaserver_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/gowvp/go-zlmediakit/mediaserver"
)

// TestMediaServerLifecycle 走真实监听：随机管理端口、公开媒体端口和同进程的重复启停。
// 允许超长：在同一份真实配置上连续启动、验证管理与媒体隔离、关闭并重新绑定。
func TestMediaServerLifecycle(t *testing.T) {
	path, mediaPort := testConfig(t)
	for range 2 {
		ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		srv, err := mediaserver.Start(ctx, mediaserver.Options{ConfigPath: path})
		if err != nil {
			stop()
			t.Fatal(err)
		}
		t.Cleanup(stop)
		t.Cleanup(func() {
			if err := srv.Close(); err != nil {
				t.Error(err)
			}
		})
		host, port, err := net.SplitHostPort(srv.APIAddr)
		if err != nil || host != "127.0.0.1" || port == "0" || port == strconv.Itoa(mediaPort) {
			t.Fatalf("unexpected management listener: %s (%v)", srv.APIAddr, err)
		}
		route := "/index/api/getServerConfig?secret=" + url.QueryEscape(srv.Secret)
		body := get(t, "http://"+srv.APIAddr+route, http.StatusOK)
		var reply struct {
			Code int
			Data []map[string]any
		}
		if err := json.Unmarshal(body, &reply); err != nil || reply.Code != 0 || len(reply.Data) != 1 {
			t.Fatalf("management API not ready: %s (%v)", body, err)
		}
		for _, query := range []string{"", "?secret=not-the-instance-secret"} {
			body := get(t, "http://"+srv.APIAddr+"/index/api/getServerConfig"+query, http.StatusOK)
			var denied struct{ Code int }
			if err := json.Unmarshal(body, &denied); err != nil || denied.Code != -100 {
				t.Fatalf("unauthorized management request was not rejected: %s (%v)", body, err)
			}
		}
		get(t, "http://127.0.0.1:"+strconv.Itoa(mediaPort)+route, http.StatusNotFound)
		if err := srv.Close(); err != nil {
			t.Fatal(err)
		}
		stop()
		if c, err := net.DialTimeout("tcp4", srv.APIAddr, time.Second); err == nil {
			c.Close() // 尽力清理：测试失败后关闭仍能连上的连接
			t.Fatal("management listener still live after Close")
		}
	}
}

// TestMediaServerManagementIgnoresMediaBindConfig 验证管理地址不由 INI 的媒体监听地址决定。
func TestMediaServerManagementIgnoresMediaBindConfig(t *testing.T) {
	path, mediaPort := testConfig(t)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// 不开启媒体 HTTP，配置一个无法用来监听的地址，管理端仍只能在回环上启动。
	cfg := strings.NewReplacer("listen_ip=127.0.0.1", "listen_ip=192.0.2.1", "port="+strconv.Itoa(mediaPort), "port=0").Replace(string(data))
	if err := os.WriteFile(path, []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	srv, err := mediaserver.Start(t.Context(), mediaserver.Options{ConfigPath: path})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := srv.Close(); err != nil {
			t.Error(err)
		}
	}()
	host, port, err := net.SplitHostPort(srv.APIAddr)
	if err != nil || host != "127.0.0.1" || port == "0" || srv.MediaHTTPPort != 0 {
		t.Fatalf("unexpected listeners: management=%s media=%d (%v)", srv.APIAddr, srv.MediaHTTPPort, err)
	}
	target := "http://" + srv.APIAddr + "/index/api/getServerConfig?secret=" + url.QueryEscape(srv.Secret)
	var reply struct{ Code int }
	body := get(t, target, http.StatusOK)
	if err := json.Unmarshal(body, &reply); err != nil || reply.Code != 0 {
		t.Fatalf("management API not ready: %s (%v)", body, err)
	}
}

// TestMediaServerPortConflict 验证媒体端口冲突不会报告就绪，也不影响稍后重试。
func TestMediaServerPortConflict(t *testing.T) {
	path, port := testConfig(t)
	ln, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if srv, err := mediaserver.Start(ctx, mediaserver.Options{ConfigPath: path}); err == nil {
		srv.Close() // 尽力清理：测试失败后撤销意外启动
		t.Fatal("startup reported ready with an occupied media port")
	}
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	srv, err := mediaserver.Start(ctx, mediaserver.Options{ConfigPath: path})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Close(); err != nil {
		t.Fatal(err)
	}
}

// testConfig 只打开 HTTP 媒体端口，其他媒体端口留给独立协议测试。
func testConfig(t *testing.T) (string, int) {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "go-zlm.ini")
	cfg := strings.ReplaceAll(`[general]
listen_ip=127.0.0.1
[http]
port=PORT
sslport=0
[rtsp]
port=0
sslport=0
[rtmp]
port=0
sslport=0
[rtc]
port=0
tcpPort=0
signalingPort=0
signalingSslPort=0
[rtp_proxy]
port=0
[shell]
port=0
[hook]
enable=0
`, "PORT", strconv.Itoa(port))
	if err := os.WriteFile(path, []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	return path, port
}

// get 校验真实 HTTP 状态并读取响应正文供测试检查。
func get(t *testing.T, target string, status int) []byte {
	t.Helper()
	client := http.Client{Timeout: time.Second}
	resp, err := client.Get(target)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close() // 尽力清理：关闭测试响应体
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != status {
		t.Fatalf("status %d, want %d: %s", resp.StatusCode, status, body)
	}
	return body
}

// TestMediaServerClosesLiveWebSocket 验证已升级的媒体连接不会被 HTTP Shutdown 遗留。
func TestMediaServerClosesLiveWebSocket(t *testing.T) {
	path, mediaPort := testConfig(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	srv, err := mediaserver.Start(ctx, mediaserver.Options{ConfigPath: path})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := srv.Close(); err != nil {
			t.Error(err)
		}
	})
	wsURL := "ws://127.0.0.1:" + strconv.Itoa(mediaPort) + "/live/missing.live.flv"
	conn, resp, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("媒体 WebSocket 未升级: %v (%v)", err, resp)
	}
	defer conn.CloseNow() // 尽力清理：测试退出时关客户端连接
	if err := srv.Close(); err != nil {
		t.Fatal(err)
	}
	recvCtx, recvCancel := context.WithTimeout(context.Background(), time.Second)
	defer recvCancel()
	if _, _, err := conn.Read(recvCtx); err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("旧媒体 WebSocket 未及时关闭: %v", err)
	}
}

// TestMediaServerHook 管理 API 修改 Hook 后，真实回调仍发给宿主并带上原查询鉴权参数。
// 允许超长：完整覆盖启动、下发 Hook 配置、等待回调及资源回收。
func TestMediaServerHook(t *testing.T) {
	path, mediaPort := testConfig(t)
	if mediaPort <= 0 {
		t.Fatal("测试媒体端口未分配")
	}
	hits := make(chan string, 1)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case hits <- r.URL.Query().Get("host_token"):
		default:
		}
		w.Header().Set("Content-Type", "application/json")
		_, err := io.WriteString(w, `{"code":0}`)
		if err != nil {
			t.Error(err)
		}
	}))
	defer receiver.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	srv, err := mediaserver.Start(ctx, mediaserver.Options{ConfigPath: path})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := srv.Close(); err != nil {
			t.Error(err)
		}
	})
	args := url.Values{"secret": {srv.Secret}, "hook.enable": {"1"}, "hook.alive_interval": {"0.05"}, "hook.on_server_keepalive": {receiver.URL + "/hook?host_token=retained"}}
	var reply struct{ Code int }
	body := get(t, "http://"+srv.APIAddr+"/index/api/setServerConfig?"+args.Encode(), http.StatusOK)
	if err := json.Unmarshal(body, &reply); err != nil || reply.Code != 0 {
		t.Fatalf("setServerConfig: %s (%v)", body, err)
	}
	select {
	case key := <-hits:
		if key != "retained" {
			t.Fatalf("hook token was %q", key)
		}
	case <-ctx.Done():
		t.Fatal("未收到真实回调")
	}
}
