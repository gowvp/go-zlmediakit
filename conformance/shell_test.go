package conformance

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios/shellwire"
)

const (
	// shellGoldenDir 是 Shell 对照用例的金样目录（相对 conformance 目录）：每组用例一个子目录，每条用例一个 JSON 文件。
	shellGoldenDir = "../testdata/golden/shell"
	// shellServerNameFile 记录官方版的服务器名（带提交号和构建时间）。会话记录里的服务器名换成占位符，
	// 名字本身只在这里比一次，这样镜像更换时只有这一个文件和用例的金样需要重录。
	shellServerNameFile = "server_name.txt"
	// shellServerPlaceholder 是金样里代替服务器名的占位符。
	shellServerPlaceholder = "{{server}}"
	// shellGoldenFileMode 和 shellGoldenDirMode 是写金样时用的权限。
	shellGoldenFileMode = 0o644
	shellGoldenDirMode  = 0o755

	// shellWait 是等提示符、等连接关闭的兜底时间：事件正常到达时立刻往下走，不会真等这么久。
	shellWait = 15 * time.Second
	// shellQuiet 是「服务端不该有回应」的观察窗口：窗口内一直没有数据才算通过。
	shellQuiet = 500 * time.Millisecond
	// shellHookQuiet 是带 Hook 的用例里同一种窗口：要盖住 Hook 应答的延迟再加上处理时间。
	shellHookQuiet = 1500 * time.Millisecond

	// shellBannerLead 和 shellBanner 是登录横幅里服务器名前后的固定文字：先关闭所有终端属性，名字后面接 " login: "。
	shellBannerLead = "\x1b[0m"
	shellBanner     = " login: "
	// shellPasswordMark 是密码提示的结尾：关闭回显的转义序列。
	shellPasswordMark = "\x1b[8m"
	// shellPromptMark 是命令提示符的结尾。
	shellPromptMark = "# "
	// shellUser 和 shellPassword 是标准登录用的账号。
	shellUser     = "admin"
	shellPassword = "secret"

	// shellHookPath 是 on_shell_login 的回调路径。
	shellHookPath = "/index/hook/on_shell_login"

	// shellPollInterval 和 shellPollTimeout 是等接口状态变化时的轮询间隔和总时限，条件由接口内容判断。
	shellPollInterval = 100 * time.Millisecond
	shellPollTimeout  = 20 * time.Second
	// shellAPITimeout 是单次接口请求的时限。
	shellAPITimeout = 10 * time.Second
)

// shellCase 是一条用例：名字同时是金样文件名，脚本从等登录横幅开始。
type shellCase struct {
	Name  string
	Steps []shellwire.Step
}

// shellHookCall 是 Hook 接收器收到的一次 on_shell_login 请求，易变的字段已换成占位符。
type shellHookCall struct {
	Method      string         `json:"method"`
	Path        string         `json:"path"`
	ContentType string         `json:"content_type"`
	Body        map[string]any `json:"body"`
}

// shellObservation 是一条用例观察到的全部对外现象，同时就是金样文件的内容。
type shellObservation struct {
	// Steps 是 Shell 连接上每一步的收发记录。
	Steps []shellwire.Result `json:"steps"`
	// Hooks 是用例期间收到的 Hook 请求；只有 Hook 用例会设置（零个请求也要设成空切片，才能写进金样）。
	Hooks []shellHookCall `json:"hooks,omitzero"`
	// Extra 放脚本之外观察到的现象，比如踢人之后接口里还剩哪些流。
	Extra map[string]any `json:"extra,omitzero"`
}

// shellStart 启动打开了 Shell 端口的服务。
func shellStart(t *testing.T, opt harness.StartOptions) harness.Server {
	t.Helper()
	opt.EnableShell = true
	return harness.StartServer(t, opt)
}

// shellAddr 返回服务的 Shell 监听地址。
func shellAddr(srv harness.Server) string {
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(srv.Ports().Shell))
}

// shellRecording 判断是不是金样录制模式：只允许对官方版录制。
func shellRecording(t *testing.T) bool {
	t.Helper()
	target, err := harness.TargetFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	rec, err := harness.RecordingEnabled(target)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

// shellEncode 把观察结果编码成金样文本：缩进两格，不转义 <、>、&，末尾带换行。
func shellEncode(t *testing.T, v any) []byte {
	t.Helper()
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// checkShellFile 把 got 和路径上的金样逐字节比较；录制模式下改为写入金样。
func checkShellFile(t *testing.T, path string, got []byte) {
	t.Helper()
	if shellRecording(t) {
		if err := os.MkdirAll(filepath.Dir(path), shellGoldenDirMode); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, shellGoldenFileMode); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取金样 %s: %v\n提示: ZLM_TARGET=oracle ZLM_RECORD=1 go test ./conformance -run 'TestShell'", path, err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("与金样 %s 不一致:\n实际:\n%s\n金样:\n%s", path, got, want)
	}
}

// checkShellCase 把一条用例的观察结果和它的金样比较。
func checkShellCase(t *testing.T, group, name string, obs shellObservation) {
	t.Helper()
	checkShellFile(t, filepath.Join(shellGoldenDir, group, name+".json"), shellEncode(t, obs))
}

// shellServerName 从第一步读到的登录横幅里取出服务器名；读不到横幅就让用例失败。
func shellServerName(t *testing.T, res []shellwire.Result) string {
	t.Helper()
	if len(res) == 0 {
		t.Fatal("脚本没有任何步骤")
	}
	name, ok := strings.CutPrefix(res[0].Recv, shellBannerLead)
	if ok {
		name, ok = strings.CutSuffix(name, shellBanner)
	}
	if !ok {
		t.Fatalf("第一步没有读到登录横幅: %q", res[0].Recv)
	}
	return name
}

// normalizeShell 核对服务器名和金样里的一致，再把记录里的服务器名换成占位符。
func normalizeShell(t *testing.T, res []shellwire.Result) []shellwire.Result {
	t.Helper()
	name := shellServerName(t, res)
	checkShellFile(t, filepath.Join(shellGoldenDir, shellServerNameFile), []byte(name+"\n"))
	out := slices.Clone(res)
	for i := range out {
		out[i].Recv = strings.ReplaceAll(out[i].Recv, name, shellServerPlaceholder)
	}
	return out
}

// runShellCase 连上服务执行一条脚本，返回规整后的观察结果；脚本任何一步失败都让用例失败并带上已观察到的内容。
func runShellCase(t *testing.T, addr string, steps []shellwire.Step, quiet time.Duration) shellObservation {
	t.Helper()
	if len(steps) == 0 || steps[0].Until != shellBanner {
		t.Fatal("脚本必须以等登录横幅开头")
	}
	res, err := shellwire.Run(addr, steps, shellwire.Timing{Wait: shellWait, Quiet: quiet})
	if err != nil {
		t.Fatalf("%v\n已观察到: %+v", err, res)
	}
	return shellObservation{Steps: normalizeShell(t, res)}
}

// runShellCases 逐条执行用例，每条是一个子测试，结果和金样比较；用例之间互不依赖。
func runShellCases(t *testing.T, group, addr string, cases []shellCase) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			checkShellCase(t, group, c.Name, runShellCase(t, addr, c.Steps, shellQuiet))
		})
	}
}

// shellLogin 返回一段标准登录脚本：等横幅、发用户名等密码提示、发密码等命令提示符。
func shellLogin() []shellwire.Step {
	return []shellwire.Step{
		{Until: shellBanner},
		{Send: shellUser + "\r\n", Until: shellPasswordMark},
		{Send: shellPassword + "\r\n", Until: shellPromptMark},
	}
}

// shellAfterLogin 把标准登录和登录之后的步骤接成一条完整脚本。
func shellAfterLogin(steps ...shellwire.Step) []shellwire.Step {
	return append(shellLogin(), steps...)
}

// shellCmd 返回「发一行命令（自动补 CRLF），读到下一个提示符」的一步。
func shellCmd(line string) shellwire.Step {
	return shellwire.Step{Send: line + "\r\n", Until: shellPromptMark}
}

// shellCmds 把若干行命令各变成一步，适合同一条连接上连续试几种写法。
func shellCmds(lines ...string) []shellwire.Step {
	steps := make([]shellwire.Step, len(lines))
	for i, line := range lines {
		steps[i] = shellCmd(line)
	}
	return steps
}

// shellAPI 调一次 HTTP 接口并把响应解析成对象；轮询和准备工作用，不进金样。
func shellAPI(t *testing.T, srv harness.Server, name string, kv ...string) map[string]any {
	t.Helper()
	q := url.Values{"secret": {srv.Secret()}}
	for i := 0; i+1 < len(kv); i += 2 {
		q.Set(kv[i], kv[i+1])
	}
	client := http.Client{Timeout: shellAPITimeout}
	resp, err := client.Get(srv.HTTPBaseURL() + "/index/api/" + name + "?" + q.Encode())
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close() //nolint:errcheck // 尽力清理：只读响应体
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatalf("%s 的响应不是 JSON：%v\n%s", name, err, body)
	}
	return m
}

// shellWaitFor 轮询 cond 直到成立；超过 shellPollTimeout 还不成立就让用例失败，what 说明在等什么。
func shellWaitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(shellPollTimeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(shellPollInterval) // 轮询间隔，不是等结果：条件由接口内容判断，上面有总时限
	}
	t.Fatalf("%v 内没有等到：%s", shellPollTimeout, what)
}

// TestShell_session 登录流程和各命令在一条连接上的表现：横幅、提示符、帮助、未知命令、选项解析、
// 分行规则和 Ctrl+C，全部和官方版金样逐字节一致。
func TestShell_session(t *testing.T) {
	srv := shellStart(t, harness.StartOptions{})
	runShellCases(t, "session", shellAddr(srv), shellSessionCases())
}

// TestShell_requestLimit 缩小 shell.maxReqSize 到 64 后，单次收到的数据加上还没成行的残留达到上限就断开连接。
func TestShell_requestLimit(t *testing.T) {
	srv := shellStart(t, harness.StartOptions{
		ExtraOverlays: []harness.ConfigOverlay{{Section: "shell", Key: "maxReqSize", Value: strconv.Itoa(shellLimit)}},
	})
	runShellCases(t, "limit", shellAddr(srv), shellLimitCases())
}

// shellWideLine 是「宽松上限」用例里发的命令长度：比默认上限 1024 长得多，要是上限没有被放宽，这一行一定会被断开。
const shellWideLine = 2048

// shellLimitOverlay 返回把 shell.maxReqSize 设成 value 的配置覆盖。
func shellLimitOverlay(value string) []harness.ConfigOverlay {
	return []harness.ConfigOverlay{{Section: "shell", Key: "maxReqSize", Value: value}}
}

// TestShell_requestLimitZero shell.maxReqSize=0：任何一次收到的数据都达到上限，第一次收到数据连接就被断开。
func TestShell_requestLimitZero(t *testing.T) {
	srv := shellStart(t, harness.StartOptions{ExtraOverlays: shellLimitOverlay("0")})
	steps := shellSteps(shellBannerOnly(), []shellwire.Step{shellSendClose("a\r\n")})
	checkShellCase(t, "limit", "zero_closes_on_first_data", runShellCase(t, shellAddr(srv), steps, shellQuiet))
}

// TestShell_requestLimitNegative shell.maxReqSize=-5：配置按无符号 32 位整数读，负数回绕成一个很大的值，等于没有上限。
func TestShell_requestLimitNegative(t *testing.T) {
	srv := shellStart(t, harness.StartOptions{ExtraOverlays: shellLimitOverlay("-5")})
	steps := shellAfterLogin(shellCmd(strings.Repeat("a", shellWideLine)))
	checkShellCase(t, "limit", "negative_wraps_to_no_limit", runShellCase(t, shellAddr(srv), steps, shellQuiet))
}

// TestShell_requestLimitReload 运行中用 setServerConfig 改 shell.maxReqSize，已经登录的连接立刻按新上限判断。
func TestShell_requestLimitReload(t *testing.T) {
	srv := shellStart(t, harness.StartOptions{})
	line := strings.Repeat("a", shellLimit+36) + "\r\n"
	steps := shellAfterLogin(
		shellCmd(strings.TrimSuffix(line, "\r\n")),
		shellwire.Step{
			Before: func() { shellSetConfig(t, srv, map[string]string{"shell.maxReqSize": strconv.Itoa(shellLimit)}) },
			Send:   line, Close: true,
		},
	)
	checkShellCase(t, "limit", "reload_applies_to_open_connection", runShellCase(t, shellAddr(srv), steps, shellQuiet))
}

// shellSetConfig 用 setServerConfig 改一批配置项，返回改动前的值（跑完用它恢复）。
func shellSetConfig(t *testing.T, srv harness.Server, kv map[string]string) map[string]string {
	t.Helper()
	old := map[string]string{}
	if len(kv) == 0 {
		return old
	}
	data, _ := shellAPI(t, srv, "getServerConfig")["data"].([]any)
	if len(data) == 0 {
		t.Fatal("getServerConfig 没有返回配置")
	}
	cur, _ := data[0].(map[string]any)
	args := make([]string, 0, len(kv)*2)
	for k, v := range kv {
		old[k], _ = cur[k].(string)
		args = append(args, k, v)
	}
	if code := shellAPI(t, srv, "setServerConfig", args...)["code"]; code != float64(0) {
		t.Fatalf("setServerConfig %v 失败: code=%v", kv, code)
	}
	return old
}

// TestShell_notListeningByDefault shell.port 默认是 0，不监听：连不上，或者连上后收不到登录横幅。
func TestShell_notListeningByDefault(t *testing.T) {
	srv := harness.StartServer(t, harness.StartOptions{})
	s, err := shellwire.Dial(shellAddr(srv))
	if err != nil {
		return
	}
	defer func() {
		_ = s.Close() // 尽力清理：测试结束
	}()
	if got, err := s.ReadUntil(shellBanner, shellQuiet); err == nil {
		t.Fatalf("shell.port=0 时不应该监听，却收到了 %q", got)
	}
}

// shellMediaStreams 是媒体用例里推进服务的两路流：同一个应用下两个流 id，用来验证按流筛选。
var shellMediaStreams = []string{"shellx", "shelly"}

const (
	// shellMediaApp 是 RTP 推流默认进入的应用名。
	shellMediaApp = "rtp"
	// shellMinSchemas 是一路 RTP 推流至少要注册出的协议数（ts、rtsp、rtmp、fmp4）。
	shellMinSchemas = 4
	// shellLimit 是缩小后的 shell.maxReqSize。
	shellLimit = 64
)

// shellIngest 用 UDP 向服务推一路 PS 封装的 H264 流，等它在各协议上都注册出来。
func shellIngest(t *testing.T, srv harness.Server, stream string, ssrc uint32) {
	t.Helper()
	resp := shellAPI(t, srv, "openRtpServer", "port", "0", "stream_id", stream, "tcp_mode", "0")
	port, _ := resp["port"].(float64)
	if port == 0 {
		t.Fatalf("openRtpServer 没有返回端口: %v", resp)
	}
	rtpSend(t, rtpUDPConn(t, int(port)), rtpPackets(t, ssrc), false)
	shellWaitFor(t, "流 "+stream+" 注册出全部协议", func() bool {
		return len(shellMediaList(t, srv, stream)) >= shellMinSchemas
	})
}

// shellMediaList 返回 getMediaList 里某个流（空串表示整个应用）当前的全部条目。
func shellMediaList(t *testing.T, srv harness.Server, stream string) []any {
	t.Helper()
	kv := []string{"app", shellMediaApp}
	if stream != "" {
		kv = append(kv, "stream", stream)
	}
	data, _ := shellAPI(t, srv, "getMediaList", kv...)["data"].([]any)
	return data
}

// shellMediaStreamNames 返回应用下当前还在的流 id（去重后排序）。
func shellMediaStreamNames(t *testing.T, srv harness.Server) []string {
	t.Helper()
	names := []string{}
	for _, item := range shellMediaList(t, srv, "") {
		if m, ok := item.(map[string]any); ok {
			if s, _ := m["stream"].(string); s != "" && !slices.Contains(names, s) {
				names = append(names, s)
			}
		}
	}
	sort.Strings(names)
	return names
}

// sortShellListing 把命令输出里按行排列的条目排序。官方版按哈希表遍历媒体源，顺序由哈希值决定；
// Go 版的遍历顺序固定，所以比较前统一排序，只比较条目的集合和格式。
func sortShellListing(recv string) string {
	prompt := shellUser + "@" + shellServerPlaceholder
	i := strings.LastIndex(recv, prompt)
	if i <= 0 {
		return recv
	}
	lines := strings.SplitAfter(recv[:i], "\r\n")
	sort.Strings(lines)
	return strings.Join(lines, "") + recv[i:]
}

// TestShell_media media 命令列出和筛选媒体源；筛选条件写在命令行里，不匹配时没有输出。
func TestShell_media(t *testing.T) {
	srv := shellStart(t, harness.StartOptions{})
	for i, stream := range shellMediaStreams {
		shellIngest(t, srv, stream, uint32(0x5101+i))
	}
	for _, c := range shellMediaCases() {
		t.Run(c.Name, func(t *testing.T) {
			obs := runShellCase(t, shellAddr(srv), c.Steps, shellQuiet)
			for i := range obs.Steps {
				obs.Steps[i].Recv = sortShellListing(obs.Steps[i].Recv)
			}
			checkShellCase(t, "media", c.Name, obs)
		})
	}
}

// TestShell_mediaKick media -k 按筛选条件踢掉媒体源：命令本身只回提示符，被踢的流在各协议上都消失，其他流不受影响。
func TestShell_mediaKick(t *testing.T) {
	srv := shellStart(t, harness.StartOptions{})
	for i, stream := range shellMediaStreams {
		shellIngest(t, srv, stream, uint32(0x5201+i))
	}
	steps := shellAfterLogin(shellCmd("media -k -s nomatch"), shellCmd("media -k -S rtmp -a rtp -s shelly"))
	obs := runShellCase(t, shellAddr(srv), steps, shellQuiet)
	shellWaitFor(t, "被踢的流从列表里消失", func() bool { return len(shellMediaList(t, srv, "shelly")) == 0 })
	obs.Extra = map[string]any{"streams_after_kick": shellMediaStreamNames(t, srv)}
	checkShellCase(t, "media", "kick_by_filter", obs)
}

// shellSessionEntries 返回 getAllSession 里类型是 Shell 会话的条目。
func shellSessionEntries(t *testing.T, srv harness.Server) []map[string]any {
	t.Helper()
	var out []map[string]any
	data, _ := shellAPI(t, srv, "getAllSession")["data"].([]any)
	for _, item := range data {
		if m, ok := item.(map[string]any); ok && m["typeid"] == "mediakit::ShellSession" {
			out = append(out, m)
		}
	}
	return out
}

// shellIDPattern 是会话 id 的格式：自增序号加连字符再加套接字描述符。
var shellIDPattern = regexp.MustCompile(`^[0-9]+-[0-9-]+$`)

// shellSessionFacts 把 getAllSession 里的一条 Shell 会话整理成金样里的事实：类型、id 的格式、本端端口是不是 Shell 端口。
func shellSessionFacts(srv harness.Server, entry map[string]any) map[string]any {
	id, _ := entry["id"].(string)
	return map[string]any{
		"type":             entry["type"],
		"typeid":           entry["typeid"],
		"id_shape_ok":      shellIDPattern.MatchString(id),
		"identifier_is_id": entry["identifier"] == id,
		"local_port_ok":    entry["local_port"] == float64(srv.Ports().Shell),
	}
}

// shellOpenSession 连上 Shell 服务，等到横幅，再等它出现在 getAllSession 里；返回连接和那条会话。
func shellOpenSession(t *testing.T, srv harness.Server) (*shellwire.Session, map[string]any) {
	t.Helper()
	s, err := shellwire.Dial(shellAddr(srv))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = s.Close() // 尽力清理：测试结束
	})
	if _, err := s.ReadUntil(shellBanner, shellWait); err != nil {
		t.Fatal(err)
	}
	var entries []map[string]any
	shellWaitFor(t, "getAllSession 里出现 Shell 会话", func() bool {
		entries = shellSessionEntries(t, srv)
		return len(entries) == 1
	})
	return s, entries[0]
}

// TestShell_sessionRegistry Shell 连接出现在 getAllSession 里，用 kick_session 能踢掉，断开后条目消失。
func TestShell_sessionRegistry(t *testing.T) {
	srv := shellStart(t, harness.StartOptions{})
	s, entry := shellOpenSession(t, srv)
	extra := shellSessionFacts(srv, entry)
	id, _ := entry["id"].(string)
	extra["kick_response"] = shellAPI(t, srv, "kick_session", "id", id)
	_, closeErr := s.ReadToClose(shellWait)
	extra["client_sees_close"] = closeErr == nil
	shellWaitFor(t, "被踢的会话从 getAllSession 里消失", func() bool { return len(shellSessionEntries(t, srv)) == 0 })
	extra["sessions_after_kick"] = len(shellSessionEntries(t, srv))
	extra["kick_again_response"] = shellAPI(t, srv, "kick_session", "id", id)
	checkShellCase(t, "session_registry", "listed_and_kicked", shellObservation{Steps: []shellwire.Result{}, Extra: extra})
}

// TestShell_clientReset 客户端用 RST 强行断开（登录到一半），会话从列表里消失，服务照常接受新的登录。
func TestShell_clientReset(t *testing.T) {
	srv := shellStart(t, harness.StartOptions{})
	s, _ := shellOpenSession(t, srv) // 尽力清理：单测无需保留会话连接ID
	if err := s.Write([]byte("adm")); err != nil {
		t.Fatal(err)
	}
	if err := s.Reset(); err != nil {
		t.Fatal(err)
	}
	shellWaitFor(t, "被重置的会话从 getAllSession 里消失", func() bool { return len(shellSessionEntries(t, srv)) == 0 })
	obs := runShellCase(t, shellAddr(srv), shellLogin(), shellQuiet)
	checkShellCase(t, "session_registry", "login_after_client_reset", obs)
}

// TestShell_reconnectAfterExit exit 之后连接被关闭，重新连接可以重新登录，两次会话互不影响。
func TestShell_reconnectAfterExit(t *testing.T) {
	srv := shellStart(t, harness.StartOptions{})
	first := runShellCase(t, shellAddr(srv), shellAfterLogin(shellSendClose("exit\r\n")), shellQuiet)
	second := runShellCase(t, shellAddr(srv), shellLogin(), shellQuiet)
	checkShellCase(t, "session", "reconnect_after_exit", shellObservation{Steps: append(first.Steps, second.Steps...)})
}

// shellConcurrency 是并发用例里同时登录的会话数。
const shellConcurrency = 8

// TestShell_concurrentSessions 多个会话同时登录并执行命令，每个会话都得到和单个会话完全一样的输出，互不串扰。
func TestShell_concurrentSessions(t *testing.T) {
	srv := shellStart(t, harness.StartOptions{})
	steps := shellAfterLogin(shellCmd("help"), shellCmd("foo"))
	results := make([][]shellwire.Result, shellConcurrency)
	errs := make([]error, shellConcurrency)
	var wg sync.WaitGroup
	for i := range results {
		wg.Go(func() {
			results[i], errs[i] = shellwire.Run(shellAddr(srv), steps, shellwire.Timing{Wait: shellWait, Quiet: shellQuiet})
		})
	}
	wg.Wait()
	for i := range results {
		if errs[i] != nil {
			t.Fatalf("第 %d 个会话失败: %v\n已观察到: %+v", i, errs[i], results[i])
		}
		checkShellCase(t, "session", "concurrent_sessions", shellObservation{Steps: normalizeShell(t, results[i])})
	}
}

// TestShell_sessionRegistryClientClose 客户端自己断开后，会话条目也会从 getAllSession 里消失。
func TestShell_sessionRegistryClientClose(t *testing.T) {
	srv := shellStart(t, harness.StartOptions{})
	s, _ := shellOpenSession(t, srv) // 尽力清理：单测无需保留会话连接ID
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	shellWaitFor(t, "断开的会话从 getAllSession 里消失", func() bool { return len(shellSessionEntries(t, srv)) == 0 })
}
