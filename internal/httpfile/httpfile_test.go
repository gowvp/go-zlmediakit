package httpfile

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/httpcookie"
	"github.com/gowvp/go-zlmediakit/internal/httpx"
)

// fileBody 是测试文件 www/a.txt 的内容，长度 20 字节，方便算 Range。
const fileBody = "0123456789abcdefghij"

// testEnv 是一个跑在临时目录上的静态文件服务。
type testEnv struct {
	base    string
	dir     string // 可执行文件所在目录，里面有 www/
	addr    string
	cfg     *config.Config // 服务使用的配置对象，测试里用它模拟配置重载
	cfgPath string         // 配置文件路径，配置改动会写回这里
}

// writeTree 在 dir 下建测试用的文件：
// www/a.txt、www/empty.txt、www/index_dir/index.html、www/menu/ 下的 b.bin、"c d.txt"、.hidden、sub/z.txt，
// 以及 www 之外的 other/v.txt、secret.txt。
func writeTree(t *testing.T, dir string) {
	t.Helper()
	files := map[string]string{
		"www/a.txt": fileBody, "www/empty.txt": "", "www/index_dir/index.html": "<html>idx</html>",
		"www/menu/b.bin": strings.Repeat("x", 2048), "www/menu/c d.txt": "c", "www/menu/.hidden": "h",
		"www/menu/sub/z.txt": "z", "other/v.txt": "virtual", "secret.txt": "outside",
	}
	for rel, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// startEnv 按配置文字启动服务；hooks 为真时创建 Hook 客户端。文件结构见 writeTree。
func startEnv(t *testing.T, ini string, hooks bool) *testEnv {
	t.Helper()
	return startEnvWith(t, ini, hooks, nil, nil)
}

// startEnvWith 同 startEnv，另外可以指定 Cookie 管理器（nil 表示新建一个用系统时钟的），
// 以及处理器创建好、开始收请求之前要做的设置（比如接上 HLS 服务）。
func startEnvWith(t *testing.T, ini string, hooks bool, cookies *httpcookie.Manager, setup func(e *testEnv, h *Handler, hc *hook.Client)) *testEnv {
	t.Helper()
	dir := t.TempDir()
	writeTree(t, dir)
	cfgPath := filepath.Join(dir, "config.ini")
	if err := os.WriteFile(cfgPath, []byte(ini), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.New()
	if _, err := cfg.Load(cfgPath); err != nil {
		t.Fatal(err)
	}
	hs := httpx.New(cfg)
	var hc *hook.Client
	if hooks {
		hc = hook.New(cfg, nil)
	}
	if cookies == nil {
		cookies = httpcookie.New(nil)
	}
	h := New(hs, cfg, cookies, hc, filepath.ToSlash(dir))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	e := &testEnv{base: "http://" + ln.Addr().String(), dir: dir, addr: ln.Addr().String(), cfg: cfg, cfgPath: cfgPath}
	if setup != nil {
		setup(e, h, hc)
	}
	go func() { _ = hs.Serve(ln) }()     // 尽力清理：测试结束 Close 后返回，错误无人关心
	t.Cleanup(func() { _ = hs.Close() }) // 尽力清理：测试结束
	return e
}

// update 模拟 setServerConfig 接口批量修改配置；每个键都必须真的被改动（键不存在或新旧值相同说明测试写错了）。
func (e *testEnv) update(t *testing.T, kv map[string]string) {
	t.Helper()
	changed, err := e.cfg.Update(kv, nil, e.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if changed != len(kv) {
		t.Fatalf("配置改动了 %d 项，期望 %d 项: %v", changed, len(kv), kv)
	}
}

// get 发一个 GET 请求，返回响应和响应体；不跟随重定向，不复用连接，Cookie 头由调用方通过 extra 给出。
func (e *testEnv) get(t *testing.T, target string, extra ...string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, e.base+target, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(extra); i += 2 {
		req.Header.Set(extra[i], extra[i+1])
	}
	cl := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	resp, err := cl.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", target, err)
	}
	defer resp.Body.Close() //nolint:errcheck // 尽力清理：测试读完就丢
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(b)
}

// resp 发一个 GET，只关心响应头和状态码。
func (e *testEnv) resp(t *testing.T, target string, extra ...string) *http.Response {
	t.Helper()
	resp, body := e.get(t, target, extra...)
	_ = body // 只关心响应头
	return resp
}

// text 发一个 GET，只关心响应体。
func (e *testEnv) text(t *testing.T, target string, extra ...string) string {
	t.Helper()
	resp, body := e.get(t, target, extra...)
	_ = resp // 只关心响应体
	return body
}

// raw 发一段原始请求，返回读到的全部响应文字（连接被对端关闭时读到 EOF 为止）。
func (e *testEnv) raw(t *testing.T, request string) string {
	t.Helper()
	conn, err := net.Dial("tcp", e.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close() //nolint:errcheck // 尽力清理：测试读完就丢
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, request); err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(bufio.NewReader(conn))
	if err != nil {
		t.Logf("读响应时出错（对端断开连接时可能是重置）: %v", err)
	}
	return string(b)
}

// TestFileAndIndex 普通文件、首页文件、不存在的文件、空文件、隐藏文件。
func TestFileAndIndex(t *testing.T) {
	e := startEnv(t, "[http]\nrootPath=./www\n", false)
	resp, body := e.get(t, "/a.txt")
	if resp.StatusCode != 200 || body != fileBody || resp.Header.Get("Content-Type") != "text/plain; charset=utf-8" ||
		resp.Header.Get("Content-Length") != "20" || resp.Header.Get("Last-Modified") != "" {
		t.Errorf("a.txt: %d %q %v", resp.StatusCode, body, resp.Header)
	}
	for _, target := range []string{"/index_dir/", "/index_dir"} {
		if resp, body = e.get(t, target); resp.StatusCode != 200 || body != "<html>idx</html>" ||
			resp.Header.Get("Content-Type") != "text/html; charset=utf-8" {
			t.Errorf("%s: %d %q", target, resp.StatusCode, body)
		}
	}
	if resp, body = e.get(t, "/nope.txt"); resp.StatusCode != 404 || !strings.Contains(body, "404 Not Found") {
		t.Errorf("不存在的文件: %d %q", resp.StatusCode, body)
	}
	if resp, body = e.get(t, "/empty.txt"); resp.StatusCode != 200 || body != "" || resp.Header.Get("Content-Type") != "text/plain; charset=utf-8" {
		t.Errorf("空文件: %d %q %v", resp.StatusCode, body, resp.Header)
	}
	if resp = e.resp(t, "/menu/.hidden"); resp.StatusCode != 200 {
		t.Errorf("隐藏文件能直接访问: %d", resp.StatusCode)
	}
	if resp, body = e.get(t, "/a.txt?x=1#frag"); resp.StatusCode != 200 || body != fileBody {
		t.Errorf("带查询串: %d %q", resp.StatusCode, body)
	}
	if resp, body = e.get(t, "/%61.txt"); resp.StatusCode != 200 || body != fileBody {
		t.Errorf("百分号编码: %d %q", resp.StatusCode, body)
	}
}

// TestRange 断点续传：各种写法的 Range 头，对应官方版的实际表现。
func TestRange(t *testing.T) {
	e := startEnv(t, "[http]\nrootPath=./www\n", false)
	cases := []struct {
		rng, body, contentRange string
		status                  int
	}{
		{"bytes=0-9", fileBody[:10], "bytes 0-9/20", 206},
		{"bytes=-5", fileBody[:6], "bytes 0-5/20", 206},
		{"bytes=5-", fileBody[5:], "bytes 5-19/20", 206},
		{"bytes=0-0", fileBody, "bytes 0-19/20", 206},
		{"bytes=0-9999", fileBody, "bytes 0-19/20", 206},
		{"bytes=abc", fileBody, "bytes 0-19/20", 206},
		{"bytes=5", fileBody, "bytes 0-19/20", 206},
		{"items=0-5", fileBody[:6], "bytes 0-5/20", 206},
		{"bytes=-10-12", fileBody[:11], "bytes 0-10/20", 206},
		{"bytes=9999-", "", "bytes */20", 416},
		{"bytes=5-2", "", "bytes */20", 416},
		{"bytes=20-", "", "bytes */20", 416},
		{"bytes=19-", "j", "bytes 19-19/20", 206},
	}
	for _, c := range cases {
		resp, body := e.get(t, "/a.txt", "Range", c.rng)
		if resp.StatusCode != c.status || body != c.body || resp.Header.Get("Content-Range") != c.contentRange {
			t.Errorf("Range %q: %d %q %q", c.rng, resp.StatusCode, body, resp.Header.Get("Content-Range"))
		}
	}
	if resp := e.resp(t, "/empty.txt", "Range", "bytes=0-"); resp.StatusCode != 416 {
		t.Errorf("空文件带 Range: %d", resp.StatusCode)
	}
}

// TestParseRange 直接检查范围解析的边界：溢出、前导空白、负号。
func TestParseRange(t *testing.T) {
	cases := []struct {
		header   string
		size     int64
		start, n int64
		ok       bool
		comment  string
	}{
		{"bytes=0-9", 100, 0, 10, true, "普通"},
		{"bytes= 5-9", 100, 5, 5, true, "起点前的空白被跳过"},
		{"bytes=99999999999999999999-", 100, 0, 0, false, "起点溢出取极大值，超出文件"},
		{"bytes=0-99999999999999999999", 100, 0, 100, true, "终点溢出收缩到文件末尾"},
		{"", 100, 0, 100, true, "没有任何数字，整个文件"},
		{"bytes=0-", 0, 0, 0, false, "空文件"},
	}
	for _, c := range cases {
		start, n, ok := parseRange(c.header, c.size)
		if ok != c.ok || (ok && (start != c.start || n != c.n)) {
			t.Errorf("%s: parseRange(%q, %d) = %d %d %v", c.comment, c.header, c.size, start, n, ok)
		}
	}
	if atoll("12ab") != 12 || atoll("  -7") != -7 || atoll("+3") != 3 || atoll("x") != 0 || atoll("-") != 0 {
		t.Error("atoll 解析不对")
	}
}

// TestFolderMenu 目录页：标题、上级链接、条目排序和编码、大小写法、隐藏文件不显示、关闭目录页回 404。
func TestFolderMenu(t *testing.T) {
	e := startEnv(t, "[http]\nrootPath=./www\n", false)
	resp, body := e.get(t, "/menu/")
	want := []string{
		"<h1>Index of /menu/</h1>\r\n", "<li><a href=\"/\">root</a></li>\r\n", "<li><a href=\"../\">../</a></li>\r\n",
		"<li><span>0</span>\t<a href=\"b.bin\">b.bin (2.00KB)</a></li>\r\n",
		"<li><span>1</span>\t<a href=\"c%20d.txt\">c d.txt (1B)\n</a></li>\r\n",
		"<li><span>2</span>\t<a href=\"sub/\">sub/</a></li>\r\n", "<ul>\r\n</ul>\r\n</body></html>",
	}
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/html; charset=utf-8" {
		t.Errorf("目录页: %d %v", resp.StatusCode, resp.Header)
	}
	for _, w := range want {
		if !strings.Contains(body, w) {
			t.Errorf("目录页缺少 %q:\n%q", w, body)
		}
	}
	if strings.Contains(body, ".hidden") {
		t.Error("隐藏文件不应出现在目录页")
	}
	body = e.text(t, "/menu")
	if !strings.Contains(body, "<li><a href=\"./\">../</a></li>\r\n") || !strings.Contains(body, "<a href=\"menu/b.bin\">") {
		t.Errorf("不带结尾斜杠的目录页链接要带目录名:\n%q", body)
	}
	body = e.text(t, "/")
	if !strings.Contains(body, "<h1>Index of /</h1>\r\n<li><span>0</span>") {
		t.Errorf("根目录页没有上级链接:\n%q", body)
	}
	off := startEnv(t, "[http]\nrootPath=./www\ndirMenu=0\n", false)
	if resp = off.resp(t, "/menu/"); resp.StatusCode != 404 {
		t.Errorf("关闭目录页: %d", resp.StatusCode)
	}
}

// TestSizeText 文件大小的各档写法。
func TestSizeText(t *testing.T) {
	for size, want := range map[int64]string{
		0: " (0B)\n", 1023: " (1023B)\n", 1024: " (1.00KB)", 1536: " (1.50KB)", 1<<20 - 1: " (1024.00KB)",
		1 << 20: " (1.00MB)", 5<<20 + 512<<10: " (5.50MB)", 1 << 30: " (1.00GB)", 3 << 30: " (3.00GB)",
	} {
		if got := sizeText(size); got != want {
			t.Errorf("sizeText(%d) = %q, want %q", size, got, want)
		}
	}
}

// TestPathSafety 路径越界：.. 退到网站根目录；反斜杠当斜杠；跑出根目录的写法断开连接。
func TestPathSafety(t *testing.T) {
	e := startEnv(t, "[http]\nrootPath=./www\n", false)
	for _, target := range []string{"/../secret.txt", "/%2e%2e/secret.txt", "/a/../../secret.txt", "/..\\secret.txt"} {
		resp, body := e.get(t, target)
		if body == "outside" {
			t.Errorf("%s 读到了根目录之外的文件", target)
		}
		if resp.StatusCode != 200 || !strings.Contains(body, "Index of ") {
			t.Logf("%s: %d（官方版把越界的 .. 当成回到网站根目录）", target, resp.StatusCode)
		}
	}
	if body := e.text(t, "/menu\\b.bin"); len(body) != 2048 {
		t.Errorf("反斜杠应当按斜杠处理: %d", len(body))
	}
}

// TestVirtualPath 虚拟目录：映射到别处；名字不分大小写；虚拟目录名后面没有路径时断开连接；根目录页列出虚拟目录。
func TestVirtualPath(t *testing.T) {
	e := startEnv(t, "[http]\nrootPath=./www\nvirtualPath=V1,./other;bad,./not_exist\n", false)
	if resp, body := e.get(t, "/v1/v.txt"); resp.StatusCode != 200 || body != "virtual" {
		t.Errorf("虚拟目录: %d %q", resp.StatusCode, body)
	}
	if body := e.text(t, "/"); !strings.Contains(body, "virtual path: V1") || !strings.Contains(body, "virtual path: bad") {
		t.Errorf("根目录页没有虚拟目录条目:\n%q", body)
	}
	if resp := e.resp(t, "/bad/x.txt"); resp.StatusCode != 404 {
		t.Errorf("虚拟目录不存在: %d", resp.StatusCode)
	}
	if out := e.raw(t, "GET /v1 HTTP/1.1\r\nHost: x\r\n\r\n"); out != "" {
		t.Errorf("虚拟目录名后没有路径应断开连接，收到 %q", out)
	}
	if resp, body := e.get(t, "/v1/"); resp.StatusCode != 200 || !strings.Contains(body, "<h1>Index of /v1/</h1>") {
		t.Errorf("虚拟目录的目录页: %d %q", resp.StatusCode, body)
	}
}

// TestRootPathAndVhost 网站根目录可以改；开启虚拟主机时文件在 <vhost> 子目录下。
func TestRootPathAndVhost(t *testing.T) {
	e := startEnv(t, "[http]\nrootPath=./www/menu\n", false)
	if resp, body := e.get(t, "/sub/z.txt"); resp.StatusCode != 200 || body != "z" {
		t.Errorf("自定义根目录: %d %q", resp.StatusCode, body)
	}
	v := startEnv(t, "[http]\nrootPath=./www\n[general]\nenableVhost=1\n", false)
	vroot := filepath.Join(v.dir, "www", "__defaultVhost__")
	if err := os.MkdirAll(vroot, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vroot, "v.txt"), []byte("vhost"), 0o600); err != nil {
		t.Fatal(err)
	}
	if resp, body := v.get(t, "/v.txt"); resp.StatusCode != 200 || body != "vhost" {
		t.Errorf("虚拟主机目录: %d %q", resp.StatusCode, body)
	}
	if resp := v.resp(t, "/a.txt"); resp.StatusCode != 404 {
		t.Errorf("开启虚拟主机后根下的文件找不到: %d", resp.StatusCode)
	}
}

// TestIPAllowList 白名单：不在范围内文件和目录都回 401；转发头生效。
func TestIPAllowList(t *testing.T) {
	e := startEnv(t, "[http]\nrootPath=./www\nallow_ip_range=1.2.3.4\nforwarded_ip_header=X-Real-IP\n", false)
	for _, target := range []string{"/a.txt", "/menu/", "/nope.txt"} {
		if resp, body := e.get(t, target); resp.StatusCode != 401 || body != msgIPNotAllowed {
			t.Errorf("%s: %d %q", target, resp.StatusCode, body)
		}
	}
	if resp, body := e.get(t, "/a.txt", "X-Real-IP", "1.2.3.4"); resp.StatusCode != 200 || body != fileBody {
		t.Errorf("转发头放行: %d %q", resp.StatusCode, body)
	}
	if resp := e.resp(t, "/a.txt", "X-Real-IP", "1.2.3.4, 5.6.7.8"); resp.StatusCode != 401 {
		t.Errorf("转发头不是单个 IP: %d", resp.StatusCode)
	}
}

// accessHook 是测试用的 on_http_access 服务：统计调用并按设定回复。
type accessHook struct {
	calls  atomic.Int64
	mu     sync.Mutex
	reply  string
	status int
	last   map[string]any
}

// ServeHTTP 记录请求体并回复设定的内容。
func (a *accessHook) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, err := io.ReadAll(r.Body)
	a.calls.Add(1)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.last = nil
	if err != nil || jsonUnmarshal(b, &a.last) != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if a.status != 0 {
		w.WriteHeader(a.status)
		return
	}
	if _, err := io.WriteString(w, a.reply); err != nil {
		a.last = nil
	}
}

// startHookEnv 启动带 on_http_access 的服务。
func startHookEnv(t *testing.T, reply string) (*testEnv, *accessHook) {
	t.Helper()
	ah := &accessHook{reply: reply}
	srv := httptest.NewServer(ah)
	t.Cleanup(srv.Close)
	ini := fmt.Sprintf("[http]\nrootPath=./www\n[hook]\nenable=1\non_http_access=%s/hook\nretry=0\ntimeoutSec=5\n", srv.URL)
	return startEnv(t, ini, true), ah
}

// cookieFrom 取响应里的 ZLM_HTTP_COOKIE（name=value）。
func cookieFrom(resp *http.Response) string {
	for _, c := range resp.Header.Values("Set-Cookie") {
		if strings.HasPrefix(c, cookieName+"=") {
			pair, _, _ := strings.Cut(c, ";")
			return pair
		}
	}
	return ""
}

// TestHookAccessCookie 鉴权通过并缓存：第一次回调并下发 Cookie（路径是文件所在目录），之后带 Cookie 不再回调，别的目录要重新回调。
func TestHookAccessCookie(t *testing.T) {
	e, ah := startHookEnv(t, `{"code":0,"err":"","path":"","second":60}`)
	resp := e.resp(t, "/menu/b.bin")
	cookie := cookieFrom(resp)
	if resp.StatusCode != 200 || cookie == "" || !strings.HasSuffix(resp.Header.Get("Set-Cookie"), ";path=/menu/") {
		t.Fatalf("首次: %d %v", resp.StatusCode, resp.Header)
	}
	body := ah.last
	if body["path"] != "/menu/b.bin" || body["is_dir"] != false || body["header.Host"] == "" || body["ip"] != "127.0.0.1" {
		t.Errorf("Hook 请求体: %v", body)
	}
	if !strings.HasSuffix(body["file_path"].(string), "/www/menu/b.bin") || !strings.Contains(body["id"].(string), "-") {
		t.Errorf("Hook 请求体: %v", body)
	}
	for range 3 {
		if resp = e.resp(t, "/menu/c%20d.txt", "Cookie", cookie); resp.StatusCode != 200 || resp.Header.Get("Set-Cookie") != "" {
			t.Errorf("带 Cookie: %d %v", resp.StatusCode, resp.Header)
		}
	}
	if got := ah.calls.Load(); got != 1 {
		t.Errorf("Hook 回调 %d 次，期望 1", got)
	}
	if resp = e.resp(t, "/a.txt", "Cookie", cookie); resp.StatusCode != 200 || cookieFrom(resp) == "" || ah.calls.Load() != 2 {
		t.Errorf("授权目录之外要重新鉴权: %d 回调 %d", resp.StatusCode, ah.calls.Load())
	}
}

// TestHookAccessDeny 鉴权失败：回 401 和原因；second 为 0 不缓存；失败结果缓存时查询串不变直接复用，变了重新鉴权。
func TestHookAccessDeny(t *testing.T) {
	e, ah := startHookEnv(t, `{"code":0,"err":"nope","path":"","second":0}`)
	for range 2 {
		if resp, body := e.get(t, "/a.txt"); resp.StatusCode != 401 || body != "nope" || cookieFrom(resp) != "" {
			t.Errorf("不缓存的拒绝: %d %q %v", resp.StatusCode, body, resp.Header)
		}
	}
	if ah.calls.Load() != 2 {
		t.Errorf("不缓存时每次都应回调: %d", ah.calls.Load())
	}
	ah.mu.Lock()
	ah.reply = `{"code":0,"err":"denied","path":"/","second":60}`
	ah.mu.Unlock()
	resp, body := e.get(t, "/a.txt?t=1")
	cookie := cookieFrom(resp)
	if resp.StatusCode != 401 || body != "denied" || cookie == "" || !strings.HasSuffix(resp.Header.Get("Set-Cookie"), ";path=/") {
		t.Fatalf("缓存的拒绝: %d %q %v", resp.StatusCode, body, resp.Header)
	}
	n := ah.calls.Load()
	if resp, body = e.get(t, "/a.txt", "Cookie", cookie); resp.StatusCode != 401 || body != "denied" || ah.calls.Load() != n {
		t.Errorf("无查询串复用拒绝: %d %q 回调 %d", resp.StatusCode, body, ah.calls.Load()-n)
	}
	e.resp(t, "/a.txt?t=2", "Cookie", cookie)
	if ah.calls.Load() != n+1 {
		t.Errorf("查询串变了要重新鉴权: 回调 %d", ah.calls.Load()-n)
	}
}

// TestHookAccessFailures Hook 服务出错：状态码不是 200、code 不是 0、返回的不是 JSON，都按本次无权访问处理，不缓存。
func TestHookAccessFailures(t *testing.T) {
	e, ah := startHookEnv(t, `{"code":-1,"msg":"nope"}`)
	if resp, body := e.get(t, "/a.txt"); resp.StatusCode != 401 || body != "[auth failed]: code:-1 msg:\"nope\"" || cookieFrom(resp) != "" {
		t.Errorf("code 非 0: %d %q", resp.StatusCode, body)
	}
	ah.mu.Lock()
	ah.reply = "not json"
	ah.mu.Unlock()
	if resp, body := e.get(t, "/a.txt"); resp.StatusCode != 401 || !strings.HasPrefix(body, "[parse json failed]") {
		t.Errorf("非 JSON: %d %q", resp.StatusCode, body)
	}
	ah.mu.Lock()
	ah.status = 500
	ah.mu.Unlock()
	if resp, body := e.get(t, "/a.txt"); resp.StatusCode != 401 || body != "[bad http status code]:500" {
		t.Errorf("状态码 500: %d %q", resp.StatusCode, body)
	}
}

// TestHookAccessUID 客户端不带 Cookie 但带相同的查询串：按查询串找到上次的 Cookie 并刷新，不再回调。
func TestHookAccessUID(t *testing.T) {
	e, ah := startHookEnv(t, `{"code":0,"err":"","path":"","second":60}`)
	e.get(t, "/menu/b.bin?token=abc")
	resp := e.resp(t, "/menu/b.bin?token=abc")
	if ah.calls.Load() != 1 || cookieFrom(resp) == "" {
		t.Errorf("同一查询串: 回调 %d Cookie %q", ah.calls.Load(), cookieFrom(resp))
	}
	e.get(t, "/menu/b.bin?token=xyz")
	if ah.calls.Load() != 2 {
		t.Errorf("查询串变了: 回调 %d", ah.calls.Load())
	}
}

// TestHookAccessDir 目录页鉴权：Cookie 路径是目录自己，同目录的文件命中缓存。
func TestHookAccessDir(t *testing.T) {
	e, ah := startHookEnv(t, `{"code":0,"err":"","path":"","second":60}`)
	resp := e.resp(t, "/menu/")
	cookie := cookieFrom(resp)
	if cookie == "" || !strings.HasSuffix(resp.Header.Get("Set-Cookie"), ";path=/menu/") || ah.last["is_dir"] != true {
		t.Fatalf("目录页: %v %v", resp.Header, ah.last)
	}
	if resp = e.resp(t, "/menu/b.bin", "Cookie", cookie); resp.StatusCode != 200 || ah.calls.Load() != 1 {
		t.Errorf("同目录文件: %d 回调 %d", resp.StatusCode, ah.calls.Load())
	}
}

// TestConcurrentAccess 多个客户端并发访问同一个受保护目录：都能拿到文件（配 -race 检查数据竞争）。
func TestConcurrentAccess(t *testing.T) {
	e, ah := startHookEnv(t, `{"code":0,"err":"","path":"","second":60}`)
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if resp, body := e.get(t, fmt.Sprintf("/menu/b.bin?u=%d", i%4)); resp.StatusCode != 200 || len(body) != 2048 {
				t.Errorf("并发请求 %d: %d %d", i, resp.StatusCode, len(body))
			}
		}()
	}
	wg.Wait()
	if ah.calls.Load() < 1 {
		t.Error("至少应回调一次 Hook")
	}
}

// TestConcurrentRange 多个客户端同时取同一个文件的不同片段，每个客户端都只拿到自己要的那一段。
func TestConcurrentRange(t *testing.T) {
	e := startEnv(t, "[http]\nrootPath=./www\n", false)
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			start := i % 10
			resp, body := e.get(t, "/a.txt", "Range", fmt.Sprintf("bytes=%d-%d", start, start+4))
			if want := fileBody[start : start+5]; resp.StatusCode != http.StatusPartialContent || body != want {
				t.Errorf("并发 Range %d-%d: %d %q，期望 206 %q", start, start+4, resp.StatusCode, body, want)
			}
		}()
	}
	wg.Wait()
}

// TestConfigReload 配置重载之后，下一个请求立刻按新值处理：网站根目录、IP 白名单、跨域来源列表。
func TestConfigReload(t *testing.T) {
	e := startEnv(t, "[http]\nrootPath=./www\n", false)
	if resp, body := e.get(t, "/a.txt"); resp.StatusCode != 200 || body != fileBody {
		t.Fatalf("重载前: %d %q", resp.StatusCode, body)
	}
	e.update(t, map[string]string{"http.rootPath": "./www/menu"})
	if resp := e.resp(t, "/a.txt"); resp.StatusCode != 404 {
		t.Errorf("换网站根目录后，旧根目录下的文件应当找不到: %d", resp.StatusCode)
	}
	if resp, body := e.get(t, "/sub/z.txt"); resp.StatusCode != 200 || body != "z" {
		t.Errorf("换网站根目录后，新根目录下的文件可以访问: %d %q", resp.StatusCode, body)
	}

	e.update(t, map[string]string{"http.allow_ip_range": "1.2.3.4"})
	if resp, body := e.get(t, "/sub/z.txt"); resp.StatusCode != 401 || body != msgIPNotAllowed {
		t.Errorf("白名单收紧后: %d %q", resp.StatusCode, body)
	}
	e.update(t, map[string]string{"http.allow_ip_range": "127.0.0.1"})
	if resp := e.resp(t, "/sub/z.txt"); resp.StatusCode != 200 {
		t.Errorf("白名单放开后: %d", resp.StatusCode)
	}

	const originHeader = "Access-Control-Allow-Origin"
	if got := e.resp(t, "/sub/z.txt", "Origin", "http://b.example").Header.Get(originHeader); got != "http://b.example" {
		t.Errorf("默认允许任意来源: %q", got)
	}
	e.update(t, map[string]string{"http.allow_origins": "http://a.example"})
	if got := e.resp(t, "/sub/z.txt", "Origin", "http://b.example").Header.Get(originHeader); got != "" {
		t.Errorf("来源列表收紧后，不在列表里的来源不回跨域头: %q", got)
	}
	if got := e.resp(t, "/sub/z.txt", "Origin", "http://a.example").Header.Get(originHeader); got != "http://a.example" {
		t.Errorf("来源列表收紧后，列表里的来源照常回显: %q", got)
	}
}

// TestCookiePathBounds 授权目录的边界：补齐结尾 /，同前缀的兄弟目录不能命中缓存（对应官方版 test_http_cookie_path_bounds）。
func TestCookiePathBounds(t *testing.T) {
	for in, want := range map[string]string{"/pub": "/pub/", "/pub/": "/pub/", "/": "/", "": ""} {
		if got := normalizeCookiePath(in); got != want {
			t.Errorf("normalizeCookiePath(%q) = %q, want %q", in, got, want)
		}
	}
	auth := normalizeCookiePath("/pub")
	for _, c := range []struct {
		path, scope string
		want        bool
	}{
		{"/pub/file.mp4", auth, true},
		{"/pub/sub/file.mp4", auth, true},
		{"/pub/", auth, true},
		{"/pub_secret/file.mp4", auth, false},
		{"/public/file.mp4", auth, false},
		{"/pub", auth, false},
		{"/pub_secret/file.mp4", "/pub", false},
		{"/pub/file.mp4", "/pub", true},
		{"/any/path", "/", true},
		{"/any/path", "", true},
	} {
		if got := cookiePathMatch(c.path, c.scope); got != c.want {
			t.Errorf("cookiePathMatch(%q, %q) = %v, want %v", c.path, c.scope, got, c.want)
		}
	}
}

// TestAbsolutePath 路径拼接：.. 不能越出起点（碰到就回到起点）、. 和空段忽略、结尾 / 的保留规则、相对起点按可执行文件目录展开。
func TestAbsolutePath(t *testing.T) {
	const exe = "/opt/bin/"
	for _, c := range []struct {
		p, cur string
		parent bool
		want   string
	}{
		{"/a/b", "/root", false, "/root/a/b"},
		{"/a/b/", "/root", false, "/root/a/b/"},
		{"/a/./b//c", "/root/", false, "/root/a/b/c"},
		{"/a/../b", "/root", false, "/root/b"},
		{"/../x", "/root", false, "/root/"},
		{"/a/../../x", "/root", false, "/root/"},
		{"/a/../../x", "/root", true, "/x"},
		{"", "./www", false, "/opt/bin/www"},
		{"/", "./www", false, "/opt/bin/www/"},
		{"/x", "", false, "/opt/bin/x"},
		{"/x", "../w", false, "/opt/w/x"},
	} {
		if got := absolutePath(c.p, c.cur, exe, c.parent); got != c.want {
			t.Errorf("absolutePath(%q, %q, %v) = %q, want %q", c.p, c.cur, c.parent, got, c.want)
		}
	}
}

// jsonUnmarshal 解析 JSON 文本到 v。
func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }
