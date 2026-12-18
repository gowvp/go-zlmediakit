package harness

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// startFixedHTTP 起一个对任何请求都回固定文字的本机 HTTP 服务，返回它的端口。
func startFixedHTTP(t *testing.T, body string) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		if _, err := fmt.Fprint(w, body); err != nil {
			t.Errorf("写响应: %v", err)
		}
	})}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	t.Cleanup(func() {
		if err := srv.Close(); err != nil {
			t.Errorf("关闭测试服务: %v", err)
		}
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("Serve 返回 %v", err)
		}
	})
	return ln.Addr().(*net.TCPAddr).Port
}

// TestInProcessServer_accessors 进程内服务只给 HTTP 端口和密钥，其余能力都按“没有”回答。
func TestInProcessServer_accessors(t *testing.T) {
	s := NewInProcessServer(18080, "sec")
	if s.Target() != TargetGo || s.Ports().HTTP != 18080 || s.Secret() != "sec" {
		t.Errorf("基本信息不对: %v %v %v", s.Target(), s.Ports(), s.Secret())
	}
	if s.HTTPBaseURL() != "http://127.0.0.1:18080" {
		t.Errorf("HTTPBaseURL = %q", s.HTTPBaseURL())
	}
	if s.WorkDir() != "" || s.ConfigPath() != "" || s.Logs() != "" || s.Alive() != nil || s.Close(context.Background()) != nil {
		t.Error("进程内服务不应有工作目录、配置、日志，且始终存活")
	}
	if err := s.CopyFrom(context.Background(), "/a", "/b"); !errors.Is(err, ErrRemoteNotExist) {
		t.Errorf("CopyFrom 应返回 ErrRemoteNotExist，实际 %v", err)
	}
}

// TestInProcessServer_withPorts 可以同时给出 HTTP 以外的端口，没给出的端口保持为 0。
func TestInProcessServer_withPorts(t *testing.T) {
	s := NewInProcessServerWithPorts(Ports{HTTP: 18080, RTMP: 11935}, "sec")
	if got := s.Ports(); got.HTTP != 18080 || got.RTMP != 11935 || got.RTSP != 0 {
		t.Errorf("Ports = %+v", got)
	}
	if s.HTTPBaseURL() != "http://127.0.0.1:18080" {
		t.Errorf("HTTPBaseURL = %q", s.HTTPBaseURL())
	}
}

// TestNewCaseWithServer_replaysGolden 回放用例无视 ZLM_TARGET 与 ZLM_RECORD，环境里的变量和金样路径取自进程内服务。
func TestNewCaseWithServer_replaysGolden(t *testing.T) {
	t.Setenv("ZLM_TARGET", "oracle")
	t.Setenv("ZLM_RECORD", "1")
	port := startFixedHTTP(t, "hello")
	c := NewCaseWithServer(t, CaseOptions{Name: "inproc_same"}, NewInProcessServer(port, "sec"))
	if c.env.recording || c.env.target != TargetGo || c.env.runCLI == nil {
		t.Fatalf("回放环境不对: %+v", c.env)
	}
	if got := c.env.vars.vals["host"]; got != fmt.Sprintf("127.0.0.1:%d", port) {
		t.Errorf("host 变量 = %q", got)
	}
	if got := c.env.vars.vals["secret"]; got != "sec" {
		t.Errorf("secret 变量 = %q", got)
	}
	if !strings.HasSuffix(filepath.ToSlash(c.env.golden), "testdata/golden/conformance/inproc_same.json") {
		t.Errorf("金样路径 = %q", c.env.golden)
	}
	c.aborted = true // 只看构造结果，不比对
}

// TestNewCaseWithServer_name 没给名字时取测试名（子测试的 / 换成 __），非法名字直接终止。
func TestNewCaseWithServer_name(t *testing.T) {
	t.Run("sub", func(t *testing.T) {
		c := NewCaseWithServer(t, CaseOptions{}, NewInProcessServer(1, ""))
		c.aborted = true // 只看构造结果
		if !strings.HasSuffix(filepath.ToSlash(c.env.golden), "/TestNewCaseWithServer_name__sub.json") {
			t.Errorf("金样路径 = %q", c.env.golden)
		}
	})
}

// TestNewCaseWithServer_compare 同一份观测先写成金样再回放，一致时通过；
// 服务回的内容变了，比对必须报差异。
func TestNewCaseWithServer_compare(t *testing.T) {
	golden := filepath.Join(t.TempDir(), "g.json")
	req := Request{Method: "GET", Target: "/x", Headers: []Header{{Name: "Host", Value: "{{host}}"}}}
	port := startFixedHTTP(t, "hello")
	first := NewCaseWithServer(t, CaseOptions{Name: "inproc_cmp"}, NewInProcessServer(port, "s"))
	first.env.golden, first.env.recording = golden, true
	first.HTTP(req)
	first.Finish()
	if _, err := os.Stat(golden); err != nil {
		t.Fatalf("录制应写出金样: %v", err)
	}
	same := NewCaseWithServer(t, CaseOptions{Name: "inproc_cmp"}, NewInProcessServer(port, "s"))
	same.env.golden = golden
	same.HTTP(req)
	same.Finish()

	rt := newRecordingT(t, "inproc_cmp")
	shell := NewCaseWithServer(t, CaseOptions{Name: "inproc_cmp"}, NewInProcessServer(startFixedHTTP(t, "bye"), "s"))
	shell.aborted = true // 它只用来借环境，自己没有观测
	env := shell.env
	env.golden = golden
	other := newCase(rt, env)
	other.HTTP(req)
	other.Finish()
	if !rt.failed {
		t.Error("服务回的内容变了，回放必须失败")
	}
}

// TestHTTPOnUnrecorded 不记观测的请求照样占连接内的序号，后面记录的请求序号接着往后排。
func TestHTTPOnUnrecorded(t *testing.T) {
	port := startFixedHTTP(t, "ok")
	c := NewCaseWithServer(t, CaseOptions{Name: "inproc_quiet"}, NewInProcessServer(port, "s"))
	c.env.golden = filepath.Join(t.TempDir(), "g.json")
	c.env.recording = true
	conn := c.DialHTTP()
	req := Request{Method: "GET", Target: "/x", Headers: []Header{{Name: "Host", Value: "{{host}}"}}}
	for range 3 {
		if resp := c.HTTPOnUnrecorded(conn, req); resp.Status != 200 {
			t.Fatalf("status = %d", resp.Status)
		}
	}
	c.HTTPOn(conn, req)
	o, ok := c.obs[0].(httpObs)
	if len(c.obs) != 1 || !ok || o.connSeq != 4 {
		t.Errorf("观测数 = %d，序号 = %+v", len(c.obs), c.obs)
	}
}

// TestHTTPOnUnrecorded_foreignConn 不是本用例 DialHTTP 返回的连接要终止用例；Fatalf 同样终止。
func TestHTTPOnUnrecorded_foreignConn(t *testing.T) {
	rt := newRecordingT(t, "x")
	c := newCase(rt, caseEnv{})
	rt.runGuarded(func() { c.HTTPOnUnrecorded(&HTTPConn{}, Request{}) })
	if len(rt.fatals) != 1 || !strings.Contains(rt.fatals[0], "不是本用例") {
		t.Errorf("fatals = %v", rt.fatals)
	}
	rt2 := newRecordingT(t, "y")
	c2 := newCase(rt2, caseEnv{})
	rt2.runGuarded(func() { c2.Fatalf("坏了 %d", 1) })
	if !c2.aborted {
		t.Error("Fatalf 应把用例标成被终止")
	}
}
