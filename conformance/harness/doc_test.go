package harness

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
)

// docTestPort 是 Doc 测试里进程内服务的占位 HTTP 端口，这些用例不会真的连它。
const docTestPort = 18080

// newDocCase 用进程内服务搭一个 Doc 用例：recording 为真时录制，否则和 golden 比对。
func newDocCase(t *testing.T, golden string, recording bool) (*Case, *recordingT) {
	t.Helper()
	rt := newRecordingT(t, "TestDoc")
	env := caseEnv{target: TargetGo, golden: golden, recording: recording, srv: NewInProcessServer(docTestPort, "s"), vars: newVarTable()}
	env.vars.fillFromServer(env.srv, TargetGo, 0)
	return newCase(rt, env), rt
}

// runDocFlow 执行用例流程并 Finish，被 Fatalf 终止也不会让测试进程崩。
func runDocFlow(c *Case, rt *recordingT, flow func(c *Case)) {
	rt.runGuarded(func() { flow(c) })
	rt.runGuarded(c.Finish)
}

// constDoc 返回一个总是给出同一份文档的交互函数。
func constDoc(v any) DocFunc {
	return func(Server) (any, error) { return v, nil }
}

// TestDoc_recordThenCompare 录制后用同样的文档比对没有差异；金样里能直接读到文档内容。
func TestDoc_recordThenCompare(t *testing.T) {
	golden := goldenPathIn(t.TempDir())
	doc := map[string]any{"b": []any{1, "x", nil, true}, "a": map[string]any{"n": 1.5}}
	flow := func(c *Case) {
		c.Note("握手之后")
		c.Doc("hs", constDoc(doc))
	}
	c, rt := newDocCase(t, golden, true)
	runDocFlow(c, rt, flow)
	if len(rt.errs)+len(rt.fatals) != 0 {
		t.Fatalf("录制失败: %q %q", rt.errs, rt.fatals)
	}
	raw, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"kind": "doc"`, `"name": "hs"`, `"note": "握手之后"`, "\t\t\t\t\"a\": {\n\t\t\t\t\t\"n\": 1.5\n\t\t\t\t}"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("金样里缺少 %q:\n%s", want, raw)
		}
	}
	c2, rt2 := newDocCase(t, golden, false)
	runDocFlow(c2, rt2, flow)
	if len(rt2.errs)+len(rt2.fatals) != 0 {
		t.Fatalf("同样的文档不应有差异: %q %q", rt2.errs, rt2.fatals)
	}
}

// TestDoc_diffReported 文档里某个值变了，差异文字带观测编号、名字、备注和值的路径。
func TestDoc_diffReported(t *testing.T) {
	golden := goldenPathIn(t.TempDir())
	rec, rrt := newDocCase(t, golden, true)
	runDocFlow(rec, rrt, func(c *Case) {
		c.Note("第一次")
		c.Doc("hs", constDoc(map[string]any{"code": 0, "list": []any{1, 2}}))
	})
	cmp, rt := newDocCase(t, golden, false)
	runDocFlow(cmp, rt, func(c *Case) {
		c.Note("第一次")
		c.Doc("hs", constDoc(map[string]any{"code": 1, "list": []any{1}, "extra": true}))
	})
	if len(rt.errs) != 1 {
		t.Fatalf("应恰好有一条差异报告: errs=%q fatals=%q", rt.errs, rt.fatals)
	}
	for _, want := range []string{"观测 #1 doc hs（第一次）", "文档 code: 期望 0, 实际 1", "文档 list 数组长度不同: 期望 2, 实际 1", "文档 多出键: extra"} {
		if !strings.Contains(rt.errs[0], want) {
			t.Errorf("差异里缺少 %q:\n%s", want, rt.errs[0])
		}
	}
}

// TestDoc_nameMismatchReported 名字不同也是差异。
func TestDoc_nameMismatchReported(t *testing.T) {
	golden := goldenPathIn(t.TempDir())
	rec, rrt := newDocCase(t, golden, true)
	runDocFlow(rec, rrt, func(c *Case) { c.Doc("a", constDoc(1)) })
	cmp, rt := newDocCase(t, golden, false)
	runDocFlow(cmp, rt, func(c *Case) { c.Doc("b", constDoc(1)) })
	if len(rt.errs) != 1 || !strings.Contains(rt.errs[0], `名字: 期望 "a", 实际 "b"`) {
		t.Fatalf("应报名字不同: errs=%q fatals=%q", rt.errs, rt.fatals)
	}
}

// TestDoc_rulesMaskRandomValues 规则能把每次都不同的值换成占位符，形状不对时终止用例。
func TestDoc_rulesMaskRandomValues(t *testing.T) {
	golden := goldenPathIn(t.TempDir())
	rule := Rule{In: InBody, Path: "rand", Shape: `[0-9a-f]{4}`, Tag: "rand", Reason: "握手随机数每次都不同"}
	for _, tc := range []struct {
		name string
		rec  bool
		rand string
	}{{"录制", true, "ab12"}, {"另一次运行", false, "ff00"}} {
		c, rt := newDocCase(t, golden, tc.rec)
		runDocFlow(c, rt, func(c *Case) { c.Doc("hs", constDoc(map[string]any{"rand": tc.rand, "k": 1}), rule) })
		if len(rt.errs)+len(rt.fatals) != 0 {
			t.Fatalf("%s: %q %q", tc.name, rt.errs, rt.fatals)
		}
	}
	raw, err := os.ReadFile(golden)
	if err != nil || !strings.Contains(string(raw), "<ignored:rand>") || strings.Contains(string(raw), "ab12") {
		t.Fatalf("金样里应只有占位符: err=%v\n%s", err, raw)
	}
	c, rt := newDocCase(t, golden, false)
	runDocFlow(c, rt, func(c *Case) { c.Doc("hs", constDoc(map[string]any{"rand": "zzzz", "k": 1}), rule) })
	if len(rt.fatals) != 1 || !strings.Contains(rt.fatals[0], "规范化文档观测 hs") || !strings.Contains(rt.fatals[0], "不匹配 Shape") {
		t.Fatalf("形状不对应终止用例: errs=%q fatals=%q", rt.errs, rt.fatals)
	}
}

// TestDoc_invalidUse 各种不合法的用法都终止用例，并说清原因。
func TestDoc_invalidUse(t *testing.T) {
	tests := []struct {
		name string
		do   func(c *Case)
		want string
	}{
		{"名字为空", func(c *Case) { c.Doc(" ", constDoc(1)) }, "Doc: 名字不能为空"},
		{"名字太长", func(c *Case) { c.Doc(strings.Repeat("长", maxDocNameLen+1), constDoc(1)) }, "超过上限 128"},
		{"名字含控制字符", func(c *Case) { c.Doc("a\nb", constDoc(1)) }, "名字不能含控制字符"},
		{"交互出错", func(c *Case) { c.Doc("hs", func(Server) (any, error) { return nil, errors.New("连接被拒绝") }) }, "Doc hs: 连接被拒绝"},
		{"文档不能编成 JSON", func(c *Case) { c.Doc("hs", constDoc(make(chan int))) }, "文档不能编成 JSON"},
		{"规则位置不适用", func(c *Case) {
			c.Doc("hs", constDoc(1), Rule{In: InStdout, Regex: "1", Equals: "1", Reason: "位置不对"})
		}, "不适用于 doc 观测"},
		{"规则没有命中", func(c *Case) {
			c.Doc("hs", constDoc(map[string]any{"a": 1}), Rule{In: InBody, Path: "b", Equals: "1", Reason: "键不存在"})
		}, "没有命中任何值"},
		{"规则改写后不是 JSON", func(c *Case) {
			c.Doc("hs", constDoc(map[string]any{"a": 1}), Rule{In: InBody, Regex: `"a": (1)`, Shape: `1`, Tag: "x", Reason: "替换成不带引号的占位符"})
		}, "规则改写之后的文档不是合法 JSON"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c, rt := newDocCase(t, goldenPathIn(t.TempDir()), true)
			runDocFlow(c, rt, tc.do)
			if len(rt.fatals) != 1 || !strings.Contains(rt.fatals[0], tc.want) {
				t.Fatalf("期望终止并含 %q: errs=%q fatals=%q", tc.want, rt.errs, rt.fatals)
			}
		})
	}
}

// TestDoc_noServer 没有启动服务的用例（NoServer）调用 Doc 要终止用例。
func TestDoc_noServer(t *testing.T) {
	rt := newRecordingT(t, "TestDoc")
	c := newCase(rt, caseEnv{target: TargetGo, vars: newVarTable()})
	runDocFlow(c, rt, func(c *Case) { c.Doc("hs", constDoc(1)) })
	if len(rt.fatals) != 1 || !strings.Contains(rt.fatals[0], "没有启动 MediaServer") {
		t.Fatalf("fatals=%q", rt.fatals)
	}
}

// TestDoc_dualMode 双地址模式下交互在两个服务上各执行一次，文档不同时报“官方版与 Go 版不一致”。
func TestDoc_dualMode(t *testing.T) {
	oracle, goSide := NewInProcessServer(18081, "a"), NewInProcessServer(18082, "b")
	for _, tc := range []struct {
		name    string
		fn      DocFunc
		wantErr string
	}{
		{"两边一致", func(Server) (any, error) { return map[string]any{"k": 1}, nil }, ""},
		{"两边不同", func(srv Server) (any, error) { return map[string]any{"port": srv.Ports().HTTP}, nil }, "文档 port: 期望 18081, 实际 18082"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt := newRecordingT(t, "TestDoc")
			c := newCase(rt, newDualEnv(oracle, goSide))
			runDocFlow(c, rt, func(c *Case) { c.Doc("hs", tc.fn) })
			switch {
			case tc.wantErr == "" && len(rt.errs)+len(rt.fatals) != 0:
				t.Fatalf("不应有差异: %q %q", rt.errs, rt.fatals)
			case tc.wantErr != "" && (len(rt.errs) != 1 || !strings.Contains(rt.errs[0], tc.wantErr)):
				t.Fatalf("应报出差异 %q: errs=%q fatals=%q", tc.wantErr, rt.errs, rt.fatals)
			}
		})
	}
}

// TestDoc_dualModePeerError Go 版一侧的交互出错时，报错里写明是 Go 版。
func TestDoc_dualModePeerError(t *testing.T) {
	oracle, goSide := NewInProcessServer(18081, "a"), NewInProcessServer(18082, "b")
	rt := newRecordingT(t, "TestDoc")
	c := newCase(rt, newDualEnv(oracle, goSide))
	runDocFlow(c, rt, func(c *Case) {
		c.Doc("hs", func(srv Server) (any, error) {
			if srv.Ports().HTTP == 18082 {
				return nil, errors.New("端口没开")
			}
			return 1, nil
		})
	})
	if len(rt.fatals) != 1 || !strings.Contains(rt.fatals[0], "（Go 版 127.0.0.1:18082）") || !strings.Contains(rt.fatals[0], "端口没开") {
		t.Fatalf("fatals=%q", rt.fatals)
	}
}

// hostedServer 是带外部主机名的服务：用来验证 ServerAddr 取的是服务自己的主机名。
type hostedServer struct {
	Server
	hostPort string
}

// HostPort 返回外部服务的 host:port。
func (h hostedServer) HostPort() string { return h.hostPort }

// TestServerAddr 自启服务用回环地址，外部服务用它自己的主机名，端口用调用方给的。
func TestServerAddr(t *testing.T) {
	local := NewInProcessServer(8080, "s")
	if got := ServerAddr(local, 1935); got != "127.0.0.1:1935" {
		t.Errorf("本机 = %q", got)
	}
	ext := hostedServer{Server: local, hostPort: "media.example:80"}
	if got := ServerAddr(ext, 1935); got != "media.example:1935" {
		t.Errorf("外部 = %q", got)
	}
	bad := hostedServer{Server: local, hostPort: "没有端口"}
	if got := ServerAddr(bad, 1935); got != "127.0.0.1:1935" {
		t.Errorf("主机名写法不对时应退回回环地址: %q", got)
	}
}

// TestCanonicalJSON 键按字母序、制表符缩进、数字保持原文；不是 JSON 的文本报错。
func TestCanonicalJSON(t *testing.T) {
	got, err := canonicalJSON([]byte(`{"b":1.50,"a":[true,null,"<&>"]}`))
	if err != nil {
		t.Fatal(err)
	}
	want := "{\n\t\"a\": [\n\t\ttrue,\n\t\tnull,\n\t\t\"<&>\"\n\t],\n\t\"b\": 1.50\n}"
	if string(got) != want {
		t.Errorf("规范化结果不对:\n%s\n期望:\n%s", got, want)
	}
	if _, err := canonicalJSON([]byte("not json")); err == nil {
		t.Error("非 JSON 文本应报错")
	}
}

// TestDecodeDocObs_errors 金样里 doc 条目写得不对时读取就报错，不会当成“没有差异”。
func TestDecodeDocObs_errors(t *testing.T) {
	wrap := func(item string) string {
		return `{"spec_version": ` + strconv.Itoa(GoldenSpecVersion) + `, "observations": [` + item + `]}`
	}
	tests := []struct{ name, item, want string }{
		{"缺 name", `{"kind":"doc","value":1}`, "缺少必填字段 name"},
		{"缺 value", `{"kind":"doc","name":"a"}`, "缺少必填字段 value"},
		{"名字为空", `{"kind":"doc","name":"","value":1}`, "名字不能为空"},
		{"多余字段", `{"kind":"doc","name":"a","value":1,"extra":2}`, "unknown field"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseGoldenV2([]byte(wrap(tc.item)))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("期望错误含 %q，实际 %v", tc.want, err)
			}
		})
	}
	obs, err := parseGoldenV2([]byte(wrap(`{"kind":"doc","name":"a","note":"n","value":{"z":1,"a":null}}`)))
	if err != nil || len(obs) != 1 {
		t.Fatalf("合法条目应能读出: %v %v", obs, err)
	}
	if d := obs[0].(docObs); d.name != "a" || d.note != "n" || !strings.HasPrefix(string(d.body), "{\n\t\"a\": null") {
		t.Errorf("读出的内容不对: %+v", d)
	}
}
