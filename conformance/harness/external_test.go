package harness

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestExternalAddr_valid 合法的地址写法：主机名、IPv4、IPv6 都行，首尾空白忽略，secret 原样保留。
func TestExternalAddr_valid(t *testing.T) {
	cases := []struct{ name, addr, want string }{
		{"IPv4", "127.0.0.1:80", "127.0.0.1:80"},
		{"主机名", "media.example.com:8080", "media.example.com:8080"},
		{"IPv6", "[::1]:8080", "[::1]:8080"},
		{"首尾有空白", " 10.0.0.5:65535 \n", "10.0.0.5:65535"},
		{"最小端口", "h:1", "h:1"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := parseExternalAddr(c.addr, "s3cret", "ZLM_ADDR", "ZLM_SECRET")
			if err != nil || got.HostPort != c.want || got.Secret != "s3cret" {
				t.Fatalf("got=%+v err=%v", got, err)
			}
		})
	}
}

// TestExternalAddr_missing 地址或 secret 为空（含只有空白）都要报错，错误里带环境变量名，方便定位。
func TestExternalAddr_missing(t *testing.T) {
	cases := []struct {
		name, addr, secret, want string
	}{
		{"地址为空", "", "s", "ZLM_ADDR 没有设置"},
		{"地址只有空白", "  ", "s", "ZLM_ADDR 没有设置"},
		{"secret 为空", "h:1", "", "ZLM_SECRET 没有设置"},
		{"secret 只有空白", "h:1", "   ", "ZLM_SECRET 没有设置"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := parseExternalAddr(c.addr, c.secret, "ZLM_ADDR", "ZLM_SECRET")
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err=%v，期望含 %q", err, c.want)
			}
		})
	}
}

// TestExternalAddr_invalid 非法地址：没有端口、端口越界或不是数字、带协议前缀、主机为空、含空白或路径。
func TestExternalAddr_invalid(t *testing.T) {
	for _, addr := range []string{
		"127.0.0.1", "127.0.0.1:", "127.0.0.1:0", "127.0.0.1:65536", "127.0.0.1:-1", "127.0.0.1:http",
		"http://127.0.0.1:80", ":80", "a b:80", "127.0.0.1:80/path", "[::1]", "a:b:80",
	} {
		t.Run(addr, func(t *testing.T) {
			_, err := parseExternalAddr(addr, "s", "ZLM_ADDR", "ZLM_SECRET")
			if err == nil || !strings.Contains(err.Error(), "ZLM_ADDR") {
				t.Fatalf("%q 应报错并带变量名，实际 %v", addr, err)
			}
		})
	}
}

// TestDualAddrsFromEnv_missing 双地址缺任何一个变量都报错，错误里写明缺的是哪个。
func TestDualAddrsFromEnv_missing(t *testing.T) {
	full := map[string]string{
		"ZLM_ORACLE_ADDR": "127.0.0.1:1", "ZLM_ORACLE_SECRET": "a",
		"ZLM_GO_ADDR": "127.0.0.1:2", "ZLM_GO_SECRET": "b",
	}
	t.Run("齐全", func(t *testing.T) {
		for k, v := range full {
			t.Setenv(k, v)
		}
		o, g, err := DualAddrsFromEnv()
		if err != nil || o.HostPort != "127.0.0.1:1" || g.HostPort != "127.0.0.1:2" || o.Secret != "a" || g.Secret != "b" {
			t.Fatalf("o=%+v g=%+v err=%v", o, g, err)
		}
	})
	for missing := range full {
		t.Run("缺 "+missing, func(t *testing.T) {
			for k, v := range full {
				t.Setenv(k, v)
			}
			t.Setenv(missing, "")
			_, _, err := DualAddrsFromEnv()
			if err == nil || !strings.Contains(err.Error(), missing) {
				t.Fatalf("err=%v，期望含 %s", err, missing)
			}
		})
	}
}

// TestAttachAddrFromEnv 读 ZLM_ADDR、ZLM_SECRET。
func TestAttachAddrFromEnv(t *testing.T) {
	t.Setenv("ZLM_ADDR", "127.0.0.1:9")
	t.Setenv("ZLM_SECRET", "x")
	got, err := AttachAddrFromEnv()
	if err != nil || got.HostPort != "127.0.0.1:9" || got.Secret != "x" {
		t.Fatalf("got=%+v err=%v", got, err)
	}
	t.Setenv("ZLM_SECRET", "")
	if _, err := AttachAddrFromEnv(); err == nil {
		t.Fatal("缺 secret 应报错")
	}
}

// serveConfig 起一个只回答 getServerConfig 的服务，body 是固定的响应体，gotQuery 记下收到的查询串。
func serveConfig(t *testing.T, status int, body string, gotQuery *string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if gotQuery != nil {
			*gotQuery = r.URL.Path + "?" + r.URL.RawQuery
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body)) // 尽力清理：测试服务写响应失败只会让断言报出差异
	}))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}

// fullConfigBody 是和官方版 getServerConfig 一样把端口写成字符串的响应。
const fullConfigBody = `{"code":0,"data":[{"http.port":"80","http.sslport":"443","rtmp.port":"1935","rtsp.port":"554",` +
	`"rtp_proxy.port":"10000","rtp_proxy.port_range":"30000-35000","rtc.port":"8000","rtc.tcpPort":"8001",` +
	`"rtc.port_range":"50000-60000","srt.port":"9000"}]}`

// newExt 用地址和 secret 连一个外部服务，失败返回错误。
func newExt(t *testing.T, hostPort, secret string) (*externalServer, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return newExternalServer(ctx, TargetAttach, ExternalAddr{HostPort: hostPort, Secret: secret})
}

// TestExternalServer_ports 端口全部来自 getServerConfig，不写死；secret 以查询参数发出并做 URL 转义。
func TestExternalServer_ports(t *testing.T) {
	var q string
	addr := serveConfig(t, 200, fullConfigBody, &q)
	s, err := newExt(t, addr, "a b&c")
	if err != nil {
		t.Fatal(err)
	}
	if q != "/index/api/getServerConfig?secret=a+b%26c" {
		t.Fatalf("请求 = %q", q)
	}
	want := Ports{
		HTTP: 80, HTTPS: 443, RTMP: 1935, RTSP: 554, RTPProxy: 10000,
		RTPProxyRangeStart: 30000, RTPProxyRangeEnd: 35000, RTCUDP: 8000, RTCTCP: 8001,
		RTCPortRangeStart: 50000, RTCPortRangeEnd: 60000, SRT: 9000,
	}
	if s.Ports() != want {
		t.Fatalf("Ports = %+v\n想要 %+v", s.Ports(), want)
	}
	if s.Secret() != "a b&c" || s.HTTPBaseURL() != "http://"+addr || s.HostPort() != addr || s.Target() != TargetAttach {
		t.Fatalf("基本信息不对: %q %q %q %v", s.Secret(), s.HTTPBaseURL(), s.HostPort(), s.Target())
	}
	if s.WorkDir() != "" || s.ConfigPath() != "" || !strings.Contains(s.Logs(), "外部") || s.Close(context.Background()) != nil {
		t.Fatal("外部服务没有工作目录、配置路径，日志说明是外部服务，Close 什么也不做")
	}
}

// TestExternalServer_httpPortFollowsConfig 地址里的端口和配置里的 http.port 不同时（端口映射、反向代理），
// 访问用地址里的端口，Ports().HTTP 记录配置里的值。
func TestExternalServer_httpPortFollowsConfig(t *testing.T) {
	addr := serveConfig(t, 200, fullConfigBody, nil)
	s, err := newExt(t, addr, "x")
	if err != nil {
		t.Fatal(err)
	}
	if s.HostPort() != addr || s.HTTPBaseURL() != "http://"+addr {
		t.Fatalf("访问地址应是 %q，实际 %q / %q", addr, s.HostPort(), s.HTTPBaseURL())
	}
	if s.Ports().HTTP != 80 {
		t.Fatalf("Ports().HTTP 应来自配置（80），实际 %d", s.Ports().HTTP)
	}
}

// TestExternalServer_badConfig 响应里缺 http.port、端口不是数字、范围写反都要报错并说明是哪个键。
func TestExternalServer_badConfig(t *testing.T) {
	cases := []struct{ name, body, want string }{
		{"缺 http.port", `{"code":0,"data":[{"rtmp.port":"1935"}]}`, "http.port"},
		{"端口不是数字", `{"code":0,"data":[{"http.port":"abc"}]}`, "http.port"},
		{"端口越界", `{"code":0,"data":[{"http.port":"70000"}]}`, "http.port"},
		{"范围写反", `{"code":0,"data":[{"http.port":"80","rtp_proxy.port_range":"35000-30000"}]}`, "rtp_proxy.port_range"},
		{"范围格式不对", `{"code":0,"data":[{"http.port":"80","rtc.port_range":"50000"}]}`, "rtc.port_range"},
		{"data 为空", `{"code":0,"data":[]}`, "data"},
		{"键不是字符串", `{"code":0,"data":[{"http.port":80}]}`, "http.port"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := newExt(t, serveConfig(t, 200, c.body, nil), "x")
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err=%v，期望含 %q", err, c.want)
			}
		})
	}
}

// TestExternalServer_wrongSecret secret 错误时官方版回 code 不是 0，要把 code 和 msg 带进错误。
func TestExternalServer_wrongSecret(t *testing.T) {
	addr := serveConfig(t, 200, `{"code":-100,"msg":"secret incorrect"}`, nil)
	_, err := newExt(t, addr, "bad")
	if err == nil || !strings.Contains(err.Error(), "-100") || !strings.Contains(err.Error(), "secret incorrect") {
		t.Fatalf("err=%v", err)
	}
}

// TestExternalServer_peerErrors 对端异常：连不上、返回非 JSON、HTTP 状态不是 200、中途关闭，都要报错。
func TestExternalServer_peerErrors(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := newExt(t, closed, "x"); err == nil {
		t.Fatal("连不上应报错")
	}
	if _, err := newExt(t, serveConfig(t, 200, "<html>not json</html>", nil), "x"); err == nil {
		t.Fatal("非 JSON 应报错")
	}
	if _, err := newExt(t, serveConfig(t, 500, "oops", nil), "x"); err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("HTTP 500 应报错并带状态码，实际 %v", err)
	}
	hang := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			return
		}
		conn, _, err := hj.Hijack()
		if err != nil {
			return
		}
		_ = conn.Close() // 尽力清理：测试里故意中途断开
	}))
	t.Cleanup(hang.Close)
	if _, err := newExt(t, strings.TrimPrefix(hang.URL, "http://"), "x"); err == nil {
		t.Fatal("中途断开应报错")
	}
}

// TestExternalServer_aliveAndCopy Alive 看端口是否还能连上；取文件在外部服务上不支持，且不能被当成“文件不存在”。
func TestExternalServer_aliveAndCopy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(fullConfigBody)) // 尽力清理：测试服务写响应失败只会让断言报出差异
	}))
	s, err := newExt(t, strings.TrimPrefix(srv.URL, "http://"), "x")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Alive(); err != nil {
		t.Fatalf("服务在线，Alive 应成功: %v", err)
	}
	err = s.CopyFrom(context.Background(), "/opt/media/x", t.TempDir()+"/y")
	if err == nil || strings.Contains(err.Error(), ErrRemoteNotExist.Error()) {
		t.Fatalf("CopyFrom 应报「不支持」，且不能是文件不存在: %v", err)
	}
	srv.Close()
	if err := s.Alive(); err == nil {
		t.Fatal("服务关闭后 Alive 应报错")
	}
}

// TestExternalSkipReason 外部模式的跳过规则：自启服务才有的能力一律跳过，会改状态的用例要 ZLM_ALLOW_MUTATE=1。
func TestExternalSkipReason(t *testing.T) {
	cases := []struct {
		name   string
		target Target
		opt    CaseOptions
		allow  bool
		want   string // 空表示不跳过；否则是原因里必须含的文字
	}{
		{"go 目标不受影响", TargetGo, CaseOptions{Mutates: "改配置", NoServer: true}, false, ""},
		{"oracle 目标不受影响", TargetOracle, CaseOptions{Mutates: "改配置", NeedsLocal: true}, false, ""},
		{"attach 只读用例放行", TargetAttach, CaseOptions{}, false, ""},
		{"dual 只读用例放行", TargetDual, CaseOptions{}, false, ""},
		{"attach 会改状态且没开关", TargetAttach, CaseOptions{Mutates: "建流 live/a"}, false, "ZLM_ALLOW_MUTATE=1"},
		{"dual 会改状态且没开关", TargetDual, CaseOptions{Mutates: "建流 live/a"}, false, "建流 live/a"},
		{"attach 会改状态但开了开关", TargetAttach, CaseOptions{Mutates: "建流 live/a"}, true, ""},
		{"Mutates 只有空白不算会改", TargetAttach, CaseOptions{Mutates: "  "}, false, ""},
		{"NoServer 用例", TargetAttach, CaseOptions{NoServer: true}, true, "命令行"},
		{"要 Hook 接收器", TargetDual, CaseOptions{Start: StartOptions{Hook: &HookServer{}}}, true, "Hook"},
		{"要 Hook 名称", TargetAttach, CaseOptions{Start: StartOptions{HookNames: []string{"on_publish"}}}, true, "Hook"},
		{"要配置覆盖", TargetAttach, CaseOptions{Start: StartOptions{ExtraOverlays: []ConfigOverlay{{}}}}, true, "配置"},
		{"声明需要本地", TargetDual, CaseOptions{NeedsLocal: true}, true, "自启"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := externalSkipReason(c.target, c.opt, c.allow)
			if c.want == "" && got != "" || c.want != "" && !strings.Contains(got, c.want) {
				t.Fatalf("原因 = %q，期望含 %q", got, c.want)
			}
		})
	}
}

// TestMutateAllowed 只有 ZLM_ALLOW_MUTATE 恰好是 1 才算允许。
func TestMutateAllowed(t *testing.T) {
	for v, want := range map[string]bool{"1": true, "": false, "0": false, "true": false, " 1": false} {
		t.Setenv("ZLM_ALLOW_MUTATE", v)
		if MutateAllowed() != want {
			t.Errorf("ZLM_ALLOW_MUTATE=%q 应为 %v", v, want)
		}
	}
}

// gateReached 在子测试里调用 gateExternal，返回子测试是否走过了它（被 Skip 就走不到后面）。
func gateReached(t *testing.T, target Target, opt CaseOptions) bool {
	t.Helper()
	reached := false
	t.Run("gate", func(t *testing.T) {
		gateExternal(t, target, opt)
		reached = true
	})
	return reached
}

// TestGateExternal 会改状态的用例在外部模式下没有 ZLM_ALLOW_MUTATE=1 就被跳过，有则放行；
// 非外部模式和只读用例不受影响。
func TestGateExternal(t *testing.T) {
	t.Setenv("ZLM_ALLOW_MUTATE", "")
	if gateReached(t, TargetAttach, CaseOptions{Mutates: "建流 live/a"}) {
		t.Fatal("没有开关，会改状态的用例应被跳过")
	}
	if gateReached(t, TargetDual, CaseOptions{NoServer: true}) {
		t.Fatal("需要自启服务的用例应被跳过")
	}
	if !gateReached(t, TargetAttach, CaseOptions{}) || !gateReached(t, TargetGo, CaseOptions{Mutates: "改配置"}) {
		t.Fatal("只读用例与非外部模式不应被跳过")
	}
	t.Setenv("ZLM_ALLOW_MUTATE", "1")
	if !gateReached(t, TargetAttach, CaseOptions{Mutates: "建流 live/a"}) {
		t.Fatal("有开关时会改状态的用例应放行")
	}
}

// TestSetupExternal_attachAndDual 按环境变量连上外部服务：attach 得到一个服务和展开好的变量，
// dual 得到官方版、Go 版两个服务和各自的变量表。
func TestSetupExternal_attachAndDual(t *testing.T) {
	left := startFakeMedia(t, fakeOptions{handler: baselineModel().handle})
	right := startFakeMedia(t, fakeOptions{handler: baselineModel().handle})
	t.Setenv("ZLM_ADDR", fmt.Sprintf("127.0.0.1:%d", left.ports.HTTP))
	t.Setenv("ZLM_SECRET", "s-attach")
	env := caseEnv{target: TargetAttach, vars: newVarTable()}
	setupExternal(t, &env)
	if env.srv == nil || env.peer != nil || env.srv.Secret() != "s-attach" {
		t.Fatalf("attach 环境不对: %+v", env)
	}
	if got, err := env.vars.expand("{{host}}|{{secret}}"); err != nil || got != fmt.Sprintf("127.0.0.1:%d|s-attach", left.ports.HTTP) {
		t.Fatalf("变量展开 = %q, %v", got, err)
	}

	t.Setenv("ZLM_ORACLE_ADDR", fmt.Sprintf("127.0.0.1:%d", left.ports.HTTP))
	t.Setenv("ZLM_ORACLE_SECRET", "s-oracle")
	t.Setenv("ZLM_GO_ADDR", fmt.Sprintf("127.0.0.1:%d", right.ports.HTTP))
	t.Setenv("ZLM_GO_SECRET", "s-go")
	dual := caseEnv{target: TargetDual, vars: newVarTable()}
	setupExternal(t, &dual)
	if dual.srv.Target() != TargetOracle || dual.peer.Target() != TargetGo || dual.runCLI == nil {
		t.Fatalf("dual 环境不对: %+v", dual)
	}
	if got := mustExpand(t, dual.peerVars, "{{secret}}"); got != "s-go" {
		t.Fatalf("对端变量表的 secret = %q", got)
	}
	if got := mustExpand(t, dual.vars, "{{secret}}"); got != "s-oracle" {
		t.Fatalf("主变量表的 secret = %q", got)
	}
}

// TestUnsupportedCLI 外部模式里的命令行运行函数明确报“不支持”。
func TestUnsupportedCLI(t *testing.T) {
	if _, err := unsupportedCLI(context.Background(), []string{"-v"}); err == nil || !strings.Contains(err.Error(), "不支持") {
		t.Fatalf("err=%v", err)
	}
}

// TestHookBaseFromConfig 从 hook.on_server_started 反推 Hook 根 URL；空值或形状不对一律返回空串。
func TestHookBaseFromConfig(t *testing.T) {
	cases := []struct {
		name string
		cfg  map[string]any
		want string
	}{
		{"正常", map[string]any{"hook.on_server_started": "http://host.docker.internal:61588/index/hook/on_server_started"}, "http://host.docker.internal:61588/index/hook"},
		{"值为空", map[string]any{"hook.on_server_started": ""}, ""},
		{"键缺失", map[string]any{}, ""},
		{"形状不对", map[string]any{"hook.on_server_started": "http://x/other"}, ""},
		{"值不是字符串", map[string]any{"hook.on_server_started": 1}, ""},
		{"只有后缀", map[string]any{"hook.on_server_started": "/on_server_started"}, ""},
	}
	for _, tc := range cases {
		if got := hookBaseFromConfig(tc.cfg); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestFillFromServer_externalHookBase 外部服务自带 Hook 根 URL 时，变量表 hook.base / hook.host 跟着它走；
// 没有时保持按目标类型推出的默认值。
func TestFillFromServer_externalHookBase(t *testing.T) {
	withHook := &externalServer{target: TargetAttach, addr: ExternalAddr{HostPort: "127.0.0.1:1", Secret: "s"}, hookBase: "http://host.docker.internal:61588/index/hook"}
	vars := newVarTable()
	vars.fillFromServer(withHook, TargetAttach, 0)
	if got := mustExpand(t, vars, "{{hook.base}}|{{hook.host}}|{{hook.hostname}}"); got != "http://host.docker.internal:61588/index/hook|host.docker.internal:61588|host.docker.internal" {
		t.Fatalf("有 Hook 配置: %q", got)
	}
	noHook := &externalServer{target: TargetAttach, addr: ExternalAddr{HostPort: "127.0.0.1:1", Secret: "s"}}
	other := newVarTable()
	other.fillFromServer(noHook, TargetAttach, 0)
	if got := mustExpand(t, other, "{{hook.base}}"); got != "http://127.0.0.1:0/index/hook" {
		t.Fatalf("无 Hook 配置: %q", got)
	}
	if hostOfURL("::bad") != "" {
		t.Fatal("坏 URL 应返回空串")
	}
}

// mustExpand 展开变量模板；展开失败直接终止测试，避免在断言里丢掉错误。
func mustExpand(t *testing.T, vars *varTable, tmpl string) string {
	t.Helper()
	got, err := vars.expand(tmpl)
	if err != nil {
		t.Fatalf("展开 %q: %v", tmpl, err)
	}
	return got
}
