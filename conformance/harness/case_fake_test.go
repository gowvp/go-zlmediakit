package harness

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	// fakeReadLimit 是假服务单个请求体的读取上限。
	fakeReadLimit = 1 << 20

	// fakeIOTimeout 是假服务与 Hook 接收器之间每次往返的超时，只在出错时才会用到。
	fakeIOTimeout = 10 * time.Second

	// scenarioHookTimeout 是基线用例等 Hook 的时间；Hook 在触发请求的应答之前就已到达，所以不会真的等。
	scenarioHookTimeout = 5 * time.Second
)

// fatalExit 是 recordingT.Fatalf 抛出的哨兵值，runGuarded 接住它来模拟“用例被终止”。
type fatalExit struct{}

// recordingT 是 caseT 的测试替身：记录每一次 Errorf 和 Fatalf 的完整文本，Fatalf 用 panic 终止当前函数。
type recordingT struct {
	outer  *testing.T
	name   string
	errs   []string
	fatals []string
	logs   []string
	failed bool
}

// newRecordingT 创建测试替身；name 是用例名，会出现在“录制请运行……”的提示里。
func newRecordingT(outer *testing.T, name string) *recordingT {
	return &recordingT{outer: outer, name: name}
}

// Helper 什么也不做，只为满足 caseT。
func (r *recordingT) Helper() {}

// Name 返回用例名。
func (r *recordingT) Name() string { return r.name }

// Errorf 记录一条错误文本并把用例标记为失败。
func (r *recordingT) Errorf(format string, args ...any) {
	r.errs = append(r.errs, fmt.Sprintf(format, args...))
	r.failed = true
}

// Fatalf 记录错误文本并用 panic 终止当前函数，和真实的 t.Fatalf 一样不会返回。
func (r *recordingT) Fatalf(format string, args ...any) {
	r.fatals = append(r.fatals, fmt.Sprintf(format, args...))
	r.failed = true
	panic(fatalExit{})
}

// Logf 记录一条日志。
func (r *recordingT) Logf(format string, args ...any) {
	r.logs = append(r.logs, fmt.Sprintf(format, args...))
}

// Failed 返回用例是否已经失败。
func (r *recordingT) Failed() bool { return r.failed }

// TempDir 返回外层测试的临时目录，测试结束自动清理。
func (r *recordingT) TempDir() string { return r.outer.TempDir() }

// runGuarded 运行 fn；fn 里发生 Fatalf 就接住哨兵，其他 panic 照常抛出。
func (r *recordingT) runGuarded(fn func()) {
	defer func() {
		if p := recover(); p != nil {
			if _, ok := p.(fatalExit); !ok {
				panic(p)
			}
		}
	}()
	fn()
}

// wireResponse 描述假服务要发出的一条应答：状态行、头（按给定顺序）、体。
// 头里 Content-Length 的值写 "auto" 时按最终的体长替换；Raw 非空时原样发送这些字节，其他字段无效。
type wireResponse struct {
	Version    string
	Status     int
	Reason     string
	Headers    []Header
	Body       []byte
	Chunked    bool
	Raw        []byte
	CloseAfter bool
}

// bytes 把应答编成线上的字节：分块时体拆成两块发送。
func (w wireResponse) bytes() []byte {
	if w.Raw != nil {
		return w.Raw
	}
	var b bytes.Buffer
	fmt.Fprintf(&b, "%s %d %s\r\n", w.Version, w.Status, w.Reason)
	for _, h := range w.Headers {
		v := h.Value
		if h.Name == "Content-Length" && v == "auto" {
			v = strconv.Itoa(len(w.Body))
		}
		fmt.Fprintf(&b, "%s: %s\r\n", h.Name, v)
	}
	b.WriteString("\r\n")
	if !w.Chunked {
		b.Write(w.Body)
		return b.Bytes()
	}
	half := len(w.Body) / 2
	for _, part := range [][]byte{w.Body[:half], w.Body[half:]} {
		if len(part) > 0 {
			fmt.Fprintf(&b, "%x\r\n%s\r\n", len(part), part)
		}
	}
	b.WriteString("0\r\n\r\n")
	return b.Bytes()
}

// fakeOptions 是启动假服务时一次性给定的全部行为；启动之后不再修改，避免和服务协程产生竞态。
type fakeOptions struct {
	handler  func(f *fakeMedia, req Request) wireResponse
	hookPort int
	files    map[string][]byte
	copyErr  error
}

// fakeMedia 是假的被测服务：监听本机随机端口，用 handler 回答 HTTP 请求，CopyFrom 从 files 取文件。
type fakeMedia struct {
	fakeOptions
	ln    net.Listener
	wg    sync.WaitGroup
	mu    sync.Mutex
	conns []net.Conn
	ports Ports
}

// startFakeMedia 启动假服务，测试结束时关闭监听和所有连接。
func startFakeMedia(t *testing.T, o fakeOptions) *fakeMedia {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("启动假服务: %v", err)
	}
	f := &fakeMedia{fakeOptions: o, ln: ln}
	f.ports = Ports{HTTP: ln.Addr().(*net.TCPAddr).Port}
	f.wg.Go(f.acceptLoop)
	t.Cleanup(func() {
		_ = ln.Close() // 尽力清理：测试结束关闭监听器
		f.mu.Lock()
		for _, c := range f.conns {
			_ = c.Close() // 尽力清理：测试结束关闭仍然打开的连接
		}
		f.mu.Unlock()
		f.wg.Wait()
	})
	return f
}

// acceptLoop 接受连接，每条连接一个协程；监听器关闭后退出。
func (f *fakeMedia) acceptLoop() {
	for {
		conn, err := f.ln.Accept()
		if err != nil {
			return
		}
		f.mu.Lock()
		f.conns = append(f.conns, conn)
		f.mu.Unlock()
		f.wg.Go(func() { f.serve(conn) })
	}
}

// serve 在一条连接上循环读请求、写应答，直到对端关闭或应答要求关闭。
func (f *fakeMedia) serve(conn net.Conn) {
	defer func() {
		_ = conn.Close() // 尽力清理：连接处理结束
	}()
	br := bufio.NewReader(conn)
	for {
		req, err := readHTTPRequest(br, fakeReadLimit)
		if err != nil {
			return
		}
		reply := f.handler(f, req)
		if _, err := conn.Write(reply.bytes()); err != nil || reply.CloseAfter {
			return
		}
	}
}

// fireHook 模拟被测服务发出一条 Hook：连上 Hook 接收器，Host 头放最前面，读完应答才返回，
// 这样触发请求的应答发出时 Hook 一定已经被记录。
func (f *fakeMedia) fireHook(req Request, host string) error {
	hostPort := net.JoinHostPort("127.0.0.1", strconv.Itoa(f.hookPort))
	conn, err := net.DialTimeout("tcp", hostPort, fakeIOTimeout)
	if err != nil {
		return err
	}
	defer func() {
		_ = conn.Close() // 尽力清理：Hook 发完就关闭连接
	}()
	if err := conn.SetDeadline(time.Now().Add(fakeIOTimeout)); err != nil {
		return err
	}
	wire := cloneRequest(req)
	wire.Headers = append([]Header{{Name: "Host", Value: host}}, wire.Headers...)
	for i, h := range wire.Headers {
		if h.Name == "Content-Length" && h.Value == "auto" {
			wire.Headers[i].Value = strconv.Itoa(len(wire.Body))
		}
	}
	if err := writeHTTPRequest(conn, wire); err != nil {
		return err
	}
	_, _, err = readHTTPResponse(bufio.NewReader(conn), wire.Method)
	return err
}

// Target 返回 Go 版，测试里的假服务按 Go 版对待。
func (f *fakeMedia) Target() Target { return TargetGo }

// Ports 返回只填了 HTTP 端口的端口块。
func (f *fakeMedia) Ports() Ports { return f.ports }

// Secret 返回固定的测试密钥。
func (f *fakeMedia) Secret() string { return "test-secret" }

// HTTPBaseURL 返回假服务的 HTTP 地址。
func (f *fakeMedia) HTTPBaseURL() string { return fmt.Sprintf("http://127.0.0.1:%d", f.ports.HTTP) }

// WorkDir 返回假的工作目录。
func (f *fakeMedia) WorkDir() string { return "/opt/media" }

// ConfigPath 返回假的配置文件路径。
func (f *fakeMedia) ConfigPath() string { return "/opt/media/conf/config.ini" }

// Logs 返回空日志。
func (f *fakeMedia) Logs() string { return "" }

// Alive 永远报告存活。
func (f *fakeMedia) Alive() error { return nil }

// Close 什么也不做，真正的关闭在 startFakeMedia 注册的清理里。
func (f *fakeMedia) Close(context.Context) error { return nil }

// CopyFrom 从 files 取文件；不在 files 里就返回 ErrRemoteNotExist，设了 copyErr 就返回它。
func (f *fakeMedia) CopyFrom(_ context.Context, remote, local string) error {
	if f.copyErr != nil {
		return f.copyErr
	}
	data, ok := f.files[remote]
	if !ok {
		return fmt.Errorf("取 %s: %w", remote, ErrRemoteNotExist)
	}
	return os.WriteFile(local, data, 0o600)
}

// 基线世界里的固定内容。
const (
	// notFoundBody 是 404 页面，三行带换行，方便断言“第几行第几列”。
	notFoundBody = "<html>\n<head><title>404</title></head>\n<body>missing</body>\n</html>\n"

	// configTemplate 是 jsoncpp 风格的 JSON 应答，@COOKIE@ 与 @PORT@ 在发送时替换成随机串和真实端口。
	configTemplate = "{\n\t\"code\" : 0,\n\t\"data\" : [\n\t\t{\n\t\t\t\"cookie\" : \"@COOKIE@\",\n\t\t\t\"http.port\" : \"@PORT@\",\n\t\t\t\"mediaServerId\" : \"your_server_id\"\n\t\t}\n\t]\n}\n"

	// hookBodyText 是基线 Hook 请求体。
	hookBodyText = `{"app":"live","mediaServerId":"x","stream":"t"}`

	// cliStdoutText 是基线命令行标准输出，第一行带版本号，第二行带端口。
	cliStdoutText = "MediaServer version 1.2.3\n--port 80\n"

	// configFileText 是基线配置文件，secret 一行是随机值。
	configFileText = "[general]\nsecret=0123abcd\nport=80\n"

	// rawRequestText 是基线用例发的原始请求，头里故意有两个空格。
	rawRequestText = "GET /raw HTTP/1.1\r\nHost: x\r\nX-Raw:  1\r\n\r\n"
)

// model 是一次运行里“被测服务、命令行、远端文件、用例参数”的全部可变量，变异测试改它来制造差异。
type model struct {
	resp     map[string]wireResponse
	hook     *Request
	hookHost string
	cli      CLIResult
	cliErr   error
	files    map[string][]byte
	copyErr  error
	opts     scenarioOpts
}

// scenarioOpts 是用例本身的变化量，和被测服务的行为无关。
type scenarioOpts struct {
	hookTimeout time.Duration
	extraHTTP   bool
	skipRaw     bool
	swapCLIFile bool
	secondConn  bool
	rawText     string
	badVar      bool
	fileNoRule  bool
}

// jsonHeaders 返回 JSON 应答的基线头。
func jsonHeaders() []Header {
	return []Header{{"Server", "ZLMediaKit-4.0"}, {"Content-Type", "application/json"}, {"Connection", "keep-alive"}, {"Content-Length", "auto"}}
}

// textResponse 返回带基线头的 200 文本应答。
func textResponse(body string) wireResponse {
	return wireResponse{Version: "HTTP/1.1", Status: 200, Reason: "OK", Headers: []Header{{"Server", "ZLMediaKit-4.0"}, {"Content-Length", "auto"}}, Body: []byte(body)}
}

// baselineModel 返回基线世界：和基线用例搭配，录制再比对必须没有任何差异。每次返回全新的副本，变异互不影响。
func baselineModel() *model {
	return &model{
		resp: map[string]wireResponse{
			"/not_exist_path": {Version: "HTTP/1.1", Status: 404, Reason: "Not Found", Body: []byte(notFoundBody), Headers: []Header{
				{"Server", "ZLMediaKit-4.0"},
				{"Content-Type", "text/html"},
				{"Connection", "keep-alive"},
				{"Date", "Thu, 17 Dec 2026 12:00:00 GMT"},
				{"Set-Cookie", "a=1; path=/"},
				{"Set-Cookie", "b=2; path=/"},
				{"Content-Length", "auto"},
			}},
			"/index/api/getServerConfig": {Version: "HTTP/1.1", Status: 200, Reason: "OK", Headers: jsonHeaders(), Body: []byte(configTemplate)},
			"/index/api/trigger":         {Version: "HTTP/1.1", Status: 200, Reason: "OK", Headers: jsonHeaders(), Body: []byte("{}\n")},
			"/conn/1":                    textResponse("one"),
			"/conn/2":                    textResponse("two"),
			"/raw":                       textResponse("raw ok"),
		},
		hook: &Request{
			Method: "POST", Target: "/index/hook/on_publish", Version: "HTTP/1.1", Body: []byte(hookBodyText),
			Headers: []Header{{"Accept", "*/*"}, {"Content-Type", "application/json"}, {"Content-Length", "auto"}},
		},
		cli: CLIResult{Stdout: []byte(cliStdoutText)},
		files: map[string][]byte{
			"/opt/media/conf/config.ini": []byte(configFileText),
			"/opt/media/conf/data.bin":   {0x00, 0x01, 0x02, 0xff},
		},
		opts: scenarioOpts{hookTimeout: scenarioHookTimeout, rawText: rawRequestText},
	}
}

// edit 就地修改某个路径上的应答。
func (m *model) edit(path string, fn func(r *wireResponse)) {
	r := m.resp[path]
	fn(&r)
	m.resp[path] = r
}

// handle 是假服务的处理函数：触发路径上先发 Hook，再按路径返回应答并替换占位符。
func (m *model) handle(f *fakeMedia, req Request) wireResponse {
	path, _, _ := strings.Cut(req.Target, "?")
	if path == "/index/api/trigger" && m.hook != nil {
		host := m.hookHost
		if host == "" {
			host = fmt.Sprintf("127.0.0.1:%d", f.hookPort)
		}
		if err := f.fireHook(*m.hook, host); err != nil {
			return wireResponse{Version: "HTTP/1.1", Status: 500, Reason: "Hook Failed", Headers: []Header{{"Content-Length", "auto"}}, Body: []byte(err.Error())}
		}
	}
	r, ok := m.resp[path]
	if !ok {
		r = wireResponse{Version: "HTTP/1.1", Status: 404, Reason: "Not Found", Headers: []Header{{"Content-Length", "auto"}}, Body: []byte("no such path")}
	}
	body := strings.NewReplacer("@COOKIE@", fmt.Sprintf("%08x", rand.Uint32()), "@PORT@", strconv.Itoa(f.ports.HTTP)).Replace(string(r.Body))
	r.Body = []byte(body)
	return r
}

// scenario 是基线用例：覆盖 HTTP（含重复头、Date、JSON 规则）、Hook、命令行、文件、长连接和原始请求。
// 一共 11 条观测，编号见各行注释。
func scenario(c *Case, o scenarioOpts) {
	c.Note("404 页面是固定文案")
	c.HTTP(Request{Method: "GET", Target: "/not_exist_path"}) // #1
	portEquals := "{{http.port}}"
	if o.badVar {
		portEquals = "{{nope}}"
	}
	c.HTTP(API("getServerConfig"), // #2
		Rule{In: InBody, Path: `data[0]["http.port"]`, Equals: portEquals, Reason: "端口由测试台分配"},
		Rule{In: InBody, Path: "data[0].cookie", Shape: "[0-9a-f]{8}", Tag: "cookie", Reason: "每次响应随机生成"})
	c.HTTP(Request{Method: "POST", Target: "/index/api/trigger", Body: []byte("{}")}) // #3
	c.HookWait("/index/hook/on_publish", 1, o.hookTimeout,                            // #4
		Rule{In: InHeader("Host"), Equals: "{{hook.host}}", Reason: "Hook 地址随端口变化"})
	if o.swapCLIFile {
		scenarioConfigFile(c, o)
		scenarioCLI(c)
	} else {
		scenarioCLI(c)
		scenarioConfigFile(c, o)
	}
	scenarioOtherFiles(c)
	scenarioConn(c, o)
	if o.extraHTTP {
		c.HTTP(Request{Method: "GET", Target: "/extra"})
	}
}

// scenarioCLI 是基线用例里的命令行观测（#5）。
func scenarioCLI(c *Case) {
	c.CLI([]string{"--help"}, Rule{In: InStdout, Regex: `version (\S+)`, Shape: `[0-9.]+`, Tag: "ver", Reason: "版本号随构建变化"})
}

// scenarioConfigFile 是基线用例里带规则的配置文件观测（#6）。
func scenarioConfigFile(c *Case, o scenarioOpts) {
	if o.fileNoRule {
		c.File("/opt/media/conf/config.ini", FileOptions{Content: true})
		return
	}
	c.File("/opt/media/conf/config.ini", FileOptions{Content: true},
		Rule{In: InBody, Regex: `secret=(.*)`, Shape: "[0-9a-f]{8}", Tag: "secret", Reason: "启动时随机生成"})
}

// scenarioOtherFiles 是基线用例里不带规则的两条文件观测：二进制文件（#7）和不存在的文件（#8）。
func scenarioOtherFiles(c *Case) {
	c.File("/opt/media/conf/data.bin", FileOptions{})
	c.File("/opt/media/conf/missing.ini", FileOptions{})
}

// scenarioConn 是基线用例里的长连接观测（#9 #10）和原始请求观测（#11）。
func scenarioConn(c *Case, o scenarioOpts) {
	conn := c.DialHTTP()
	c.HTTPOn(conn, Request{Method: "GET", Target: "/conn/1"})
	if o.secondConn {
		c.HTTP(Request{Method: "GET", Target: "/conn/2"})
	} else {
		c.HTTPOn(conn, Request{Method: "GET", Target: "/conn/2"})
	}
	if !o.skipRaw {
		c.HTTP(Request{Raw: []byte(o.rawText)})
	}
}

// scenarioRun 是一次运行的全部可观察结果：记录替身，以及假服务和 Hook 接收器的端口（报错文字里会出现）。
type scenarioRun struct {
	rt       *recordingT
	port     int
	hookPort int
}

// world 是一次运行用到的全部部件：假服务、Hook 接收器、记录替身和 Case，
// 想自己编排用例流程的测试直接用它，基线用例通过 execScenario 使用它。
type world struct {
	c    *Case
	rt   *recordingT
	fake *fakeMedia
	hook *HookServer
	env  caseEnv
}

// newWorld 按 m 描述的世界搭好假服务和 Hook 接收器，并创建 Case；用例流程由调用方编排。
func newWorld(t *testing.T, m *model, golden string, recording bool) *world {
	t.Helper()
	rt := newRecordingT(t, "TestScenario")
	hook := StartHookServer(t)
	fake := startFakeMedia(t, fakeOptions{handler: m.handle, hookPort: hook.Port(), files: m.files, copyErr: m.copyErr})
	env := caseEnv{
		target: TargetGo, recording: recording, golden: golden, srv: fake, hook: hook, vars: newVarTable(),
		runCLI: func(context.Context, []string) (CLIResult, error) { return m.cli, m.cliErr },
	}
	env.vars.fillFromServer(fake, TargetGo, hook.Port())
	return &world{c: newCase(rt, env), rt: rt, fake: fake, hook: hook, env: env}
}

// execScenario 在 m 描述的世界里运行基线用例，recording 决定写金样还是比对；
// 和真实测试一样，用例被 Fatalf 终止后仍然会执行 Finish。
func execScenario(t *testing.T, m *model, golden string, recording bool) scenarioRun {
	t.Helper()
	w := newWorld(t, m, golden, recording)
	w.rt.runGuarded(func() { scenario(w.c, m.opts) })
	w.rt.runGuarded(w.c.Finish)
	return scenarioRun{rt: w.rt, port: w.fake.ports.HTTP, hookPort: w.hook.Port()}
}

// goldenPathIn 返回目录里的金样路径。
func goldenPathIn(dir string) string { return filepath.Join(dir, "TestScenario.json") }
