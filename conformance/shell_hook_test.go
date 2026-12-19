package conformance

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios/shellwire"
)

const (
	// shellHookTimeoutSec 是 hook.timeoutSec：缩短到 1 秒，慢应答的用例才不用等十秒。
	shellHookTimeoutSec = "1"
	// shellHookRetryDelaySec 是 hook.retry_delay：缩短到 0.2 秒，需要重试的失败很快就能走完。
	shellHookRetryDelaySec = "0.2"
	// shellHookSlowDelay 是「应答太慢」用例里接收器应答前的等待，要明显长于 shellHookTimeoutSec。
	shellHookSlowDelay = 3 * time.Second
	// shellHookTypeAheadDelay 是「提前输入」用例里接收器应答前的等待：要长到让后面的输入先到达服务端。
	shellHookTypeAheadDelay = 300 * time.Millisecond
	// shellHookGoneDelay 是「客户端断开后接收器才应答」用例里的应答延迟：比 Shell 连接断开得晚，又短于观察窗口。
	shellHookGoneDelay = 600 * time.Millisecond
	// shellRefusedURL 指向本机 1 号端口，没有任何服务监听，从哪个网络环境访问都会被拒绝连接。
	shellRefusedURL = "http://127.0.0.1:1/index/hook/on_shell_login"
	// shellTypeAheadLines 是「大量提前输入」用例里紧跟在用户名后面的行数：比任何小队列能放下的都多，
	// 官方版对每一行各发一次 Hook 请求，这里要全部发出、全部收到结果。
	shellTypeAheadLines = 20
)

// shellHookCase 是一条带 Hook 的用例：开始前给接收器设的应答、跑用例期间临时改的配置、以及登录脚本。
type shellHookCase struct {
	Name    string
	Handler harness.HookHandler
	Config  map[string]string
	Steps   func(hs *harness.HookServer) []shellwire.Step

	// Concurrent 表示同一时刻有多个 Hook 请求在途：它们到达接收器的先后不固定（官方版的请求是各自异步发出的），
	// 所以记录时按 passwd 排序，hook_index 的先后也不比较，只核对是互不相同的整数，金样里写成占位符。
	Concurrent bool
}

// shellHookReply 生成接收器的一条应答：状态码加 JSON 正文，应答后断开连接。
func shellHookReply(status int, body string) harness.HookHandler {
	return harness.HookHandler{
		StatusCode: status,
		Headers:    []harness.Header{{Name: "Content-Type", Value: "application/json"}, {Name: "Connection", Value: "close"}},
		Body:       []byte(body),
	}
}

// shellHookOK 是业务服务放行时的应答。
func shellHookOK() harness.HookHandler {
	return shellHookReply(200, `{"code":0,"msg":"success"}`)
}

// shellPlainLogin 是不用接收器的登录脚本。
func shellPlainLogin(*harness.HookServer) []shellwire.Step {
	return shellLogin()
}

// shellFailedLogin 是登录被拒绝的脚本：发了用户名和密码，等到的是再次输入密码的提示。
func shellFailedLogin(*harness.HookServer) []shellwire.Step {
	return shellSteps(shellBannerOnly(), []shellwire.Step{
		{Send: shellUser + "\r\n", Until: shellPasswordMark},
		{Send: shellPassword + "\r\n", Until: shellPasswordMark},
	})
}

// shellRejectThenAccept 先被拒绝，业务服务改成放行后在同一条连接上重新输入密码就能登录。
func shellRejectThenAccept(hs *harness.HookServer) []shellwire.Step {
	return shellSteps(shellFailedLogin(hs), []shellwire.Step{
		{Before: func() { hs.SetHandler(shellHookPath, shellHookOK()) }, Send: "again\r\n", Until: shellPromptMark},
	})
}

// shellSpecialCharsLogin 用户名和密码里带 JSON 要转义的字符和中文，Hook 请求体里要原样还原。
func shellSpecialCharsLogin(*harness.HookServer) []shellwire.Step {
	return shellSteps(shellBannerOnly(), []shellwire.Step{
		{Send: "张三\"\\<&>\r\n", Until: shellPasswordMark},
		{Send: "密\"码\\ \u00e9 <&>\r\n", Until: shellPromptMark},
	})
}

// shellTypeAheadLogin 用户名、密码和下一条命令一次写完：Hook 还没应答时，后面的行已经被当成新的密码处理。
func shellTypeAheadLogin(*harness.HookServer) []shellwire.Step {
	return shellSteps(shellBannerOnly(), []shellwire.Step{shellSend("admin\r\nsecret\r\nhelp\r\n")})
}

// shellManyTypeAheadLogin 用户名后面一次写入 shellTypeAheadLines 行，每一行都被当成口令各问一次 Hook；
// 口令各不相同（pw00、pw01……），记录时按口令排序就能稳定比较。
func shellManyTypeAheadLogin(*harness.HookServer) []shellwire.Step {
	var data strings.Builder
	data.WriteString(shellUser + "\r\n")
	for i := range shellTypeAheadLines {
		fmt.Fprintf(&data, "pw%02d\r\n", i)
	}
	return shellSteps(shellBannerOnly(), []shellwire.Step{shellSend(data.String())})
}

// shellHookCases 是 on_shell_login 的用例：放行、各种拒绝和失败的文字、重试次数、特殊字符、关闭 Hook 的两种方式。
func shellHookCases() []shellHookCase {
	slow := shellHookOK()
	slow.Delay = shellHookSlowDelay
	typeAhead := shellHookOK()
	typeAhead.Delay = shellHookTypeAheadDelay
	return []shellHookCase{
		{Name: "accept", Handler: shellHookOK(), Steps: shellPlainLogin},
		{Name: "reject_then_accept", Handler: shellHookReply(200, `{"code":-1,"msg":"denied"}`), Steps: shellRejectThenAccept},
		{Name: "reject_without_msg", Handler: shellHookReply(200, `{"code":5}`), Steps: shellFailedLogin},
		{Name: "bad_http_status_is_retried", Handler: shellHookReply(500, "oops"), Steps: shellFailedLogin},
		{Name: "body_is_not_json_is_retried", Handler: shellHookReply(200, "not json"), Steps: shellFailedLogin},
		{Name: "code_is_not_integer_is_retried", Handler: shellHookReply(200, `{"code":"0"}`), Steps: shellFailedLogin},
		{Name: "slow_reply_times_out_and_is_retried", Handler: slow, Steps: shellFailedLogin},
		{
			Name: "connection_refused_is_retried", Handler: shellHookOK(), Steps: shellFailedLogin,
			Config: map[string]string{"hook.on_shell_login": shellRefusedURL},
		},
		{Name: "credentials_with_special_characters", Handler: shellHookOK(), Steps: shellSpecialCharsLogin},
		{Name: "type_ahead_while_hook_pending", Handler: typeAhead, Steps: shellTypeAheadLogin, Concurrent: true},
		{Name: "type_ahead_many_lines", Handler: typeAhead, Steps: shellManyTypeAheadLogin, Concurrent: true},
		{
			Name: "empty_url_skips_hook", Handler: shellHookReply(200, `{"code":-1}`), Steps: shellPlainLogin,
			Config: map[string]string{"hook.on_shell_login": ""},
		},
		{
			Name: "hook_disabled_skips_hook", Handler: shellHookReply(200, `{"code":-1}`), Steps: shellPlainLogin,
			Config: map[string]string{"hook.enable": "0"},
		},
	}
}

// shellHookVolatile 是 Hook 请求体里随运行变化的字段：值的格式固定，具体数值换成占位符。
var shellHookVolatile = map[string]struct {
	pattern     *regexp.Regexp
	placeholder string
}{
	"ip":   {regexp.MustCompile(`^[0-9a-fA-F:.]+$`), "{{ip}}"},
	"port": {regexp.MustCompile(`^[0-9]+$`), "{{port}}"},
	"id":   {regexp.MustCompile(`^[0-9]+-[0-9-]+$`), "{{id}}"},
}

// normalizeShellHookBody 把请求体里随运行变化的字段换成占位符（先核对格式）；
// hook_index 换成「相对这条用例第一个请求的偏移」，这样重试时每次加一的规律保留，又不依赖用例的执行顺序。
func normalizeShellHookBody(t *testing.T, body map[string]any, firstIndex *int64) {
	t.Helper()
	for key, v := range shellHookVolatile {
		if cur, ok := body[key]; ok {
			if !v.pattern.MatchString(fmt.Sprint(cur)) {
				t.Fatalf("Hook 请求体里 %s=%v 的格式不对", key, cur)
			}
			body[key] = v.placeholder
		}
	}
	idx, ok := body["hook_index"].(float64)
	if !ok {
		return
	}
	if *firstIndex < 0 {
		*firstIndex = int64(idx)
	}
	body["hook_index"] = int64(idx) - *firstIndex
}

// maskConcurrentShellHookIndex 用在同时有多个请求在途的用例里：hook_index 只核对是互不相同的整数，
// 然后换成占位符（它们的先后取决于调度，不是要比较的行为）。
func maskConcurrentShellHookIndex(t *testing.T, body map[string]any, seen map[float64]bool) {
	t.Helper()
	idx, ok := body["hook_index"].(float64)
	if !ok || seen[idx] {
		t.Fatalf("Hook 请求体里 hook_index=%v 不是整数或和别的请求重复", body["hook_index"])
	}
	seen[idx] = true
	body["hook_index"] = "{{index}}"
}

// shellHookCalls 把接收器收到的请求规整成可写进金样的形式；没有请求时返回空切片（不是 nil），金样里要写出「一个都没有」。
// concurrent 为真时多个请求同时在途，到达的先后不固定，所以按 passwd 排序再写，hook_index 只核对互不相同。
func shellHookCalls(t *testing.T, calls []harness.HookCall, concurrent bool) []shellHookCall {
	t.Helper()
	out := []shellHookCall{}
	firstIndex := int64(-1)
	seen := map[float64]bool{}
	for _, c := range calls {
		var body map[string]any
		if err := json.Unmarshal(c.Body, &body); err != nil {
			t.Fatalf("Hook 请求体不是 JSON: %v\n%s", err, c.Body)
		}
		if concurrent {
			maskConcurrentShellHookIndex(t, body, seen)
		}
		normalizeShellHookBody(t, body, &firstIndex)
		out = append(out, shellHookCall{Method: c.Method, Path: c.Path(), ContentType: shellHeader(c, "Content-Type"), Body: body})
	}
	if concurrent {
		slices.SortFunc(out, func(a, b shellHookCall) int {
			return strings.Compare(fmt.Sprint(a.Body["passwd"]), fmt.Sprint(b.Body["passwd"]))
		})
	}
	return out
}

// shellHeader 按名字（不分大小写）取请求头的值，没有返回空串。
func shellHeader(c harness.HookCall, name string) string {
	for _, h := range c.Headers {
		if strings.EqualFold(h.Name, name) {
			return h.Value
		}
	}
	return ""
}

// runShellHookCase 给接收器设好应答、临时改配置，跑完脚本后恢复配置，返回脚本记录加上这期间收到的 Hook 请求。
func runShellHookCase(t *testing.T, srv harness.Server, hs *harness.HookServer, c shellHookCase) shellObservation {
	t.Helper()
	hs.SetHandler(shellHookPath, c.Handler)
	if len(c.Config) > 0 {
		old := shellSetConfig(t, srv, c.Config)
		defer shellSetConfig(t, srv, old)
	}
	before := len(hs.Records())
	obs := runShellCase(t, shellAddr(srv), c.Steps(hs), shellHookQuiet)
	obs.Hooks = shellHookCalls(t, hs.Records()[before:], c.Concurrent)
	return obs
}

// shellStartWithHook 启动接收器和只回调 on_shell_login 的服务：超时和重试间隔缩短，失败的用例不用等太久。
func shellStartWithHook(t *testing.T) (harness.Server, *harness.HookServer) {
	t.Helper()
	hs := harness.StartHookServer(t)
	srv := shellStart(t, harness.StartOptions{
		Hook:      hs,
		HookNames: []string{"on_shell_login"},
		ExtraOverlays: []harness.ConfigOverlay{
			{Section: "hook", Key: "timeoutSec", Value: shellHookTimeoutSec},
			{Section: "hook", Key: "retry_delay", Value: shellHookRetryDelaySec},
		},
	})
	return srv, hs
}

// TestShell_hook 登录时向 on_shell_login 询问：放行、拒绝、网络失败、重试次数和请求体都和官方版金样一致；
// 拒绝后可以在同一条连接上重输密码；URL 为空或 hook.enable=0 时不发请求，直接放行。
func TestShell_hook(t *testing.T) {
	srv, hs := shellStartWithHook(t)
	for _, c := range shellHookCases() {
		t.Run(c.Name, func(t *testing.T) {
			checkShellCase(t, "hook", c.Name, runShellHookCase(t, srv, hs, c))
		})
	}
}

// TestShell_hookClientGoneWhilePending 客户端发完口令就断开，Hook 的应答到达时会话已经不在了：
// 服务不能出问题，之后的新登录照常成功，窗口期内也没有多余的输出。
func TestShell_hookClientGoneWhilePending(t *testing.T) {
	srv, hs := shellStartWithHook(t)
	slow := shellHookOK()
	slow.Delay = shellHookGoneDelay
	hs.SetHandler(shellHookPath, slow)
	gone := shellSteps(shellBannerOnly(), []shellwire.Step{
		{Send: shellUser + "\r\n", Until: shellPasswordMark}, {Send: shellPassword + "\r\n"},
	})
	if _, err := shellwire.Run(shellAddr(srv), gone, shellwire.Timing{Wait: shellWait, Quiet: shellQuiet}); err != nil {
		t.Fatal(err)
	}
	if _, err := hs.WaitFor(shellHookPath, 1, shellWait); err != nil {
		t.Fatal(err)
	}
	hs.SetHandler(shellHookPath, shellHookOK())
	obs := runShellCase(t, shellAddr(srv), shellAfterLogin(shellSend(""), shellCmd("help")), shellHookQuiet)
	obs.Hooks = shellHookCalls(t, hs.Records(), false)
	checkShellCase(t, "hook", "client_gone_while_pending", obs)
}
