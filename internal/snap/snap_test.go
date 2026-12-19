package snap

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/ffmpeg"
)

// 测试里用的固定内容。
const (
	// logoBytes 是「默认截图」文件的内容，只要能和截图区分开就行。
	logoBytes = "DEFAULT-LOGO"
	// jpegBytes 是假 FFmpeg 写出的「截图」内容。
	jpegBytes = "FAKE-JPEG"
	// urlABC 的 md5 是 900150983cd24fb0d6963f7d28e17f72，独立于被测代码的 md5 实现，用来核对缓存目录名。
	urlABC    = "abc"
	urlABCMD5 = "900150983cd24fb0d6963f7d28e17f72"
	// baseTime 是假时钟的起点，所有时间相关的用例都从它开始算。
	baseTime = 1_700_000_000
	// testExpire 是缓存有效期（秒），足够长，不会因为测试慢而意外过期。
	testExpire = 300
)

// fakeClock 是可以手动拨动的时钟；step 不为 0 时每读一次就自动前进 step，用来模拟「排队用了几毫秒」。
type fakeClock struct {
	mu   sync.Mutex
	t    time.Time
	step time.Duration
}

// Now 返回当前假时间，并按 step 前进。
func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := c.t
	c.t = c.t.Add(c.step)
	return t
}

// advance 把假时钟拨快 d。
func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// fakeRun 是假的外部命令执行器：记录每次调用，可以阻塞、失败，成功时往输出路径写入 jpegBytes。
type fakeRun struct {
	mu      sync.Mutex
	calls   []ffmpeg.RunOptions
	started chan struct{} // 每次进入 run 就发一个信号，用例据此知道「已经在截图中」
	release chan struct{} // 非 nil 时 run 会一直等到它被关闭
	fail    bool          // 为真时不写文件，返回退出码 255
	err     error         // 非 nil 时直接返回这个错误
}

// run 实现 RunFunc：命令行最后一项就是输出路径。
func (f *fakeRun) run(opt ffmpeg.RunOptions) (ffmpeg.RunResult, error) {
	f.mu.Lock()
	f.calls = append(f.calls, opt)
	release, fail, err := f.release, f.fail, f.err
	f.mu.Unlock()
	if f.started != nil {
		f.started <- struct{}{}
	}
	if release != nil {
		<-release
	}
	if err != nil {
		return ffmpeg.RunResult{}, err
	}
	if fail {
		return ffmpeg.RunResult{ExitCode: 255}, nil
	}
	fields := strings.Fields(opt.CmdLine)
	if err := os.WriteFile(filepath.FromSlash(fields[len(fields)-1]), []byte(jpegBytes), 0o600); err != nil {
		return ffmpeg.RunResult{}, err
	}
	return ffmpeg.RunResult{}, nil
}

// callCount 返回 run 被调用的次数。
func (f *fakeRun) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// lastCall 返回最近一次 run 的参数。
func (f *fakeRun) lastCall(t *testing.T) ffmpeg.RunOptions {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 {
		t.Fatal("run 一次都没被调用")
	}
	return f.calls[len(f.calls)-1]
}

// testEnv 是一次用例的环境：临时目录当可执行文件目录，配置里截图根目录是 ./snap/，默认截图是 ./logo.png。
type testEnv struct {
	dir   string
	svc   *Service
	run   *fakeRun
	clock *fakeClock
}

// newEnv 按给定的 [api] 与 [ffmpeg] 配置建环境；defaultSnap 为空表示不配默认截图，logBase 为空表示不写日志。
func newEnv(t *testing.T, defaultSnap, logBase string) *testEnv {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "logo.png"), []byte(logoBytes), 0o600); err != nil {
		t.Fatal(err)
	}
	ini := fmt.Sprintf("[api]\nsnapRoot=./snap/\ndefaultSnap=%s\n[ffmpeg]\nbin=./ffmpeg\nsnap=%%s -i %%s -y %%s\nlog=%s\n", defaultSnap, logBase)
	iniPath := filepath.Join(dir, "config.ini")
	if err := os.WriteFile(iniPath, []byte(ini), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := newConfig(t, iniPath)
	e := &testEnv{dir: dir, run: &fakeRun{}, clock: &fakeClock{t: time.Unix(baseTime, 0)}}
	e.svc = New(cfg, dir, e.run.run)
	e.svc.now = e.clock.Now
	return e
}

// newConfig 加载 ini 文件得到配置对象，加载失败就让用例失败。
func newConfig(t *testing.T, path string) *config.Config {
	t.Helper()
	cfg := config.New()
	if _, err := cfg.Load(path); err != nil {
		t.Fatal(err)
	}
	return cfg
}

// snapDir 返回地址 url 对应的缓存目录（以 / 结尾）。
func (e *testEnv) snapDir(url string) string {
	return filepath.ToSlash(e.dir) + "/snap/" + md5Hex(url) + "/"
}

// jpegFiles 返回缓存目录里的 .jpeg 文件名，找不到目录返回空。
func (e *testEnv) jpegFiles(url string) []string {
	var names []string
	for _, p := range listSnaps(e.snapDir(url)) {
		names = append(names, filepath.Base(p))
	}
	return names
}

// wantFile 断言响应回的是路径 want 的文件，Content-Type 来自 typeName。
func wantFile(t *testing.T, r Response, want, typeName string) {
	t.Helper()
	if r.Text != nil || filepath.ToSlash(r.Path) != filepath.ToSlash(want) || r.TypeName != typeName {
		t.Fatalf("响应 %+v，期望文件 %s（%s）", r, want, typeName)
	}
}

// wantDefault 断言响应回的是默认截图。
func wantDefault(t *testing.T, e *testEnv, r Response) {
	t.Helper()
	wantFile(t, r, filepath.ToSlash(e.dir)+"/logo.png", filepath.ToSlash(e.dir)+"/logo.png")
}

// readFile 读文件内容，读不出来就让用例失败。
func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.FromSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// TestSnap_success 截图成功：文件落在 snapRoot/<url 的 md5>/<秒级时间戳>.jpeg，内容是 FFmpeg 写出的，临时文件已改名。
func TestSnap_success(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "./logo.png", "")
	r := e.svc.Snap(urlABC, 10, testExpire)
	want := e.snapDir(urlABC) + fmt.Sprintf("%d.jpeg", baseTime)
	wantFile(t, r, want, ".jpeg")
	if got := readFile(t, want); got != jpegBytes {
		t.Fatalf("截图内容 %q", got)
	}
	if names := e.jpegFiles(urlABC); len(names) != 1 {
		t.Fatalf("目录里应只有一张截图（没有 .tmp 残留）: %v", names)
	}
	if !strings.Contains(e.snapDir(urlABC), urlABCMD5) {
		t.Fatalf("缓存目录名应是地址的 md5: %s", e.snapDir(urlABC))
	}
}

// TestSnap_runOptions 传给外部命令的参数：命令行按模板展开（FFmpeg 路径、地址、临时输出文件），日志前缀是绝对路径，
// 超时是请求预算减去已用时间，超大的超时不会溢出。
func TestSnap_runOptions(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "./logo.png", "./ffmpeg/ffmpeg.log")
	e.clock.step = 100 * time.Millisecond // started 和 capture 各读一次时钟，相差 100ms
	e.svc.Snap(urlABC, 2.5, testExpire)
	opt := e.run.lastCall(t)
	tmp := e.snapDir(urlABC) + fmt.Sprintf("%d.jpeg.tmp", baseTime)
	if want := fmt.Sprintf("%s/ffmpeg -i abc -y %s", filepath.ToSlash(e.dir), tmp); opt.CmdLine != want {
		t.Errorf("命令行 %q，期望 %q", opt.CmdLine, want)
	}
	if want := filepath.ToSlash(e.dir) + "/ffmpeg/ffmpeg.log"; opt.LogBase != want {
		t.Errorf("日志前缀 %q，期望 %q", opt.LogBase, want)
	}
	if want := 2400 * time.Millisecond; opt.Timeout != want {
		t.Errorf("超时 %v，期望 %v", opt.Timeout, want)
	}

	e.clock.step = 0
	e.svc.Snap("huge", 1e12, testExpire)
	if got := e.run.lastCall(t).Timeout; got <= 0 {
		t.Errorf("超大超时应被限制在上限而不是溢出成负数: %v", got)
	}
}

// TestSnap_cacheHitAndExpire 有效期内重复请求直接用缓存，不再启动命令；过期后改名成新文件名并重新截图，目录里始终只有一张。
func TestSnap_cacheHitAndExpire(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "./logo.png", "")
	first := e.svc.Snap(urlABC, 10, testExpire)
	e.clock.advance(time.Second)
	second := e.svc.Snap(urlABC, 10, testExpire)
	if e.run.callCount() != 1 || second.Path != first.Path {
		t.Fatalf("有效期内应命中缓存: calls=%d %+v %+v", e.run.callCount(), first, second)
	}
	e.clock.advance((testExpire + 1) * time.Second)
	third := e.svc.Snap(urlABC, 10, testExpire)
	if e.run.callCount() != 2 {
		t.Fatalf("过期后应重新截图: calls=%d", e.run.callCount())
	}
	wantName := fmt.Sprintf("%d.jpeg", baseTime+1+testExpire+1)
	wantFile(t, third, e.snapDir(urlABC)+wantName, ".jpeg")
	if names := e.jpegFiles(urlABC); len(names) != 1 || names[0] != wantName {
		t.Fatalf("过期的旧图应被改名，目录里只剩新文件名: %v", names)
	}
}

// TestSnap_staleOnFailure 缓存过期后重新截图失败，回的是改名过来的旧图，而不是默认截图。
func TestSnap_staleOnFailure(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "./logo.png", "")
	e.svc.Snap(urlABC, 10, testExpire)
	e.clock.advance((testExpire + 5) * time.Second)
	e.run.fail = true
	r := e.svc.Snap(urlABC, 10, testExpire)
	if e.run.callCount() != 2 {
		t.Fatalf("calls=%d", e.run.callCount())
	}
	if r.Path == "" || readFile(t, r.Path) != jpegBytes {
		t.Fatalf("应回旧图: %+v", r)
	}
}

// TestSnap_failureLeavesPlaceholder 截图失败回默认截图，目录里留下 0 字节占位文件，有效期内重复请求不再启动命令；
// expire_sec 为负数时每次都重试。
func TestSnap_failureLeavesPlaceholder(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "./logo.png", "")
	e.run.fail = true
	wantDefault(t, e, e.svc.Snap(urlABC, 10, testExpire))
	placeholder := e.snapDir(urlABC) + fmt.Sprintf("%d.jpeg", baseTime)
	if fi, err := os.Stat(filepath.FromSlash(placeholder)); err != nil || fi.Size() != 0 {
		t.Fatalf("应留下 0 字节占位文件: %v %v", fi, err)
	}
	if _, err := os.Stat(filepath.FromSlash(placeholder + ".tmp")); err == nil {
		t.Fatal("失败后临时文件应被删除")
	}
	wantDefault(t, e, e.svc.Snap(urlABC, 10, testExpire))
	if e.run.callCount() != 1 {
		t.Fatalf("占位文件应挡住重复请求: calls=%d", e.run.callCount())
	}
	e.clock.advance(time.Second)
	wantDefault(t, e, e.svc.Snap(urlABC, 10, -1))
	if e.run.callCount() != 2 {
		t.Fatalf("expire_sec 为负数应每次重试: calls=%d", e.run.callCount())
	}
}

// TestSnap_placeholderBlocksConcurrent 截图进行中，另一个请求看到占位文件，直接回默认截图，不会再启动一个命令。
func TestSnap_placeholderBlocksConcurrent(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "./logo.png", "")
	e.run.started = make(chan struct{}, 4)
	e.run.release = make(chan struct{})
	var first Response
	done := make(chan struct{})
	go func() {
		defer close(done)
		first = e.svc.Snap(urlABC, 30, testExpire)
	}()
	<-e.run.started
	wantDefault(t, e, e.svc.Snap(urlABC, 30, testExpire))
	if e.run.callCount() != 1 {
		t.Fatalf("calls=%d，期望 1", e.run.callCount())
	}
	close(e.run.release)
	<-done
	if readFile(t, first.Path) != jpegBytes {
		t.Fatalf("先到的请求应拿到截图: %+v", first)
	}
}

// TestSnap_scheduleTimeoutText 排队已经超过 timeout_sec（比如负数）时回纯文本，不启动命令；
// 只有进程里从没回过真截图、或没配默认截图时才回文本，否则回默认截图。
func TestSnap_scheduleTimeoutText(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "./logo.png", "")
	r := e.svc.Snap("one", -1, testExpire)
	if string(r.Text) != scheduleTimeoutMsg || r.TypeName != textName || e.run.callCount() != 0 {
		t.Fatalf("应回排队超时文本且不启动命令: %+v calls=%d", r, e.run.callCount())
	}
	e.svc.Snap(urlABC, 10, testExpire) // 回过一次真截图
	wantDefault(t, e, e.svc.Snap("two", -1, testExpire))

	noDefault := newEnv(t, "", "")
	noDefault.svc.Snap(urlABC, 10, testExpire)
	if r := noDefault.svc.Snap("two", -1, testExpire); string(r.Text) != scheduleTimeoutMsg {
		t.Fatalf("没配默认截图时仍应回文本: %+v", r)
	}
}

// TestSnap_zeroTimeout timeout_sec 为 0：一毫秒都没排队就照常启动（超时是 0，会被立刻终止）；排队用了 1 毫秒就回超时文本。
func TestSnap_zeroTimeout(t *testing.T) {
	t.Parallel()
	fast := newEnv(t, "./logo.png", "")
	fast.svc.Snap("fast", 0, testExpire)
	if fast.run.callCount() != 1 || fast.run.lastCall(t).Timeout != 0 {
		t.Fatalf("没排队时应启动命令且超时为 0: calls=%d", fast.run.callCount())
	}
	slow := newEnv(t, "./logo.png", "")
	slow.clock.step = time.Millisecond
	if r := slow.svc.Snap("slow", 0, testExpire); string(r.Text) != scheduleTimeoutMsg {
		t.Fatalf("排队用了 1ms 应回超时文本: %+v", r)
	}
}

// TestSnap_logBaseTextAsError 失败时官方版把 ffmpeg.log 配置的路径本身（不是带进程号的日志）读出来当错误文字：
// 平时这个文件不存在读不到，恰好存在时，从没成功过就回它的内容。
func TestSnap_logBaseTextAsError(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "./logo.png", "./ffmpeg.log")
	if err := os.WriteFile(filepath.Join(e.dir, "ffmpeg.log"), []byte("boom"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.run.fail = true
	r := e.svc.Snap(urlABC, 10, testExpire)
	if string(r.Text) != "boom" {
		t.Fatalf("应回日志内容: %+v", r)
	}
	e.run.fail = false
	e.svc.Snap("ok", 10, testExpire)
	e.run.fail = true
	wantDefault(t, e, e.svc.Snap("other", 10, testExpire))
}

// TestSnap_unconfiguredDefaultAndRunnerError 没配默认截图又失败（没有错误文字）时路径为空，交给 HTTP 层回 404；执行器报错按失败处理。
func TestSnap_unconfiguredDefaultAndRunnerError(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "", "")
	e.run.fail = true
	if r := e.svc.Snap(urlABC, 10, testExpire); r.Path != "" || r.Text != nil {
		t.Fatalf("没配默认截图时路径应为空: %+v", r)
	}
	e.run.fail, e.run.err = false, os.ErrPermission
	if r := e.svc.Snap("x", 10, testExpire); r.Path != "" || r.Text != nil {
		t.Fatalf("执行器报错应按失败处理: %+v", r)
	}
}

// TestSnapTime 文件名里的时间戳按 atoll 的规则读：第一个 .jpeg 之前的部分，前导空白和符号照读，读不出来是 0。
func TestSnapTime(t *testing.T) {
	t.Parallel()
	cases := map[string]int64{
		"1700000000.jpeg": 1700000000,
		"x.jpeg":          0,
		"12abc.jpeg":      12,
		" 7.jpeg":         7,
		"5.jpeg.jpeg":     5,
		".jpeg":           0,
	}
	for name, want := range cases {
		if got := snapTime("/d/", "/d/"+name); got != want {
			t.Errorf("%q -> %d，期望 %d", name, got, want)
		}
	}
}
