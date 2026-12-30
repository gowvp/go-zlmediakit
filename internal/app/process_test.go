package app

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/tools/covmerge"
)

const (
	// 默认 api.secret，启动时必须被改写成随机串。
	defaultSecret = "035c73f7-bb6b-4889-a715-d9eb2d1925cc"

	// waitLimit 是各种「等某件事发生」的上限，只在失败时才会用满。
	waitLimit = 20 * time.Second

	// coverExitWait 是发出 SIGINT 后等 MediaServer 正常退出的上限，超时才强杀；与 conformance 黑盒覆盖一致。
	coverExitWait = 10 * time.Second

	// coverStopPoll 是等待进程退出时两次检查之间的间隔，用轮询而不是固定 Sleep 等结果。
	coverStopPoll = 50 * time.Millisecond
)

// testBinary 是 TestMain 里构建好的 MediaServer 可执行文件路径。
var testBinary string

// TestMain 构建一次带覆盖率的 MediaServer，供本包的进程级用例反复启动；
// 设置了 GOCOVERDIR 时覆盖数据写到那里，方便和单元测试的覆盖率合并。
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "zlm-app-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	name := "MediaServer"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	testBinary = filepath.Join(dir, name)
	out, err := exec.Command("go", "build", "-cover", "-covermode=atomic", "-o", testBinary, "../../cmd/MediaServer").CombinedOutput()
	if err != nil {
		fmt.Fprintf(os.Stderr, "构建 MediaServer 失败: %v\n%s", err, out)
		os.Exit(1)
	}
	code := m.Run()
	if err := os.RemoveAll(dir); err != nil {
		fmt.Fprintln(os.Stderr, "清理临时目录失败:", err)
	}
	os.Exit(code)
}

// freePort 找一个当前空闲的 TCP 端口。
func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := ln.Close(); err != nil {
			t.Error(err)
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

// hookSink 是接收 Hook 回调的假服务，按顺序记下收到的路径。
type hookSink struct {
	mu    sync.Mutex
	paths []string
	srv   *httptest.Server
}

// newHookSink 启动假的 Hook 接收端，所有请求都回 {"code":0,"msg":"success"}。
func newHookSink(t *testing.T) *hookSink {
	t.Helper()
	h := &hookSink{}
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		h.paths = append(h.paths, r.URL.Path)
		h.mu.Unlock()
		if _, err := io.WriteString(w, `{"code":0,"msg":"success"}`); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(h.srv.Close)
	return h
}

// has 判断是否已经收到过某个路径的回调。
func (h *hookSink) has(path string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, p := range h.paths {
		if p == path {
			return true
		}
	}
	return false
}

// proc 是一个启动起来的 MediaServer 进程。
type proc struct {
	t       *testing.T
	cmd     *exec.Cmd
	out     *syncBuffer
	conf    string
	httpPrt int
	sslPrt  int
	done    chan struct{}
	exitErr error
}

// syncBuffer 是可以并发读写的输出缓冲，进程输出和测试读取不在同一个 goroutine。
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

// Write 追加输出。
func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

// String 返回目前为止的全部输出。
func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// writeConf 在临时目录写一份只包含必要项的 config.ini（其余项取默认值），返回路径。
func writeConf(t *testing.T, dir string, extra map[string]string, httpPort, sslPort int) string {
	t.Helper()
	var b strings.Builder
	b.WriteString("[general]\nlisten_ip=127.0.0.1\n" + extra["[general]"] + "\n")
	b.WriteString("[http]\nport=" + strconv.Itoa(httpPort) + "\nsslport=" + strconv.Itoa(sslPort) + "\n")
	b.WriteString("[rtsp]\nport=0\nsslport=0\n[rtmp]\nport=0\nsslport=0\n[rtp_proxy]\nport=0\n[rtc]\nport=0\ntcpPort=0\n[srt]\nport=0\n[shell]\nport=0\n")
	b.WriteString("[api]\nsecret=" + defaultSecret + "\n")
	for k, v := range extra {
		if k == "[general]" {
			continue
		}
		b.WriteString(k + "\n" + v + "\n")
	}
	path := filepath.Join(dir, "config.ini")
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// startProc 用给定配置启动 MediaServer，等 HTTP 端口可连后返回；测试结束时确保进程被清理。
func startProc(t *testing.T, conf string, httpPort, sslPort int, args ...string) *proc {
	t.Helper()
	dir := filepath.Dir(conf)
	pem, err := os.ReadFile("../../default.pem")
	if err != nil {
		t.Fatal(err)
	}
	pemPath := filepath.Join(dir, "default.pem")
	if err := os.WriteFile(pemPath, pem, 0o644); err != nil {
		t.Fatal(err)
	}
	all := append([]string{"-c", conf, "-s", pemPath, "--log-dir", filepath.Join(dir, "log") + string(os.PathSeparator), "-t", "2"}, args...)
	p := &proc{t: t, out: &syncBuffer{}, conf: conf, httpPrt: httpPort, sslPrt: sslPort, done: make(chan struct{})}
	p.cmd = exec.Command(testBinary, all...)
	p.cmd.Stdout, p.cmd.Stderr = p.out, p.out
	p.cmd.Env = append(os.Environ(), "GOCOVERDIR="+coverDir(t, dir))
	if err := p.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		p.exitErr = p.cmd.Wait()
		close(p.done)
	}()
	t.Cleanup(func() {
		stopRunningProc(t, p)
	})
	return p
}

// stopRunningProc 在测试收尾时尽量让 MediaServer 正常退出，好把 GOCOVERDIR 覆盖数据写盘；
// Windows 不能发 SIGINT，仍直接 Kill。
func stopRunningProc(t *testing.T, p *proc) {
	t.Helper()
	select {
	case <-p.done:
		return
	default:
	}
	if runtime.GOOS == "windows" {
		if err := p.cmd.Process.Kill(); err != nil {
			t.Log("结束进程:", err)
		}
		<-p.done
		return
	}
	if err := p.cmd.Process.Signal(os.Interrupt); err != nil {
		if err := p.cmd.Process.Kill(); err != nil {
			t.Log("结束进程:", err)
		}
		<-p.done
		return
	}
	deadline := time.Now().Add(coverExitWait)
	for time.Now().Before(deadline) {
		select {
		case <-p.done:
			return
		case <-time.After(coverStopPoll):
		}
	}
	if err := p.cmd.Process.Kill(); err != nil {
		t.Log("结束进程:", err)
	}
	<-p.done
}

// coverDir 返回覆盖数据目录：外部设置了 GOCOVERDIR 就用它，否则放在测试自己的临时目录里；目录不存在就创建。
func coverDir(t *testing.T, dir string) string {
	t.Helper()
	d := os.Getenv("GOCOVERDIR")
	if d == "" {
		d = filepath.Join(dir, "cover")
	}
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	return d
}

// eventually 轮询条件直到成立或超时，超时时带上进程输出方便排查。
func (p *proc) eventually(what string, cond func() bool) {
	p.t.Helper()
	deadline := time.Now().Add(waitLimit)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		select {
		case <-p.done:
			if cond() {
				return
			}
			p.t.Fatalf("进程已退出（%v），仍未等到：%s\n输出:\n%s", p.exitErr, what, p.out.String())
		case <-time.After(50 * time.Millisecond):
		}
	}
	p.t.Fatalf("等待超时：%s\n输出:\n%s", what, p.out.String())
}

// waitReady 等 HTTP 端口能连上。
func (p *proc) waitReady() {
	p.t.Helper()
	p.eventually("HTTP 端口可连", func() bool {
		c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(p.httpPrt)), time.Second)
		if err != nil {
			return false
		}
		return c.Close() == nil
	})
}

// secret 从配置文件里读出现在的 api.secret。
func (p *proc) secret() string {
	p.t.Helper()
	data, err := os.ReadFile(p.conf)
	if err != nil {
		p.t.Fatal(err)
	}
	for _, l := range strings.Split(string(data), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "secret="); ok {
			return v
		}
	}
	p.t.Fatal("配置文件里没有 secret")
	return ""
}

// api 调一个 /index/api/ 接口，返回解析后的 JSON 对象。
func (p *proc) api(name, query string) map[string]any {
	p.t.Helper()
	url := fmt.Sprintf("http://127.0.0.1:%d/index/api/%s?secret=%s%s", p.httpPrt, name, p.secret(), query)
	resp, err := http.Get(url)
	if err != nil {
		p.t.Fatal(err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			p.t.Error(err)
		}
	}()
	var v map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil {
		p.t.Fatal(err)
	}
	return v
}

// exitCode 等进程退出并返回退出码。
func (p *proc) exitCode() int {
	p.t.Helper()
	select {
	case <-p.done:
	case <-time.After(waitLimit):
		p.t.Fatalf("进程没有退出\n输出:\n%s", p.out.String())
	}
	if p.exitErr == nil {
		return 0
	}
	if ee, ok := p.exitErr.(*exec.ExitError); ok {
		return ee.ExitCode()
	}
	p.t.Fatal(p.exitErr)
	return -1
}

// skipOnWindows 跳过依赖 POSIX 信号的用例：Windows 上没法给进程发 SIGTERM/SIGHUP。
func skipOnWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Windows 不能向进程发送 SIGTERM/SIGHUP")
	}
}

// TestStartRewritesDefaultSecret 配置里是默认 secret 时，启动后改写成 32 位随机串并写回文件，接口用新值鉴权。
func TestStartRewritesDefaultSecret(t *testing.T) {
	hp, sp := freePort(t), freePort(t)
	conf := writeConf(t, t.TempDir(), nil, hp, sp)
	p := startProc(t, conf, hp, sp)
	p.waitReady()
	if s := p.secret(); len(s) != 32 || s == defaultSecret {
		t.Fatalf("secret 没有被改写成 32 位随机串: %q", s)
	}
	if got := p.api("version", ""); got["code"] != float64(0) {
		t.Errorf("用新 secret 调用 version 失败: %v", got)
	}
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/index/api/version?secret=%s", hp, defaultSecret))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Error(err)
		}
	}()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"code" : -100`) {
		t.Errorf("旧的默认 secret 不该再通过鉴权: %s", body)
	}
}

// TestWebRTCCacheDefaultThroughMain 真实启动 MediaServer，配置文件未指定缓存数量时通过 API 读到 512。
func TestWebRTCCacheDefaultThroughMain(t *testing.T) {
	hp, sp := freePort(t), freePort(t)
	conf := writeConf(t, t.TempDir(), nil, hp, sp)
	p := startProc(t, conf, hp, sp)
	p.waitReady()
	if got := serverConfigValue(p, "rtc.maxRtpCacheSize"); got != "512" {
		t.Fatalf("默认缓存 = %q，期望 512", got)
	}
	if got := serverConfigValue(p, "rtc.maxRtpCacheMS"); got != "5000" {
		t.Fatalf("默认时长 = %q，期望 5000", got)
	}
	if result := p.api("setServerConfig", "&rtc.maxRtpCacheSize=1024"); result["code"] != float64(0) {
		t.Fatalf("通过 API 修改缓存失败：%v", result)
	}
	if got := serverConfigValue(p, "rtc.maxRtpCacheSize"); got != "1024" {
		t.Fatalf("API 修改后 = %q，期望 1024", got)
	}
}

// TestHTTPSListener sslport 不为 0 时，HTTPS 端口用默认证书提供同样的接口。
func TestHTTPSListener(t *testing.T) {
	hp, sp := freePort(t), freePort(t)
	p := startProc(t, writeConf(t, t.TempDir(), nil, hp, sp), hp, sp)
	p.waitReady()
	tr := &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}} //nolint:gosec // 测试用自签名证书
	defer tr.CloseIdleConnections()
	cli := &http.Client{Transport: tr, Timeout: 5 * time.Second}
	resp, err := cli.Get(fmt.Sprintf("https://127.0.0.1:%d/index/api/version?secret=%s", sp, p.secret()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Error(err)
		}
	}()
	if resp.StatusCode != http.StatusOK || resp.TLS == nil {
		t.Errorf("HTTPS 响应不对: status=%d tls=%v", resp.StatusCode, resp.TLS != nil)
	}
}

// TestSigtermExitsAndReportsHooks 启动时发 on_server_started，收到 SIGTERM 后以 0 退出并发 on_server_exited。
func TestSigtermExitsAndReportsHooks(t *testing.T) {
	skipOnWindows(t)
	sink := newHookSink(t)
	hp, sp := freePort(t), freePort(t)
	conf := writeConf(t, t.TempDir(), map[string]string{
		"[hook]": "enable=1\non_server_started=" + sink.srv.URL + "/index/hook/on_server_started\non_server_exited=" + sink.srv.URL + "/index/hook/on_server_exited",
	}, hp, sp)
	p := startProc(t, conf, hp, sp)
	p.waitReady()
	p.eventually("收到 on_server_started", func() bool { return sink.has("/index/hook/on_server_started") })
	if err := p.cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	if code := p.exitCode(); code != 0 {
		t.Errorf("退出码 = %d，期望 0\n%s", code, p.out.String())
	}
	if !sink.has("/index/hook/on_server_exited") {
		t.Error("退出时没有发 on_server_exited")
	}
}

// TestSighupReloadsConfig 收到 SIGHUP 后重新读取配置文件，新值通过 getServerConfig 能看到。
func TestSighupReloadsConfig(t *testing.T) {
	skipOnWindows(t)
	hp, sp := freePort(t), freePort(t)
	conf := writeConf(t, t.TempDir(), map[string]string{"[general]": "mediaServerId=before_hup"}, hp, sp)
	p := startProc(t, conf, hp, sp)
	p.waitReady()
	if got := serverConfigValue(p, "general.mediaServerId"); got != "before_hup" {
		t.Fatalf("初始 mediaServerId = %q", got)
	}
	data, err := os.ReadFile(conf)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(conf, []byte(strings.Replace(string(data), "before_hup", "after_hup", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := p.cmd.Process.Signal(syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	p.eventually("配置重新加载", func() bool { return serverConfigValue(p, "general.mediaServerId") == "after_hup" })
}

// serverConfigValue 读 getServerConfig 里某个键的当前值。
func serverConfigValue(p *proc, key string) string {
	p.t.Helper()
	data, _ := p.api("getServerConfig", "")["data"].([]any)
	if len(data) == 0 {
		return ""
	}
	m, _ := data[0].(map[string]any)
	s, _ := m[key].(string)
	return s
}

// TestRestartServerExits restartServer 回复后进程优雅退出（退出码 0），由守护进程或进程管理器负责拉起。
func TestRestartServerExits(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 的 restartServer 要写 RestartServer.cmd 再执行，不在这里验证")
	}
	hp, sp := freePort(t), freePort(t)
	p := startProc(t, writeConf(t, t.TempDir(), nil, hp, sp), hp, sp)
	p.waitReady()
	got := p.api("restartServer", "")
	if got["code"] != float64(0) {
		t.Fatalf("restartServer 返回 %v", got)
	}
	if code := p.exitCode(); code != 0 {
		t.Errorf("退出码 = %d，期望 0", code)
	}
}

// TestPortInUseExits255 HTTP 端口被占用时启动失败，退出码 255。
func TestPortInUseExits255(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := ln.Close(); err != nil {
			t.Error(err)
		}
	}()
	taken := ln.Addr().(*net.TCPAddr).Port
	p := startProc(t, writeConf(t, t.TempDir(), nil, taken, 0), taken, 0)
	if code := p.exitCode(); code != 255 {
		t.Errorf("退出码 = %d，期望 255\n%s", code, p.out.String())
	}
}

// TestCLIOutcomesThroughMain 帮助、版本、未识别选项直接退出，不会去读配置或监听端口。
func TestCLIOutcomesThroughMain(t *testing.T) {
	for _, tc := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"-h"}, 255, "--help"},
		{[]string{"-v"}, 0, "当前git hash值"},
		{[]string{"--bogus"}, 255, "未识别的选项"},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), waitLimit)
		out, err := exec.CommandContext(ctx, testBinary, tc.args...).CombinedOutput()
		cancel()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		if code != tc.code || !strings.Contains(string(out), tc.want) {
			t.Errorf("%v: 退出码 %d 输出 %q，期望 %d 且含 %q", tc.args, code, out, tc.code, tc.want)
		}
	}
}

// childPIDs 从守护进程的输出里按出现顺序取出所有工作子进程的 pid。
func childPIDs(out string) []int {
	var pids []int
	for _, l := range strings.Split(out, "\n") {
		if !strings.Contains(l, "启动子进程") {
			continue
		}
		if _, v, ok := strings.Cut(l, "pid="); ok {
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
				pids = append(pids, n)
			}
		}
	}
	return pids
}

// TestDaemonRestartsChildAndExitsOnSignal -d 模式：守护进程拉起工作子进程；子进程被杀后过一会儿重新拉起，
// 服务恢复；守护进程收到 SIGINT 后通知子进程退出并以 0 退出，端口随之释放。
func TestDaemonRestartsChildAndExitsOnSignal(t *testing.T) {
	skipOnWindows(t)
	hp, sp := freePort(t), freePort(t)
	p := startProc(t, writeConf(t, t.TempDir(), nil, hp, sp), hp, sp, "-d")
	p.waitReady()
	var first int
	p.eventually("拿到第一个子进程 pid", func() bool {
		pids := childPIDs(p.out.String())
		if len(pids) == 0 {
			return false
		}
		first = pids[0]
		return true
	})
	child, err := os.FindProcess(first)
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Kill(); err != nil {
		t.Fatal(err)
	}
	p.eventually("子进程被重新拉起", func() bool {
		pids := childPIDs(p.out.String())
		return len(pids) >= 2 && pids[1] != first && p.api2xx()
	})
	if err := p.cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	if code := p.exitCode(); code != 0 {
		t.Errorf("守护进程退出码 = %d，期望 0", code)
	}
	p.eventually("端口释放", func() bool { return !p.portOpen() })
}

// api2xx 判断服务当前能正常回应接口请求（不因连不上而失败测试）。
func (p *proc) api2xx() bool {
	url := fmt.Sprintf("http://127.0.0.1:%d/index/api/version?secret=%s", p.httpPrt, p.secretOrEmpty())
	resp, err := http.Get(url)
	if err != nil {
		return false
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			p.t.Error(err)
		}
	}()
	return resp.StatusCode == http.StatusOK
}

// portOpen 判断 HTTP 端口现在是否还能连上。
func (p *proc) portOpen() bool {
	c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(p.httpPrt)), time.Second)
	if err != nil {
		return false
	}
	return c.Close() == nil
}

// secretOrEmpty 读 secret，读不到返回空串（重启间隙里配置文件可能正在被改写）。
func (p *proc) secretOrEmpty() string {
	data, err := os.ReadFile(p.conf)
	if err != nil {
		return ""
	}
	for _, l := range strings.Split(string(data), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "secret="); ok {
			return v
		}
	}
	return ""
}

// TestCoverDataAfterGracefulStop 子进程收到 SIGINT 正常退出后，GOCOVERDIR 里除了元数据（covmeta），
// 还要有计数文件（covcounters）：计数只在进程正常退出时才写盘，被强杀的进程只留元数据、没有计数，
// 合并出来的 internal/app 覆盖率就会是 0，所以断言计数文件才能证明收尾确实走了正常退出。
func TestCoverDataAfterGracefulStop(t *testing.T) {
	skipOnWindows(t)
	coverDir := filepath.Join(t.TempDir(), "cov")
	t.Setenv("GOCOVERDIR", coverDir)
	hp, sp := freePort(t), freePort(t)
	p := startProc(t, writeConf(t, t.TempDir(), nil, hp, sp), hp, sp)
	p.waitReady()
	stopRunningProc(t, p)
	if !covmerge.HasCoverData(coverDir) {
		t.Fatal("GOCOVERDIR 里应有 covmeta 文件")
	}
	counters, err := filepath.Glob(filepath.Join(coverDir, "covcounters.*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(counters) == 0 {
		t.Fatal("SIGINT 正常退出后 GOCOVERDIR 里应有 covcounters 计数文件，没有说明进程被强杀")
	}
}

// TestKeepaliveReportsStatistics 开启 Hook 后按 alive_interval 定时发 on_server_keepalive。
func TestKeepaliveReportsStatistics(t *testing.T) {
	sink := newHookSink(t)
	hp, sp := freePort(t), freePort(t)
	conf := writeConf(t, t.TempDir(), map[string]string{
		"[hook]": "enable=1\nalive_interval=0.1\non_server_keepalive=" + sink.srv.URL + "/index/hook/on_server_keepalive",
	}, hp, sp)
	p := startProc(t, conf, hp, sp)
	p.eventually("收到 on_server_keepalive", func() bool { return sink.has("/index/hook/on_server_keepalive") })
}

// TestSSLPortInUseExits255 HTTPS 端口被占用时，已经打开的 HTTP 监听要撤销，进程以 255 退出。
func TestSSLPortInUseExits255(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := ln.Close(); err != nil {
			t.Error(err)
		}
	}()
	taken := ln.Addr().(*net.TCPAddr).Port
	hp := freePort(t)
	p := startProc(t, writeConf(t, t.TempDir(), nil, hp, taken), hp, taken)
	if code := p.exitCode(); code != 255 {
		t.Errorf("退出码 = %d，期望 255\n%s", code, p.out.String())
	}
}

// shellConf 写一份把 shell.port 指到 shellPort、HTTP 监听在 httpPort 上的配置，返回路径。
func shellConf(t *testing.T, httpPort, shellPort int) string {
	t.Helper()
	return writeConf(t, t.TempDir(), map[string]string{"[shell]": "port=" + strconv.Itoa(shellPort)}, httpPort, 0)
}

// TestShellPortInUseExits255 Shell 端口被占用时启动失败，退出码 255，和 HTTP 端口被占用一样。
func TestShellPortInUseExits255(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := ln.Close(); err != nil {
			t.Error(err)
		}
	}()
	hp := freePort(t)
	p := startProc(t, shellConf(t, hp, ln.Addr().(*net.TCPAddr).Port), hp, 0)
	if code := p.exitCode(); code != 255 {
		t.Errorf("退出码 = %d，期望 255\n%s", code, p.out.String())
	}
}

// shellBannerReady 连一次 Shell 端口，读到登录横幅的结尾「login: 」才算成功；连不上或读不到都返回 false。
func shellBannerReady(port int) bool {
	conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), time.Second)
	if err != nil {
		return false
	}
	defer conn.Close() //nolint:errcheck // 尽力清理：探测用的连接
	if err := conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		return false
	}
	buf := make([]byte, 512)
	n, err := conn.Read(buf)
	return err == nil && strings.HasSuffix(string(buf[:n]), "login: ")
}

// TestShellPortListens shell.port 设成空闲端口时进程监听它，连上就能收到登录横幅。
func TestShellPortListens(t *testing.T) {
	sp, hp := freePort(t), freePort(t)
	p := startProc(t, shellConf(t, hp, sp), hp, 0)
	p.eventually("Shell 端口给出登录横幅", func() bool { return shellBannerReady(sp) })
}

// TestDaemonFirstStartFailureStopsParent -d 模式下第一次启动就失败（端口被占），工作子进程通知守护进程一起退出，
// 守护进程以 0 退出，而不是无限重试。
func TestDaemonFirstStartFailureStopsParent(t *testing.T) {
	skipOnWindows(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := ln.Close(); err != nil {
			t.Error(err)
		}
	}()
	taken := ln.Addr().(*net.TCPAddr).Port
	p := startProc(t, writeConf(t, t.TempDir(), nil, taken, 0), taken, 0, "-d")
	if code := p.exitCode(); code != 0 {
		t.Errorf("守护进程退出码 = %d，期望 0\n%s", code, p.out.String())
	}
}
