package conformance

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/tools/apidiff"
)

// 本文件是 api-diff 驱动的单元测试：不需要 Docker，也不需要运行中的 MediaServer，默认 `go test ./...` 就会跑。

// TestCasesInGroup 验证按范围分用例：会改状态的归 mutating，其余归 readonly，顺序不变。
func TestCasesInGroup(t *testing.T) {
	cases := []apidiff.Case{{Name: "auth/a"}, {Name: "style/get", Mutates: true}, {Name: "missing/x"}, {Name: "repeat/normal", Mutates: true}}
	names := func(cs []apidiff.Case) []string {
		var out []string
		for _, c := range cs {
			out = append(out, c.Name)
		}
		return out
	}
	if got := names(casesInGroup(cases, apidiff.GroupReadonly)); !slices.Equal(got, []string{"auth/a", "missing/x"}) {
		t.Errorf("readonly = %v", got)
	}
	if got := names(casesInGroup(cases, apidiff.GroupMutating)); !slices.Equal(got, []string{"style/get", "repeat/normal"}) {
		t.Errorf("mutating = %v", got)
	}
	if got := casesInGroup(nil, apidiff.GroupMutating); len(got) != 0 {
		t.Errorf("空输入应返回空: %v", got)
	}
}

// TestMutatesText 验证 CaseOptions.Mutates 的文字：只读范围为空，会改状态的范围优先用规格表里的说明，没写说明时用通用说明。
func TestMutatesText(t *testing.T) {
	withText := apidiff.API{Name: "a", Mutates: "删除录像"}
	without := apidiff.API{Name: "b"}
	if got := mutatesText(withText, apidiff.GroupReadonly); got != "" {
		t.Errorf("只读范围应为空，实际 %q", got)
	}
	if got := mutatesText(withText, apidiff.GroupMutating); got != "删除录像" {
		t.Errorf("实际 %q", got)
	}
	if got := mutatesText(without, apidiff.GroupMutating); got == "" {
		t.Error("没写说明时也必须非空，否则外部服务上的开关会失效")
	}
}

// TestAPIDiffRequest 验证用例转成测试台请求：方法、目标、头、体原样带上，并设置较长的超时。
func TestAPIDiffRequest(t *testing.T) {
	c := apidiff.Case{
		Method: "POST", Target: "/index/api/x?secret={{secret}}", Body: `{"a":1}`,
		Headers: []apidiff.Header{{Name: "Content-Type", Value: "application/json"}},
	}
	req := apiDiffRequest(c)
	if req.Method != "POST" || req.Target != c.Target || string(req.Body) != c.Body || req.Timeout != apiDiffRequestTimeout {
		t.Errorf("请求 = %+v", req)
	}
	if len(req.Headers) != 1 || req.Headers[0] != (harness.Header{Name: "Content-Type", Value: "application/json"}) {
		t.Errorf("头 = %+v", req.Headers)
	}
	if got := apiDiffRequest(apidiff.Case{Method: "GET", Target: "/x"}); len(got.Headers) != 0 || len(got.Body) != 0 {
		t.Errorf("没有头和体的用例应转成没有头和体的请求: %+v", got)
	}
}

// TestAPIDiffRules_byFlags 验证规则按用例标志汇总：SetCookie 和 CookieBody 加必须命中的规则，
// MaybeCookie 加允许不命中的规则，不执行处理体的用例不加命名规则集，执行的用例才加。
func TestAPIDiffRules_byFlags(t *testing.T) {
	api := apidiff.API{Name: "openRtpServer", Rules: []string{"rtp_port"}}
	rejected, err := apiDiffRules(api, apidiff.Case{SetCookie: true, CookieBody: true})
	if err != nil || len(rejected) != 3 || slices.ContainsFunc(rejected, func(r harness.Rule) bool { return r.Optional }) {
		t.Fatalf("鉴权失败: %v %v", rejected, err)
	}
	maybe, err := apiDiffRules(api, apidiff.Case{MaybeCookie: true})
	if err != nil || len(maybe) != 2 || slices.ContainsFunc(maybe, func(r harness.Rule) bool { return !r.Optional }) {
		t.Fatalf("可能带 cookie: %v %v", maybe, err)
	}
	none, err := apiDiffRules(api, apidiff.Case{})
	if err != nil || len(none) != 0 {
		t.Fatalf("不执行也没有标志应没有规则: %v %v", none, err)
	}
	exec, err := apiDiffRules(api, apidiff.Case{Executes: true})
	if err != nil || len(exec) != 1 || exec[0].Tag != "rtp_port" || !exec[0].Optional {
		t.Fatalf("执行处理体应加命名规则集: %v %v", exec, err)
	}
}

// TestAPIDiffRules_unknownRuleSet 验证规格表里写了不存在的规则集名字时报错，并列出可选的名字。
func TestAPIDiffRules_unknownRuleSet(t *testing.T) {
	_, err := apiDiffRules(apidiff.API{Name: "x", Rules: []string{"no_such_set"}}, apidiff.Case{Executes: true})
	if err == nil || !strings.Contains(err.Error(), `"no_such_set"`) || !strings.Contains(err.Error(), "webrtc_location") {
		t.Fatalf("错误 = %v", err)
	}
}

// TestAPIDiffRuleSets_wellFormed 验证每个命名规则集都存在、非空，每条规则写了原因并标为允许不命中；
// 未登记的名字不存在。
func TestAPIDiffRuleSets_wellFormed(t *testing.T) {
	for _, name := range apiDiffRuleSets {
		rules, ok := apiDiffRuleSet(name)
		if !ok || len(rules) == 0 {
			t.Errorf("规则集 %s 不存在或为空", name)
		}
		for _, r := range rules {
			if strings.TrimSpace(r.Reason) == "" || !r.Optional {
				t.Errorf("规则集 %s 里有规则缺原因或没标 Optional: %+v", name, r)
			}
		}
	}
	if _, ok := apiDiffRuleSet("nope"); ok {
		t.Error("不存在的规则集名字应返回 false")
	}
	if !slices.IsSorted(apiDiffRuleSets) {
		t.Errorf("apiDiffRuleSets 应按字母序排列: %v", apiDiffRuleSets)
	}
}

// TestAPIDiffServerConfigRules_hookHost 验证 getServerConfig 的规则集带有圈出 Hook 地址 host:port 的规则：
// 官方版回显 host.docker.internal 加随机端口，Go 版回显 127.0.0.1 加随机端口，都只圈出 host:port；
// 没配 Hook（值为空）或路径不是 /index/hook/on_server_started 时不命中，整个体照原样比对。
func TestAPIDiffServerConfigRules_hookHost(t *testing.T) {
	rules, ok := apiDiffRuleSet("server_config")
	if !ok {
		t.Fatal("缺少 server_config 规则集")
	}
	i := slices.IndexFunc(rules, func(r harness.Rule) bool { return r.Regex != "" })
	if i < 0 || rules[i].Equals != "{{hook.host}}" || !rules[i].Optional {
		t.Fatalf("没有找到圈出 Hook 地址的规则: %+v", rules)
	}
	re := regexp.MustCompile(rules[i].Regex)
	cases := []struct{ name, body, want string }{
		{"官方版", `"hook.on_server_started" : "http://host.docker.internal:50484/index/hook/on_server_started",`, "host.docker.internal:50484"},
		{"Go 版", `"hook.on_server_started" : "http://127.0.0.1:61000/index/hook/on_server_started",`, "127.0.0.1:61000"},
		{"没配 Hook", `"hook.on_server_started" : "",`, ""},
		{"路径不同", `"hook.on_server_started" : "http://h:1/other/on_server_started",`, ""},
		{"别的钩子", `"hook.on_play" : "http://h:1/index/hook/on_server_started",`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := re.FindStringSubmatch(tc.body)
			if tc.want == "" {
				if m != nil {
					t.Fatalf("不应命中，实际 %q", m)
				}
				return
			}
			if m == nil || m[1] != tc.want {
				t.Fatalf("圈出的 host:port = %q，期望 %q", m, tc.want)
			}
		})
	}
}

// TestAPIDiffRuleSets_matchCommittedSpec 验证规格表里用到的规则集名字都已实现，已实现的规则集都被某个接口用到（没有死规则集）。
func TestAPIDiffRuleSets_matchCommittedSpec(t *testing.T) {
	plan := loadAPIDiffPlan(t)
	used := map[string]bool{}
	for _, api := range plan.spec.APIs {
		for _, name := range api.Rules {
			used[name] = true
			if _, ok := apiDiffRuleSet(name); !ok {
				t.Errorf("接口 %s 用了没有实现的规则集 %s", api.Name, name)
			}
		}
	}
	for _, name := range apiDiffRuleSets {
		if !used[name] {
			t.Errorf("规则集 %s 没有任何接口使用", name)
		}
	}
}

// TestAPIDiffRulesForCommittedSpec 验证规格表生成的全部用例都能算出规则，不会因为规则集名字不对在跑起来后才暴露。
func TestAPIDiffRulesForCommittedSpec(t *testing.T) {
	plan := loadAPIDiffPlan(t)
	total := 0
	for _, api := range plan.spec.APIs {
		cases, err := api.Cases()
		if err != nil {
			t.Fatalf("%s: %v", api.Name, err)
		}
		for _, c := range cases {
			total++
			if _, err := apiDiffRules(api, c); err != nil {
				t.Errorf("%s %s: %v", api.Name, c.Name, err)
			}
		}
	}
	if total < 74*6 {
		t.Errorf("用例总数 %d 少于 74 个接口各 6 条", total)
	}
}

// TestPendingSkipText 验证待实现的跳过文字和测试台 PendingGo 的格式一致，报告工具靠同一个正则识别它。
func TestPendingSkipText(t *testing.T) {
	text := pendingSkipText(apidiff.Owner{Card: "ZLM-57", Pending: "实现 version 后删除"})
	if text != "Go 版待实现 (ZLM-57): 实现 version 后删除" {
		t.Errorf("文字 = %q", text)
	}
	rep, err := apidiff.ParseTestJSON(strings.NewReader(
		`{"Action":"output","Test":"TestAPIDiff/readonly/version","Output":"    x.go:1: ` + text + `\n"}` + "\n" +
			`{"Action":"skip","Test":"TestAPIDiff/readonly/version"}` + "\n"))
	if err != nil || len(rep.Rows) != 1 || rep.Rows[0].Outcome != apidiff.OutcomePending || rep.Rows[0].Card != "ZLM-57" {
		t.Errorf("报告工具没有识别出待实现: %+v %v", rep, err)
	}
}

// TestProbeDecision 验证探测决策表：不是占位响应照常跑；占位且登记待实现就跳过；占位却登记已实现就报登记过期。
func TestProbeDecision(t *testing.T) {
	api := apidiff.API{Name: "version", Path: "/index/api/version"}
	pending := apidiff.Owner{Card: "ZLM-57", Pending: "实现后删除"}
	done := apidiff.Owner{Card: "ZLM-57"}
	if skip, err := probeDecision(api, pending, "h:1", false); skip != "" || err != nil {
		t.Errorf("已实现的真实响应应照常跑: %q %v", skip, err)
	}
	if skip, err := probeDecision(api, done, "h:1", false); skip != "" || err != nil {
		t.Errorf("登记已实现且真实响应应照常跑: %q %v", skip, err)
	}
	if skip, err := probeDecision(api, pending, "h:1", true); err != nil || skip != "Go 版待实现 (ZLM-57): 实现后删除" {
		t.Errorf("占位且待实现应跳过: %q %v", skip, err)
	}
	_, err := probeDecision(api, done, "h:1", true)
	if err == nil || !strings.Contains(err.Error(), "登记说 version 已实现") || !strings.Contains(err.Error(), "h:1") {
		t.Errorf("占位却登记已实现应报错: %v", err)
	}
}

// TestOwnerProblem 验证负责卡登记和探测结果的一致性判断，永不做以外的四种组合各一例。
func TestOwnerProblem(t *testing.T) {
	pending := apidiff.Owner{Card: "ZLM-57", Pending: "x"}
	done := apidiff.Owner{Card: "ZLM-57"}
	if got := ownerProblem("a", pending, true); got != "" {
		t.Errorf("待实现且返回占位应一致: %q", got)
	}
	if got := ownerProblem("a", done, false); got != "" {
		t.Errorf("已实现且不是占位应一致: %q", got)
	}
	if got := ownerProblem("a", pending, false); !strings.Contains(got, "a 登记为待实现（ZLM-57）") {
		t.Errorf("待实现但已不是占位: %q", got)
	}
	if got := ownerProblem("a", done, true); !strings.Contains(got, "a 登记为已实现") {
		t.Errorf("已实现但还是占位: %q", got)
	}
}

// probeServer 启动一个返回固定状态码和响应体的测试服务，返回它的 host:port，并记录收到的请求。
func probeServer(t *testing.T, status int, body string, seen *[]*http.Request) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*seen = append(*seen, r)
		w.WriteHeader(status)
		if _, err := w.Write([]byte(body)); err != nil {
			t.Errorf("写响应: %v", err)
		}
	}))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}

// TestProbeNotImplemented 验证探测：占位响应返回真；官方版风格的错误、非 JSON、非 200 状态都返回假；
// 请求是不带 secret 的 GET。
func TestProbeNotImplemented(t *testing.T) {
	placeholder := `{"code":-1,"msg":"go-zlm: not implemented yet: /index/api/x"}`
	tests := []struct {
		name   string
		status int
		body   string
		want   bool
	}{
		{"占位响应", 200, placeholder, true},
		{"占位响应带别的状态码", 501, placeholder, true},
		{"未登录的正常错误", 200, `{"code":-100,"msg":"Please login first"}`, false},
		{"别的 -1 错误", 200, `{"code":-1,"msg":"connection refused"}`, false},
		{"不是 JSON", 404, "not found", false},
		{"空响应体", 200, "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var seen []*http.Request
			addr := probeServer(t, tc.status, tc.body, &seen)
			got, err := probeNotImplemented(context.Background(), addr, "/index/api/x")
			if err != nil || got != tc.want {
				t.Fatalf("got=%v err=%v，期望 %v", got, err, tc.want)
			}
			if len(seen) != 1 || seen[0].Method != "GET" || seen[0].URL.Path != "/index/api/x" || seen[0].URL.RawQuery != "" {
				t.Errorf("探测请求应是不带任何参数的 GET: %+v", seen)
			}
		})
	}
}

// TestProbeNotImplemented_errors 验证探测的错误路径：连不上、地址非法、上下文已取消都返回错误，不会误判成待实现。
func TestProbeNotImplemented_errors(t *testing.T) {
	var seen []*http.Request
	addr := probeServer(t, 200, "{}", &seen)
	srv := httptest.NewServer(http.NotFoundHandler())
	closed := strings.TrimPrefix(srv.URL, "http://") // 先拿到地址再关掉服务，得到一个确实连不上的地址
	srv.Close()
	if got, err := probeNotImplemented(context.Background(), closed, "/x"); err == nil || got {
		t.Errorf("连不上应返回错误: got=%v err=%v", got, err)
	}
	if got, err := probeNotImplemented(context.Background(), "bad host", "/x"); err == nil || got {
		t.Errorf("非法地址应返回错误: got=%v err=%v", got, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got, err := probeNotImplemented(ctx, addr, "/x"); err == nil || got {
		t.Errorf("已取消的上下文应返回错误: got=%v err=%v", got, err)
	}
}

// TestProbeAddr 验证探测地址：双地址模式取 Go 一侧，单地址模式取被连接的那台，别的目标没有外部 Go 版地址。
func TestProbeAddr(t *testing.T) {
	t.Setenv("ZLM_ORACLE_ADDR", "127.0.0.1:1")
	t.Setenv("ZLM_ORACLE_SECRET", "a")
	t.Setenv("ZLM_GO_ADDR", "127.0.0.1:2")
	t.Setenv("ZLM_GO_SECRET", "b")
	t.Setenv("ZLM_ADDR", "127.0.0.1:3")
	t.Setenv("ZLM_SECRET", "c")
	if got, err := probeAddr(harness.TargetDual); err != nil || got != "127.0.0.1:2" {
		t.Errorf("dual = %q %v", got, err)
	}
	if got, err := probeAddr(harness.TargetAttach); err != nil || got != "127.0.0.1:3" {
		t.Errorf("attach = %q %v", got, err)
	}
	for _, target := range []harness.Target{harness.TargetGo, harness.TargetOracle} {
		if _, err := probeAddr(target); err == nil {
			t.Errorf("%v 不该有外部地址", target)
		}
	}
	t.Setenv("ZLM_GO_ADDR", "")
	if _, err := probeAddr(harness.TargetDual); err == nil {
		t.Error("缺 ZLM_GO_ADDR 时应报错")
	}
}

// TestLoadAPIDiffPlan_committed 验证仓库里提交的规格表和负责卡登记能读进来，并互相对应：74 个接口，每个都有登记。
func TestLoadAPIDiffPlan_committed(t *testing.T) {
	plan := loadAPIDiffPlan(t)
	if len(plan.spec.APIs) != 74 || len(plan.owners.APIs) != 74 {
		t.Fatalf("接口数 规格表 %d 登记 %d，应为 74", len(plan.spec.APIs), len(plan.owners.APIs))
	}
	for _, api := range plan.spec.APIs {
		if _, ok := plan.owners.Lookup(api.Name); !ok {
			t.Errorf("接口 %s 没有登记", api.Name)
		}
	}
}
