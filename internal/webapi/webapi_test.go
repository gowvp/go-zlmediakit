package webapi

import (
	"bufio"
	"encoding/json"
	"fmt"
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

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/httpx"
	"github.com/gowvp/go-zlmediakit/internal/loadgroup"
)

const (
	testSecret = "s3cret-for-test"
	waitLimit  = 5 * time.Second
)

// testEnv 是一个进程内的接口服务和它的配置、临时目录。
type testEnv struct {
	base       string
	cfg        *config.Config
	dir        string
	configPath string
}

// startAPI 起一个带 webapi 的 HTTP 服务；ini 是额外追加的配置文本，tweak 可以改选项。
func startAPI(t *testing.T, ini string, tweak func(*Options)) *testEnv {
	t.Helper()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.ini")
	text := "[api]\nsecret=" + testSecret + "\n" + ini
	if err := os.WriteFile(cfgPath, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.New()
	if _, err := cfg.Load(cfgPath); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	hs := httpx.New(cfg)
	opts := Options{Config: cfg, ConfigPath: cfgPath, ExePath: filepath.Join(dir, "MediaServer"), ExeDir: dir}
	if tweak != nil {
		tweak(&opts)
	}
	if _, err := New(hs, opts); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- hs.Serve(ln) }()
	t.Cleanup(func() {
		if err := hs.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
		if err := <-done; err != nil {
			t.Errorf("Serve: %v", err)
		}
	})
	return &testEnv{base: "http://" + ln.Addr().String(), cfg: cfg, dir: dir, configPath: cfgPath}
}

// do 发一个 GET 并返回响应和响应体。
func (e *testEnv) do(t *testing.T, target string, headers ...string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, e.base+target, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := (&http.Client{Timeout: waitLimit}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close() //nolint:errcheck // 尽力清理：测试读完就丢
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(b)
}

// status 发一个 GET 只返回状态码。
func (e *testEnv) status(t *testing.T, target string) int {
	t.Helper()
	resp, body := e.do(t, target)
	t.Logf("%s -> %d，%d 字节", target, resp.StatusCode, len(body))
	return resp.StatusCode
}

// apiJSON 带上 secret 调接口，把响应体解析成 map。
func (e *testEnv) apiJSON(t *testing.T, target string) map[string]any {
	t.Helper()
	sep := "?"
	if strings.Contains(target, "?") {
		sep = "&"
	}
	_, body := e.do(t, target+sep+"secret="+testSecret)
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatalf("响应不是 JSON: %v\n%s", err, body)
	}
	return m
}

// TestRoutesAndPlaceholders 74 个官方路径全部登记（含 /index/），没实现的回 -1 占位，路径不区分大小写。
func TestRoutesAndPlaceholders(t *testing.T) {
	e := startAPI(t, "", nil)
	list := e.apiJSON(t, "/index/api/getApiList")["data"].([]any)
	if len(list) != len(officialPaths) || len(officialPaths) != 74 {
		t.Fatalf("路径个数 %d，期望 74", len(list))
	}
	m := e.apiJSON(t, "/INDEX/API/GETSNAP")
	if m["code"] != float64(-1) || m["msg"] != notImplementedPrefix+"/index/api/getSnap" {
		t.Errorf("占位响应不对: %v", m)
	}
	if code := e.status(t, "/index/api/noSuchApi"); code != http.StatusNotFound {
		t.Errorf("未登记的路径应交给后面的阶段: %d", code)
	}
}

// TestRequiredAndAuth 缺参数回 -300；secret 缺失回 -100 并带 cookie 字段；IP 不在白名单回 -100。
func TestRequiredAndAuth(t *testing.T) {
	e := startAPI(t, "", nil)
	m := e.apiJSON(t, "/index/api/downloadFile")
	if m["code"] != float64(-300) || m["msg"] != `Required parameter missed: "file_path"` {
		t.Errorf("缺参数: %v", m)
	}
	_, body := e.do(t, "/index/api/version")
	if !strings.Contains(body, `"code" : -100`) || !strings.Contains(body, `"cookie"`) {
		t.Errorf("无 secret: %s", body)
	}
	e2 := startAPI(t, "[http]\nallow_ip_range=10.0.0.1-10.0.0.9\n", nil)
	if m := e2.apiJSON(t, "/index/api/version"); m["code"] != float64(-100) || m["msg"] != msgIPNotAllowed {
		t.Errorf("IP 不在白名单: %v", m)
	}
}

// TestLoginLogoutFlow 完整登录流程：拿登录前 Cookie、算摘要登录、凭登录后 Cookie 免 secret 调接口、退出后失效。
func TestLoginLogoutFlow(t *testing.T) {
	e := startAPI(t, "", nil)
	resp, body := e.do(t, "/index/api/logout")
	var out map[string]any
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	if out["msg"] != msgNotLogined || len(resp.Cookies()) != 1 {
		t.Fatalf("未登录时退出: %s", body)
	}
	unlogin := out["cookie"].(string)
	cookieHeader := "ZLM_UNLOGIN=" + unlogin

	_, body = e.do(t, "/index/api/login?digest=bad", "Cookie", cookieHeader)
	if !strings.Contains(body, msgDigestMismatch) {
		t.Fatalf("摘要错误: %s", body)
	}
	digest := loginDigest(testSecret, unlogin)
	resp, body = e.do(t, "/index/api/login?digest="+digest, "Cookie", cookieHeader)
	if !strings.Contains(body, `"code" : 0`) || len(resp.Cookies()) != 2 || resp.Cookies()[0].Name != "ZLM_LOGINED" {
		t.Fatalf("登录: %s %v", body, resp.Header["Set-Cookie"])
	}
	logined := "ZLM_LOGINED=" + resp.Cookies()[0].Value
	if _, body = e.do(t, "/index/api/version", "Cookie", logined); !strings.Contains(body, `"code" : 0`) {
		t.Fatalf("登录后免 secret: %s", body)
	}
	if _, body = e.do(t, "/index/api/logout", "Cookie", logined); strings.Contains(body, msgNotLogined) {
		t.Fatalf("已登录的退出: %s", body)
	}
	if _, body = e.do(t, "/index/api/version", "Cookie", logined); !strings.Contains(body, `"code" : -100`) {
		t.Fatalf("退出后应失效: %s", body)
	}
}

// TestServerConfig getServerConfig 不含密钥；setServerConfig 只改已有且没被保护的键，并写回文件。
func TestServerConfig(t *testing.T) {
	e := startAPI(t, "[api]\ndownloadRoot=/original\n", nil)
	data := e.apiJSON(t, "/index/api/getServerConfig")["data"].([]any)[0].(map[string]any)
	if _, has := data["api.secret"]; has || data["api.downloadRoot"] != "/original" {
		t.Errorf("getServerConfig: secret=%v root=%v", data["api.secret"], data["api.downloadRoot"])
	}
	m := e.apiJSON(t, "/index/api/setServerConfig?general.flowThreshold=77&api.downloadRoot=/etc&no.such.key=1&ffmpeg.bin=x")
	if m["changed"] != float64(1) {
		t.Fatalf("changed: %v", m)
	}
	snap := e.cfg.Snapshot()
	if snap.Get("general.flowThreshold") != "77" || snap.Get("api.downloadRoot") != "/original" || snap.Has("no.such.key") {
		t.Errorf("修改结果不对: %v", snap.Get("general.flowThreshold"))
	}
	if raw, err := os.ReadFile(e.configPath); err != nil || !strings.Contains(string(raw), "flowThreshold=77") {
		t.Errorf("没写回配置文件: %v %s", err, raw)
	}
	if m := e.apiJSON(t, "/index/api/setServerConfig?general.flowThreshold=77"); m["changed"] != float64(0) {
		t.Errorf("值没变不应计数: %v", m)
	}
}

// TestRestartServer 响应后约一秒调用 Restart；没配 Restart 时只回响应。
func TestRestartServer(t *testing.T) {
	called := make(chan struct{}, 1)
	e := startAPI(t, "", func(o *Options) { o.Restart = func() { called <- struct{}{} } })
	if m := e.apiJSON(t, "/index/api/restartServer"); m["msg"] != msgRestartUnix {
		t.Fatalf("msg: %v", m)
	}
	select {
	case <-called:
	case <-time.After(waitLimit):
		t.Fatal("没有调用 Restart")
	}
	if m := startAPI(t, "", nil).apiJSON(t, "/index/api/restartServer"); m["code"] != float64(0) {
		t.Errorf("没配 Restart: %v", m)
	}
}

// TestThreadsLoadEmpty 没有负载统计池时不输出 data。
func TestThreadsLoadEmpty(t *testing.T) {
	e := startAPI(t, "", nil)
	if m := e.apiJSON(t, "/index/api/getThreadsLoad"); m["code"] != float64(0) || m["data"] != nil {
		t.Errorf("%v", m)
	}
}

// writeFile 在目录里写一个文件并返回路径。
func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return filepath.ToSlash(p)
}

// firstStatusLine 发原始请求并只读响应状态行，用来核对 keep-alive 响应上的 reason 文案。
func firstStatusLine(t *testing.T, base, raw string) string {
	t.Helper()
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }() // 尽力清理：测试连接
	if err := conn.SetDeadline(time.Now().Add(waitLimit)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, raw); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimRight(line, "\r\n")
}

// TestDownloadFile416KeepAliveStatusReason 保持连接的 416 由标准库写状态行，reason 是 Requested 而不是官方版的 Range Not Satisfiable（已登记偏差）。
func TestDownloadFile416KeepAliveStatusReason(t *testing.T) {
	root := t.TempDir()
	e := startAPI(t, "[api]\ndownloadRoot="+filepath.ToSlash(root)+"\n", nil)
	file := writeFile(t, root, "a.txt", "0123456789")
	q := "/index/api/downloadFile?secret=" + testSecret + "&file_path=" + url.QueryEscape(file)
	raw := "GET " + q + " HTTP/1.1\r\nHost: x\r\nRange: bytes=20-30\r\n\r\n"
	line := firstStatusLine(t, e.base, raw)
	if line != "HTTP/1.1 416 Requested Range Not Satisfiable" {
		t.Errorf("状态行 = %q", line)
	}
}

// TestDownloadFile 下载根目录里的文件：完整、Range、416、404、save_name 消毒。
func TestDownloadFile(t *testing.T) {
	root := t.TempDir()
	e := startAPI(t, "[api]\ndownloadRoot="+filepath.ToSlash(root)+"\n", nil)
	file := writeFile(t, root, "a.txt", "0123456789")
	q := "/index/api/downloadFile?secret=" + testSecret + "&file_path=" + url.QueryEscape(file)

	resp, body := e.do(t, q+"&save_name="+url.QueryEscape("x\"y\r\nz"))
	if resp.StatusCode != 200 || body != "0123456789" || resp.Header.Get("Content-Type") != "text/plain; charset=utf-8" {
		t.Fatalf("完整下载: %d %q %v", resp.StatusCode, body, resp.Header)
	}
	if got := resp.Header.Get("Content-Disposition"); got != `attachment;filename="x\"yz"` {
		t.Errorf("Content-Disposition = %q", got)
	}
	resp, body = e.do(t, q, "Range", "bytes=2-4")
	if resp.StatusCode != 206 || body != "234" || resp.Header.Get("Content-Range") != "bytes 2-4/10" {
		t.Errorf("Range: %d %q %v", resp.StatusCode, body, resp.Header)
	}
	resp, body = e.do(t, q, "Range", "bytes=20-30")
	t.Logf("416 响应体 %d 字节", len(body))
	if resp.StatusCode != 416 || resp.Header.Get("Content-Range") != "bytes */10" {
		t.Errorf("416: %d %v", resp.StatusCode, resp.Header)
	}
	missing := "/index/api/downloadFile?secret=" + testSecret + "&file_path=" + url.QueryEscape(filepath.ToSlash(root)+"/none.txt")
	if resp, body = e.do(t, missing); resp.StatusCode != 404 || !strings.Contains(body, "404 Not Found") {
		t.Errorf("404: %d %q", resp.StatusCode, body)
	}
}

// TestDownloadFileAccess secret 不对时按默认的访问监听者处理：IP 允许就放行，开了 on_http_access 回 401。
func TestDownloadFileAccess(t *testing.T) {
	root := t.TempDir()
	file := writeFile(t, root, "a.txt", "abc")
	rootIni := "[api]\ndownloadRoot=" + filepath.ToSlash(root) + "\n"
	target := "/index/api/downloadFile?secret=wrong&file_path=" + url.QueryEscape(file)

	if resp, body := startAPI(t, rootIni, nil).do(t, target); resp.StatusCode != 200 || body != "abc" {
		t.Errorf("默认监听者应放行: %d %q", resp.StatusCode, body)
	}
	hook := rootIni + "[hook]\nenable=1\non_http_access=http://127.0.0.1:1/x\n"
	if resp, body := startAPI(t, hook, nil).do(t, target); resp.StatusCode != 401 || body != msgNoAccessEvent {
		t.Errorf("开了 Hook: %d %q", resp.StatusCode, body)
	}
	deny := rootIni + "[http]\nallow_ip_range=10.0.0.1\n"
	if resp, body := startAPI(t, deny, nil).do(t, target); resp.StatusCode != 401 || body != msgIPNotAllowed {
		t.Errorf("IP 不允许: %d %q", resp.StatusCode, body)
	}
}

// TestDownloadFileHook secret 不对且开了 on_http_access 时回调 Hook：放行就下载，拒绝就回 401 加原因，Hook 请求体里带路径和文件。
func TestDownloadFileHook(t *testing.T) {
	root := t.TempDir()
	file := writeFile(t, root, "a.txt", "abc")
	reply := `{"code":0,"err":""}`
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil || json.Unmarshal(b, &got) != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if _, err := io.WriteString(w, reply); err != nil {
			t.Errorf("写 Hook 响应: %v", err)
		}
	}))
	defer srv.Close()
	ini := "[api]\ndownloadRoot=" + filepath.ToSlash(root) + "\n[hook]\nenable=1\non_http_access=" + srv.URL + "/h\nretry=0\n"
	e := startAPI(t, ini, func(o *Options) { o.Hooks = hook.New(o.Config, nil) })
	target := "/index/api/downloadFile?secret=wrong&file_path=" + url.QueryEscape(file)
	if resp, body := e.do(t, target); resp.StatusCode != 200 || body != "abc" {
		t.Errorf("Hook 放行: %d %q", resp.StatusCode, body)
	}
	if got["path"] != "/index/api/downloadFile" || got["file_path"] != file || got["is_dir"] != false || got["params"] == "" {
		t.Errorf("Hook 请求体: %v", got)
	}
	reply = `{"code":0,"err":"no way"}`
	if resp, body := e.do(t, target); resp.StatusCode != 401 || body != "no way" {
		t.Errorf("Hook 拒绝: %d %q", resp.StatusCode, body)
	}
}

// TestAuthIgnoresForwardedHeader 接口的 IP 校验按连接地址判断，不看 http.forwarded_ip_header：
// 范围外的连接带范围内的转发头照样被拦，范围内的连接带范围外的转发头照样放行
// （官方版的接口在下一轮事件循环里才执行，此时请求头已被清掉）。
func TestAuthIgnoresForwardedHeader(t *testing.T) {
	denied := startAPI(t, "[http]\nallow_ip_range=10.0.0.1-10.0.0.9\nforwarded_ip_header=X-Real-IP\n", nil)
	if _, body := denied.do(t, "/index/api/version?secret="+testSecret, "X-Real-IP", "10.0.0.5"); !strings.Contains(body, msgIPNotAllowed) {
		t.Errorf("转发头不该放开范围外的连接: %s", body)
	}
	allowed := startAPI(t, "[http]\nallow_ip_range=127.0.0.1\nforwarded_ip_header=X-Real-IP\n", nil)
	for _, v := range []string{"8.8.8.8", "abc", "::1"} {
		if _, body := allowed.do(t, "/index/api/version?secret="+testSecret, "X-Real-IP", v); !strings.Contains(body, `"code" : 0`) {
			t.Errorf("转发头 %q 不该拦住范围内的连接: %s", v, body)
		}
	}
}

// TestDownloadFileForwarded downloadFile 的文件访问判断同样按连接地址：默认监听者按连接地址查白名单，
// 回调 on_http_access 的请求体里 ip 也是连接地址，都不受转发头影响。
func TestDownloadFileForwarded(t *testing.T) {
	root := t.TempDir()
	file := writeFile(t, root, "a.txt", "abc")
	target := "/index/api/downloadFile?secret=wrong&file_path=" + url.QueryEscape(file)
	rootIni := "[api]\ndownloadRoot=" + filepath.ToSlash(root) + "\n"

	deny := rootIni + "[http]\nallow_ip_range=10.0.0.1\nforwarded_ip_header=X-Real-IP\n"
	if resp, body := startAPI(t, deny, nil).do(t, target, "X-Real-IP", "10.0.0.1"); resp.StatusCode != 401 || body != msgIPNotAllowed {
		t.Errorf("转发头不该放开范围外的连接: %d %q", resp.StatusCode, body)
	}

	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil || json.Unmarshal(b, &got) != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if _, err := io.WriteString(w, `{"code":0,"err":""}`); err != nil {
			t.Errorf("写 Hook 响应: %v", err)
		}
	}))
	defer srv.Close()
	ini := rootIni + "[http]\nforwarded_ip_header=X-Real-IP\n[hook]\nenable=1\non_http_access=" + srv.URL + "/h\nretry=0\n"
	e := startAPI(t, ini, func(o *Options) { o.Hooks = hook.New(o.Config, nil) })
	if resp, body := e.do(t, target, "X-Real-IP", "9.9.9.9"); resp.StatusCode != 200 || body != "abc" {
		t.Fatalf("Hook 放行: %d %q", resp.StatusCode, body)
	}
	if got["ip"] != "127.0.0.1" {
		t.Errorf("Hook 请求体里的 ip 应该是连接地址 127.0.0.1，实际 %v", got["ip"])
	}
}

// TestDownloadBin 下载可执行文件本身。
func TestDownloadBin(t *testing.T) {
	e := startAPI(t, "", nil)
	writeFile(t, e.dir, "MediaServer", "BIN")
	if resp, body := e.do(t, "/index/api/downloadBin?secret="+testSecret); resp.StatusCode != 200 || body != "BIN" {
		t.Errorf("downloadBin: %d %q", resp.StatusCode, body)
	}
}

// TestDownloadRoots 相对根目录按可执行文件目录展开，统一以斜杠结尾，空项被忽略。
func TestDownloadRoots(t *testing.T) {
	got := downloadRoots("./www;/abs/dir/;;rel", "/opt/zlm")
	want := []string{"/opt/zlm/www/", "/abs/dir/", "rel/"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("downloadRoots = %v，期望 %v", got, want)
	}
}

// TestParseRange 按官方版的奇怪规则解析：后缀写法当成 0 到 N，终点为 0 表示到末尾，越界截断。
func TestParseRange(t *testing.T) {
	cases := []struct {
		header     string
		start, end int64
		ok         bool
	}{
		{"bytes=2-4", 2, 4, true},
		{"bytes=2-", 2, 9, true},
		{"bytes=-5", 0, 5, true},
		{"bytes=5-100", 5, 9, true},
		{"bytes=10-", 0, 0, false},
		{"bytes=5-3", 0, 0, false},
		{"junk", 0, 9, true},
	}
	for _, c := range cases {
		s, e, ok := parseRange(c.header, 10)
		if ok != c.ok || (ok && (s != c.start || e != c.end)) {
			t.Errorf("parseRange(%q) = %d,%d,%v，期望 %d,%d,%v", c.header, s, e, ok, c.start, c.end, c.ok)
		}
	}
}

// TestRestartScript Windows 重启脚本内容固定。
func TestRestartScript(t *testing.T) {
	want := "@echo off\ntaskkill /f /im MediaServer.exe\nstart \"\" \"C:/zlm/MediaServer.exe\"\ndel %0"
	if got := restartScript("C:/zlm/MediaServer.exe"); got != want {
		t.Errorf("restartScript = %q", got)
	}
}

// TestNewRequiresConfig 没有配置中心时创建失败。
func TestNewRequiresConfig(t *testing.T) {
	if _, err := New(nil, Options{}); err == nil {
		t.Error("缺 Config 应报错")
	}
}

// post 发一个带请求体的 POST 并返回响应体。
func (e *testEnv) post(t *testing.T, target, contentType, body string) string {
	t.Helper()
	resp, err := (&http.Client{Timeout: waitLimit}).Post(e.base+target, contentType, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close() //nolint:errcheck // 尽力清理：测试读完就丢
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestBodyArgs 表单和 JSON 请求体里的参数都能用；JSON 里遇到数组就停止解析，前面的保留；URL 参数覆盖请求体。
func TestBodyArgs(t *testing.T) {
	e := startAPI(t, "", nil)
	form := "secret=" + testSecret + "&general.flowThreshold=11"
	if b := e.post(t, "/index/api/setServerConfig", "application/x-www-form-urlencoded", form); !strings.Contains(b, `"changed" : 1`) {
		t.Errorf("表单: %s", b)
	}
	js := `{"secret":"` + testSecret + `","general.flowThreshold":12,"z":[1]}`
	if b := e.post(t, "/index/api/setServerConfig", "application/json", js); !strings.Contains(b, `"changed" : 1`) {
		t.Errorf("JSON: %s", b)
	}
	if got := e.cfg.Snapshot().Get("general.flowThreshold"); got != "12" {
		t.Errorf("flowThreshold = %q", got)
	}
	if b := e.post(t, "/index/api/version?secret=wrong", "application/json", `{"secret":"`+testSecret+`"}`); !strings.Contains(b, `-100`) {
		t.Errorf("URL 参数应覆盖请求体: %s", b)
	}
	if b := e.post(t, "/index/api/version", "application/json", `{"secret":`); !strings.Contains(b, `-100`) {
		t.Errorf("坏 JSON: %s", b)
	}
}

// TestLoadAndStatistic 传入负载池和计数注册表时，getThreadsLoad、getWorkThreadsLoad、getStatistic 输出对应内容。
func TestLoadAndStatistic(t *testing.T) {
	e := startAPI(t, "", func(o *Options) {
		o.EventPool = loadgroup.NewPool(2, "event poller ")
		o.WorkPool = loadgroup.NewPool(3, "work poller ")
	})
	if d := e.apiJSON(t, "/index/api/getThreadsLoad")["data"].([]any); len(d) != 2 || d[1].(map[string]any)["name"] != "event poller 1" {
		t.Errorf("event: %v", d)
	}
	if d := e.apiJSON(t, "/index/api/getWorkThreadsLoad")["data"].([]any); len(d) != 3 {
		t.Errorf("work: %v", d)
	}
	if d := e.apiJSON(t, "/index/api/getStatistic")["data"].(map[string]any); len(d) != 16 {
		t.Errorf("statistic 应有 16 项: %v", d)
	}
}

// TestFillExePaths 没给可执行文件路径时取当前进程的，目录取它所在目录。
func TestFillExePaths(t *testing.T) {
	var o Options
	if err := fillExePaths(&o); err != nil || o.ExePath == "" || o.ExeDir != filepath.ToSlash(filepath.Dir(o.ExePath)) {
		t.Errorf("fillExePaths: %+v %v", o, err)
	}
}
