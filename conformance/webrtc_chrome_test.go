package conformance

import (
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

const (
	// 浏览器抓图和退出要处理配置与磁盘操作，单独计时以免和媒体收包共用超时。
	chromeTimeout = 25 * time.Second
	// 双倍像素截图经过 base64 编码后仍限制大小，避免异常响应占满内存。
	chromeMaxMessage = 8 << 20
)

// 浏览器只运行仓内测试页面，避免依赖公网脚本或用户自己的登录状态。
//
//go:embed testdata/webrtc.js
var chromeScript string

type rtcChrome struct {
	conn *websocket.Conn
	id   int
}

// chromePath 只使用本机 Chrome，避免测试时临时下载浏览器或加载用户扩展。
func chromePath(t *testing.T) string {
	t.Helper()
	for _, name := range []string{"google-chrome", "chromium", "chrome", "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome", `C:\Program Files\Google\Chrome\Application\chrome.exe`} {
		if path, err := exec.LookPath(name); err == nil {
			return path
		}
	}
	t.Skip("浏览器实播需要本机 Chrome 或 Chromium")
	return ""
}

// openChrome 每端分配独立的进程、临时配置和随机调试端口，结束时还要核对退出状态。
func openChrome(t *testing.T) *rtcChrome {
	t.Helper()
	profile := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, chromePath(t), "--headless=new", "--remote-debugging-port=0", "--user-data-dir="+profile, "--no-first-run", "--no-default-browser-check", "--disable-background-networking", "--disable-extensions", "--autoplay-policy=no-user-gesture-required", "--mute-audio", "about:blank")
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	b := new(rtcChrome)
	t.Cleanup(func() {
		timer := time.AfterFunc(chromeTimeout, cancel)
		defer timer.Stop()
		defer cancel()
		if b.conn != nil {
			defer b.conn.CloseNow() // 尽力清理：进程退出时调试连接会自动关闭
			if err := wsjson.Write(ctx, b.conn, map[string]any{"id": b.id + 1, "method": "Browser.close"}); err != nil {
				t.Error(err)
			}
		} else {
			cancel()
		}
		if err := cmd.Wait(); err != nil {
			t.Error(err)
		}
		t.Log("Chrome 退出码", cmd.ProcessState.ExitCode())
	})
	b.conn = chromePage(t, profile)
	b.conn.SetReadLimit(chromeMaxMessage)
	b.call(t, "Emulation.setDeviceMetricsOverride", map[string]any{"width": 760, "height": 330, "deviceScaleFactor": 2, "mobile": false})
	b.eval(t, chromeScript, nil)
	return b
}

// chromeAddr 只查新配置中 Chrome 自己写入的端口，防止误连其他用户窗口。
func chromeAddr(t *testing.T, profile string) string {
	t.Helper()
	var port int
	shellWaitFor(t, "Chrome 调试端口", func() bool {
		p, err := os.ReadFile(filepath.Join(profile, "DevToolsActivePort"))
		if errors.Is(err, os.ErrNotExist) || len(p) == 0 && err == nil {
			return false
		}
		if err != nil {
			t.Fatal(err)
		}
		line, _, ok := strings.Cut(string(p), "\n")
		if !ok {
			return false
		}
		port, err = strconv.Atoi(line)
		if err != nil || port < 1 || port > 65535 {
			t.Fatal("无效调试端口", line)
		}
		return true
	})
	return "127.0.0.1:" + strconv.Itoa(port)
}

// chromePage 用回环地址打开本轮的空白页面，只让测试脚本控制这一个窗口。
func chromePage(t *testing.T, profile string) *websocket.Conn {
	t.Helper()
	base := chromeAddr(t, profile)
	ctx, cancel := context.WithTimeout(t.Context(), chromeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", "http://"+base+"/json/list", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close() // 尽力清理：本地调试列表只读一次
	var pages []struct{ Type, WebSocketDebuggerURL string }
	if err = json.NewDecoder(resp.Body).Decode(&pages); err != nil {
		t.Fatal(err)
	}
	for _, p := range pages {
		if p.Type == "page" && strings.HasPrefix(p.WebSocketDebuggerURL, "ws://"+base+"/devtools/page/") {
			conn, _, err := websocket.Dial(ctx, p.WebSocketDebuggerURL, nil)
			if err != nil {
				t.Fatal(err)
			}
			return conn
		}
	}
	t.Fatal("没有本轮浏览器页面")
	return nil
}

// call 串行匹配本次调试请求，跳过浏览器主动上报的事件，超时后不复用连接。
func (b *rtcChrome) call(t *testing.T, method string, params map[string]any) json.RawMessage {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), chromeTimeout)
	defer cancel()
	b.id++
	if err := wsjson.Write(ctx, b.conn, map[string]any{"id": b.id, "method": method, "params": params}); err != nil {
		t.Fatal(err)
	}
	for {
		var reply struct {
			ID            int
			Result, Error json.RawMessage
		}
		if err := wsjson.Read(ctx, b.conn, &reply); err != nil {
			t.Fatal(method, err)
		}
		if reply.ID != b.id {
			continue
		}
		if reply.Error != nil {
			t.Fatal(method, string(reply.Error))
		}
		return reply.Result
	}
}

// eval 等浏览器中的异步操作完成，页面抛错和没有返回值要分别处理。
func (b *rtcChrome) eval(t *testing.T, expr string, out any) {
	t.Helper()
	raw := b.call(t, "Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true, "awaitPromise": true})
	var r struct {
		Result           struct{ Value json.RawMessage }
		ExceptionDetails *struct {
			Text      string
			Exception struct{ Description string }
		}
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatal(err)
	}
	if ex := r.ExceptionDetails; ex != nil {
		t.Fatal(ex.Text, ex.Exception.Description)
	}
	if out != nil {
		if err := json.Unmarshal(r.Result.Value, out); err != nil {
			t.Fatal(err)
		}
	}
}

// capture 将实际解码画面和同一连接的统计留在临时目录，用随机后缀区分每轮运行。
func (b *rtcChrome) capture(t *testing.T, name string) {
	t.Helper()
	var image struct{ Data string }
	raw := b.call(t, "Page.captureScreenshot", map[string]any{"format": "png"})
	if err := json.Unmarshal(raw, &image); err != nil {
		t.Fatal(err)
	}
	png, err := base64.StdEncoding.DecodeString(image.Data)
	if err != nil || len(png) == 0 {
		t.Fatal("截图无效", err)
	}
	dir := filepath.Join(harness.ModuleRoot(t), "tmp", "rtc-browser")
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	f, err := os.CreateTemp(dir, fmt.Sprintf("%s-*.png", name))
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.Write(png)
	if err = errors.Join(err, f.Close()); err != nil {
		t.Fatal(err)
	}
	t.Log("运行截图", f.Name())
}
