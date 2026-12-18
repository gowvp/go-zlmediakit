package harness

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

const (
	// fileCopyTimeout 是从被测服务取一个文件的最长时间。
	fileCopyTimeout = 30 * time.Second

	// maxFileContentBytes 是 FileOptions.Content 允许记录的文件内容上限；更大的文件只能比较大小和哈希。
	maxFileContentBytes = 1 << 20

	// defaultGoldenPackage 是金样默认所在的子目录（testdata/golden/<包名>/）。
	defaultGoldenPackage = "conformance"
)

// CaseOptions 控制用例如何启动服务与金样路径。
type CaseOptions struct {
	Start    StartOptions
	NoServer bool
	Package  string
	Name     string

	// Mutates 写明用例会改动被测服务的什么（比如“建流 live/a”）；留空表示只读。
	// 外部地址模式（attach、dual）下，没有 ZLM_ALLOW_MUTATE=1 就跳过会改状态的用例，允许时先在日志里列出改动。
	Mutates string

	// StrictHeaders 为真时，这个用例比对头名大小写和头的先后顺序；默认只比头的有无和值（ADR-017 第三条）。
	// 只给确实要锁死头顺序的用例使用。
	StrictHeaders bool

	// IgnoreStatusReason 为真时，这个用例比对状态行只看版本和状态码，不比状态文字。
	// 只给 docs/deviations.md 登记过的“保持连接时的状态文字”差异使用（net/http 不允许改状态文字）。
	IgnoreStatusReason bool

	// NeedsLocal 声明用例需要测试台自己启动服务（比如用 File 取容器内文件）；外部地址模式下自动跳过。
	NeedsLocal bool
}

// caseEnv 是 Case 运行所需的外部环境：目标、录制开关、金样路径、被测服务、Hook 接收器和命令行运行函数。
// NewCase 按环境变量填好它；单元测试直接构造它，用假服务和假运行函数把整条流程跑一遍。
type caseEnv struct {
	target    Target
	recording bool
	golden    string
	srv       Server
	hook      *HookServer
	vars      *varTable
	runCLI    cliRunner

	// strictHeaders 来自 CaseOptions.StrictHeaders：比对时是否连头名大小写和先后顺序一起比。
	strictHeaders bool

	// ignoreStatusReason 来自 CaseOptions.IgnoreStatusReason：比对状态行时是否忽略状态文字。
	ignoreStatusReason bool

	// peer 与 peerVars 只在双地址模式（TargetDual）下有值：srv 是官方版，peer 是 Go 版，各用各的变量表。
	peer     Server
	peerVars *varTable
}

// Case 是用例的统一入口，负责登记观测并在结束时比对或录制金样。
type Case struct {
	t        caseT
	env      caseEnv
	obs      []observation
	peerObs  []observation // 双地址模式下对端（Go 版）的观测，和 obs 一一对应
	note     string
	conns    []*HTTPConn
	hookSeen map[string]int
	finished bool
	aborted  bool
}

// caseNameRe 限定金样文件名只含字母、数字、点、下划线和连字符。
var caseNameRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

// checkCaseName 校验金样名只含字母、数字、点、下划线和连字符，防止名字里带路径分隔符跑出金样目录。
func checkCaseName(name string) error {
	if !caseNameRe.MatchString(name) {
		return fmt.Errorf("金样名含非法字符: %q", name)
	}
	return nil
}

// newCase 用给定环境创建 Case，不注册任何清理；调用方负责在用例结束时调用 Finish。
func newCase(t caseT, env caseEnv) *Case {
	if env.vars == nil {
		env.vars = newVarTable()
	}
	return &Case{t: t, env: env, hookSeen: make(map[string]int)}
}

// fatalf 终止用例，并记下“用例是被终止的”：被终止的用例观测不完整，Finish 不再拿它去比对金样，
// 免得在真正的失败原因之外再刷一屏“缺少观测”。
func (c *Case) fatalf(format string, args ...any) {
	c.t.Helper()
	c.aborted = true
	c.t.Fatalf(format, args...)
}

// NewCase 按环境变量选择目标，启动被测服务和 Hook 接收器，并登记结束时的 Finish。
func NewCase(t *testing.T, opt CaseOptions) *Case {
	t.Helper()
	target, err := TargetFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	gateExternal(t, target, opt)
	rec, err := RecordingEnabled(target)
	if err != nil {
		t.Fatal(err)
	}
	name := opt.Name
	if name == "" {
		name = sanitizeCaseName(t.Name())
	}
	if err := checkCaseName(name); err != nil {
		t.Fatal(err)
	}
	pkg := opt.Package
	if pkg == "" {
		pkg = defaultGoldenPackage
	}
	env := caseEnv{target: target, recording: rec, golden: GoldenPath(t, pkg, name), vars: newVarTable(), strictHeaders: opt.StrictHeaders, ignoreStatusReason: opt.IgnoreStatusReason}
	env.runCLI = newCLIRunner(t, target)
	attachServer(t, &env, opt)
	c := newCase(t, env)
	t.Cleanup(c.Finish)
	return c
}

// sanitizeCaseName 把测试名变成金样名：子测试名里的 / 换成 __。
func sanitizeCaseName(testName string) string {
	return strings.ReplaceAll(testName, "/", "__")
}

// newCLIRunner 按目标选择命令行运行方式：官方版在一次性容器里运行，Go 版运行构建出的二进制；
// 官方版需要 Docker，没有就按 ZLM_REQUIRE_DOCKER 的约定跳过或失败。
func newCLIRunner(t *testing.T, target Target) cliRunner {
	t.Helper()
	if target.External() {
		return unsupportedCLI
	}
	if target == TargetOracle {
		skipIfDockerMissing(t)
		return runOracleCLI
	}
	root := ModuleRoot(t)
	coverDir, err := coverDirFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	return newGoCLIRunner(func() string { return buildMediaServerOnce(t, root, coverDir != "") }, root)
}

// attachServer 按选项启动 Hook 接收器与 MediaServer，并把内置变量填进变量表。
func attachServer(t *testing.T, env *caseEnv, opt CaseOptions) {
	t.Helper()
	if opt.NoServer {
		return
	}
	if env.target.External() {
		setupExternal(t, env)
		return
	}
	if opt.Start.Hook == nil {
		opt.Start.Hook = StartHookServer(t)
	}
	env.hook = opt.Start.Hook
	env.srv = StartServer(t, opt.Start)
	env.vars.fillFromServer(env.srv, env.target, env.hook.Port())
}

// Finish 在用例结束时关闭长连接，然后写金样（录制）或和金样比对（比对）。
// 被 Fatalf 终止的用例既不写也不比；一条观测都没有的用例直接失败；已经失败的用例不写金样，免得半截观测覆盖掉好金样。
func (c *Case) Finish() {
	c.t.Helper()
	if c.finished {
		return
	}
	c.finished = true
	for _, conn := range c.conns {
		_ = conn.Close() // 尽力清理：用例结束，关闭 DialHTTP 打开的长连接
		if conn.peer != nil {
			_ = conn.peer.Close() // 尽力清理：双地址模式下对端的长连接
		}
	}
	switch {
	case c.aborted:
		c.t.Logf("用例已被终止，不比对也不写金样 %s", c.env.golden)
	case len(c.obs) == 0:
		if !c.t.Failed() {
			c.t.Errorf("用例没有任何观测")
		}
	case c.env.peer != nil:
		c.compareSides()
	case c.env.recording:
		c.recordGolden()
	default:
		c.compareGolden()
	}
}

// recordGolden 把本次收集的观测写成金样；用例已经失败时不写。
func (c *Case) recordGolden() {
	c.t.Helper()
	if c.t.Failed() {
		c.t.Logf("用例已经失败，不写金样 %s", c.env.golden)
		return
	}
	if err := writeGoldenV2(c.env.golden, c.obs); err != nil {
		c.t.Errorf("写入金样 %s: %v", c.env.golden, err)
	}
}

// diffOptions 按用例选项给出比对口径。
func (c *Case) diffOptions() diffOptions {
	return diffOptions{StrictHeaders: c.env.strictHeaders, IgnoreStatusReason: c.env.ignoreStatusReason}
}

// compareGolden 读取金样并和本次观测逐项比对，所有差异一次性报出。
func (c *Case) compareGolden() {
	c.t.Helper()
	want, err := loadGoldenV2(c.env.golden)
	if err != nil {
		c.t.Errorf("读取金样 %s: %v\n提示: 录制请运行 ZLM_TARGET=oracle ZLM_RECORD=1 go test ./... -run '^%s$'", c.env.golden, err, c.t.Name())
		return
	}
	groups := diffObservations(want, c.obs, c.diffOptions())
	if len(groups) == 0 {
		return
	}
	c.t.Errorf("与金样不一致（共 %d 处）:\n%s", diffCount(groups), formatDiff(groups))
}

// Server 返回本用例关联的 MediaServer；NoServer 用例返回 nil。
func (c *Case) Server() Server { return c.env.srv }

// SetVar 追加变量，供请求、规则里的 {{名字}} 展开。
func (c *Case) SetVar(name, value string) { c.env.vars.set(name, value) }

// Note 给下一条 http 或 file 观测写一句审查说明，写进金样的 note 字段。
func (c *Case) Note(text string) { c.note = text }

// API 构造 GET /index/api/<name> 请求，查询参数自动 url.QueryEscape。
func API(name string, kv ...string) Request {
	if len(kv)%2 == 1 {
		panic("API kv 必须成对")
	}
	parts := []string{"secret={{secret}}"}
	for i := 0; i < len(kv); i += 2 {
		parts = append(parts, url.QueryEscape(kv[i])+"="+url.QueryEscape(kv[i+1]))
	}
	return Request{
		Method: "GET",
		Target: "/index/api/" + strings.TrimPrefix(name, "/") + "?" + strings.Join(parts, "&"),
	}
}

// JSONString 从响应 JSON 体读取标量路径，路径没有命中唯一的标量时返回 false。
func (r Response) JSONString(path string) (string, bool) {
	return jsonScalarAtPath(r.Body, path)
}

// compile 校验并编译用例传入的规则，不合法就终止用例。
func (c *Case) compile(rules []Rule) []compiledRule {
	c.t.Helper()
	compiled, err := compileRules(rules)
	if err != nil {
		c.fatalf("%v", err)
	}
	return compiled
}

// needServer 返回被测服务；NoServer 用例用到它就终止。
func (c *Case) needServer() Server {
	c.t.Helper()
	if c.env.srv == nil {
		c.fatalf("用例没有启动 MediaServer（NoServer）")
	}
	return c.env.srv
}

// HTTP 在一条新连接上发送请求并记录观测，返回未经规范化的原始响应供用例取值。
func (c *Case) HTTP(req Request, rules ...Rule) Response {
	c.t.Helper()
	compiled := c.compile(rules)
	resp, err := doRawHTTP(c.needServer(), req, c.env.vars)
	if err != nil {
		c.fatalf("HTTP%s %s %s: %v", c.sideLabel(false), req.Method, req.Target, err)
	}
	c.addHTTP(req, resp, compiled, 0, 0)
	c.peerHTTP(req, compiled)
	c.note = ""
	return resp
}

// DialHTTP 打开一条长连接，编号从 1 起；用 HTTPOn 在它上面连发请求，用例结束时自动关闭。
func (c *Case) DialHTTP() *HTTPConn {
	c.t.Helper()
	hostPort := serverHostPort(c.needServer())
	conn, err := dialHTTPConn(hostPort, 0)
	if err != nil {
		c.fatalf("连接 MediaServer%s %s: %v", c.sideLabel(false), hostPort, err)
	}
	c.dialPeer(conn)
	conn.id = len(c.conns) + 1
	c.conns = append(c.conns, conn)
	return conn
}

// HTTPOn 在 DialHTTP 打开的长连接上发送请求并记录观测，观测里带连接编号和连接内的请求序号。
func (c *Case) HTTPOn(conn *HTTPConn, req Request, rules ...Rule) Response {
	c.t.Helper()
	if conn == nil || conn.id < 1 || conn.id > len(c.conns) || c.conns[conn.id-1] != conn {
		c.fatalf("HTTPOn 的连接不是本用例 DialHTTP 返回的")
	}
	compiled := c.compile(rules)
	wire, err := prepareWireRequest(req, c.env.vars, conn.host)
	if err != nil {
		c.fatalf("HTTPOn 准备请求: %v", err)
	}
	resp, err := conn.RoundTrip(wire)
	if err != nil {
		c.fatalf("HTTP%s（连接 %d 第 %d 个请求）%s %s: %v", c.sideLabel(false), conn.id, conn.Seq(), req.Method, req.Target, err)
	}
	c.addHTTP(req, resp, compiled, conn.id, conn.Seq())
	c.peerHTTPOn(conn, req, compiled)
	c.note = ""
	return resp
}

// Fatalf 供对照用例在自己的检查失败时终止用例；被终止的用例不比对也不写金样。
func (c *Case) Fatalf(format string, args ...any) {
	c.t.Helper()
	c.fatalf(format, args...)
}

// HTTPOnUnrecorded 在长连接上发请求但不记入观测，返回官方侧（双地址模式下是主侧）的响应供用例检查；
// 用于“同一连接连发上百个请求”这类只关心首尾的场景，中间的请求照样占连接内的序号。
func (c *Case) HTTPOnUnrecorded(conn *HTTPConn, req Request) Response {
	c.t.Helper()
	if conn == nil || conn.id < 1 || conn.id > len(c.conns) || c.conns[conn.id-1] != conn {
		c.fatalf("HTTPOnUnrecorded 的连接不是本用例 DialHTTP 返回的")
	}
	wire, err := prepareWireRequest(req, c.env.vars, conn.host)
	if err != nil {
		c.fatalf("HTTPOnUnrecorded 准备请求: %v", err)
	}
	resp, err := conn.RoundTrip(wire)
	if err != nil {
		c.fatalf("HTTP%s（连接 %d 第 %d 个请求）%s %s: %v", c.sideLabel(false), conn.id, conn.Seq(), req.Method, req.Target, err)
	}
	if conn.peer != nil {
		c.quietPeer(conn, req)
	}
	return resp
}

// quietPeer 把同一个请求发给对端连接但不记观测，让两边连接内的请求序号保持一致。
func (c *Case) quietPeer(conn *HTTPConn, req Request) {
	c.t.Helper()
	wire, err := prepareWireRequest(req, c.env.peerVars, conn.peer.host)
	if err != nil {
		c.fatalf("HTTPOnUnrecorded 准备请求%s: %v", c.sideLabel(true), err)
	}
	if _, err := conn.peer.RoundTrip(wire); err != nil {
		c.fatalf("HTTP%s（连接 %d 第 %d 个请求）%s %s: %v", c.sideLabel(true), conn.id, conn.peer.Seq(), req.Method, req.Target, err)
	}
}

// addHTTP 把一次 HTTP 往返规范化后追加到观测列表；规则不满足就终止用例，录制和比对一样。
func (c *Case) addHTTP(req Request, resp Response, rules []compiledRule, conn, seq int) {
	c.t.Helper()
	o, err := encodeHTTPObs(req, resp, rules, c.env.vars, c.note)
	if err != nil {
		c.fatalf("规范化 HTTP 观测 %s %s: %v", req.Method, req.Target, err)
	}
	o.conn, o.connSeq = conn, seq
	c.obs = append(c.obs, o)
}

// HookWait 等某个 Hook 路径累计收到 n 次，返回前 n 条；其中还没记录过的记为观测，
// 重复调用不会把同一条记两次。
func (c *Case) HookWait(path string, n int, timeout time.Duration, rules ...Rule) []HookCall {
	c.t.Helper()
	if c.env.hook == nil {
		c.fatalf("Hook 接收器未启动")
	}
	if n < 1 {
		c.fatalf("HookWait 的次数必须从 1 起，实际是 %d", n)
	}
	compiled := c.compile(rules)
	calls, err := c.env.hook.WaitFor(path, n, timeout)
	if err != nil {
		c.fatalf("%v", err)
	}
	for i := c.hookSeen[path]; i < n; i++ {
		o, err := encodeHookObs(path, i+1, calls[i], compiled, c.env.vars)
		if err != nil {
			c.fatalf("规范化 Hook %s 第 %d 次: %v", path, i+1, err)
		}
		c.obs = append(c.obs, o)
	}
	c.hookSeen[path] = max(c.hookSeen[path], n)
	return calls
}

// CLI 运行 MediaServer 命令行并记录观测，返回未经规范化的真实结果。
func (c *Case) CLI(args []string, rules ...Rule) CLIResult {
	c.t.Helper()
	compiled := c.compile(rules)
	if c.env.runCLI == nil {
		c.fatalf("用例没有配置命令行运行函数")
	}
	ctx, cancel := context.WithTimeout(context.Background(), cliTimeout)
	defer cancel()
	res, err := c.env.runCLI(ctx, args)
	if err != nil {
		c.fatalf("运行命令行 %v: %v", args, err)
	}
	o, err := encodeCLIObs(args, res, compiled, c.env.vars)
	if err != nil {
		c.fatalf("规范化命令行观测 %v: %v", args, err)
	}
	c.obs = append(c.obs, o)
	return res
}

// FileOptions 控制从被测服务取文件时是否记录内容。
type FileOptions struct {
	Content bool
}

// FileResult 是从被测服务取回的文件的真实信息。
type FileResult struct {
	Exists  bool
	Size    int64
	SHA256  string
	Content []byte
}

// File 从被测服务取一个文件并记录观测，remotePath 是官方镜像里的绝对路径（/opt/media/ 下）。
// 文件不存在记成 exists:false，其他取文件失败终止用例。规则作用于文件内容，需要 Content: true；
// 带规则时观测里的大小和哈希按规范化之后的内容算，返回值仍是文件的真实信息。
func (c *Case) File(remotePath string, opt FileOptions, rules ...Rule) FileResult {
	c.t.Helper()
	compiled := c.compile(rules)
	srv := c.needServer()
	if !strings.HasPrefix(remotePath, "/") {
		c.fatalf("File 的远端路径必须是绝对路径，实际是 %q", remotePath)
	}
	if len(compiled) > 0 && !opt.Content {
		c.fatalf("File 带规则时必须设置 FileOptions{Content: true}")
	}
	fr := c.fetchFile(srv, remotePath, opt)
	o, err := encodeFileObs(remotePath, fr, compiled, c.env.vars, c.note)
	if err != nil {
		c.fatalf("规范化文件观测 %s: %v", remotePath, err)
	}
	c.note = ""
	c.obs = append(c.obs, o)
	return fr
}

// fetchFile 把远端文件取到本用例的临时目录并读出信息；远端不存在得到 Exists 为 false 的结果。
func (c *Case) fetchFile(srv Server, remotePath string, opt FileOptions) FileResult {
	c.t.Helper()
	local := filepath.Join(c.t.TempDir(), "remote-file")
	ctx, cancel := context.WithTimeout(context.Background(), fileCopyTimeout)
	defer cancel()
	err := srv.CopyFrom(ctx, remotePath, local)
	if errors.Is(err, ErrRemoteNotExist) {
		return FileResult{}
	}
	if err != nil {
		c.fatalf("取远端文件 %s: %v", remotePath, err)
	}
	fr, err := readLocalFile(local, opt.Content)
	if err != nil {
		c.fatalf("读取远端文件 %s 的副本: %v", remotePath, err)
	}
	return fr
}

// readLocalFile 读取本地文件的大小、sha256，withContent 为真时再带上内容；内容超过上限就报错。
func readLocalFile(path string, withContent bool) (FileResult, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return FileResult{}, err
	}
	sum := sha256.Sum256(data)
	fr := FileResult{Exists: true, Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}
	if withContent {
		if len(data) > maxFileContentBytes {
			return FileResult{}, fmt.Errorf("文件有 %d 字节，超过内容记录上限 %d 字节，去掉 Content 选项只比较大小和哈希", len(data), maxFileContentBytes)
		}
		fr.Content = data
	}
	return fr, nil
}
