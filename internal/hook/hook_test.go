package hook

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/jsonx"
)

const waitLimit = 5 * time.Second

// pendingCheck 是确认「一直没有结果」要观察的时长：这段时间里不该有任何返回。
const pendingCheck = 200 * time.Millisecond

// received 是接收器记下的一次请求。
type received struct {
	header http.Header
	body   map[string]any
	raw    string
}

// receiver 是测试用的 Hook 接收器：按顺序用 replies 里的处理方式回复，用完后一直回 {"code":0}。
type receiver struct {
	srv     *httptest.Server
	mu      sync.Mutex
	got     []received
	replies []func(w http.ResponseWriter)
	arrived chan struct{}
}

// newReceiver 启动接收器。
func newReceiver(t *testing.T, replies ...func(w http.ResponseWriter)) *receiver {
	t.Helper()
	r := &receiver{replies: replies, arrived: make(chan struct{}, 100)}
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		raw, err := io.ReadAll(req.Body)
		if err != nil {
			t.Error(err)
		}
		v, perr := jsonx.Parse(raw)
		if perr != nil {
			t.Errorf("Hook 请求体不是 JSON: %v", perr)
		}
		body, _ := v.(map[string]any)
		r.mu.Lock()
		r.got = append(r.got, received{header: req.Header.Clone(), body: body, raw: string(raw)})
		n := len(r.got)
		var reply func(http.ResponseWriter)
		if n <= len(r.replies) {
			reply = r.replies[n-1]
		}
		r.mu.Unlock()
		if reply == nil {
			reply = okReply
		}
		reply(w)
		r.arrived <- struct{}{}
	}))
	t.Cleanup(r.srv.Close)
	return r
}

// okReply 回 {"code":0}。
func okReply(w http.ResponseWriter) { _, _ = io.WriteString(w, `{"code":0}`) } // 尽力清理：测试回复写失败时对端已断开

// textReply 返回回固定状态码和体的处理方式。
func textReply(status int, body string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body) // 尽力清理：测试回复写失败时对端已断开
	}
}

// count 返回已收到的请求个数。
func (r *receiver) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.got)
}

// at 返回第 i 个请求。
func (r *receiver) at(i int) received {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.got[i]
}

// waitN 等到至少收到 n 个请求。
func (r *receiver) waitN(t *testing.T, n int) {
	t.Helper()
	deadline := time.After(waitLimit)
	for r.count() < n {
		select {
		case <-r.arrived:
		case <-deadline:
			t.Fatalf("只收到 %d 个请求，期望 %d", r.count(), n)
		}
	}
}

// newConfig 创建配置并写入 overrides（键必须是已有的配置项）。
func newConfig(t *testing.T, overrides map[string]string) *config.Config {
	t.Helper()
	cfg := config.New()
	if _, err := cfg.Update(overrides, nil, filepath.Join(t.TempDir(), "config.ini")); err != nil {
		t.Fatal(err)
	}
	return cfg
}

// TestPostBodyAndHeaders 请求体自动带 mediaServerId 和从 0 递增的 hook_index，头是 JSON；体里有 vhost 时多带 X-VHOST；传入的 body 不被修改。
func TestPostBodyAndHeaders(t *testing.T) {
	r := newReceiver(t)
	c := New(newConfig(t, map[string]string{config.KeyMediaServerID: "my-id", "hook.retry": "0"}), nil)
	in := map[string]any{"vhost": "v.example", "a": "b"}
	obj, err := c.Post(context.Background(), r.srv.URL+"/x", in)
	if err != nil || obj["code"] == nil {
		t.Fatalf("Post: %v %v", obj, err)
	}
	if _, err := c.Post(context.Background(), r.srv.URL+"/x", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	first, second := r.at(0), r.at(1)
	if first.header.Get("Content-Type") != "application/json" || first.header.Get("X-VHOST") != "v.example" || second.header.Get("X-VHOST") != "" {
		t.Errorf("请求头不对: %v %v", first.header, second.header)
	}
	if first.body["mediaServerId"] != "my-id" || first.body["a"] != "b" {
		t.Errorf("体: %v", first.body)
	}
	if first.body["hook_index"].(interface{ String() string }).String() != "0" || second.body["hook_index"].(interface{ String() string }).String() != "1" {
		t.Errorf("hook_index: %v %v", first.body["hook_index"], second.body["hook_index"])
	}
	if len(in) != 2 {
		t.Errorf("传入的 body 被改了: %v", in)
	}
	if !strings.HasPrefix(first.raw, "{\n\t\"a\" : \"b\"") {
		t.Errorf("体应是 jsoncpp 风格: %q", first.raw)
	}
}

// TestRetryRules 网络错误之外，状态码非 200、非 JSON、code 不是整数都重试；code 非 0 不重试；重试用完返回最后一次的错误，hook_index 每次都递增。
func TestRetryRules(t *testing.T) {
	cases := []struct {
		name      string
		reply     func(http.ResponseWriter)
		wantCalls int
		wantErr   string
	}{
		{"500", textReply(500, "x"), 3, "[bad http status code]:500"},
		{"非 JSON", textReply(200, "not json"), 3, "[parse json failed]:"},
		{"code 是字符串", textReply(200, `{"code":"0"}`), 3, "[json code]:code not int:"},
		{"缺 code", textReply(200, `{}`), 3, "[json code]:code not int:"},
		{"应答体是 null 按缺 code 处理", textReply(200, `null`), 3, "[json code]:code not int:"},
		{"code 非 0 不重试", textReply(200, `{"code":-1,"msg":"no"}`), 1, "[auth failed]: code:-1 msg:\"no\""},
		{"code 是 0.0 算成功", textReply(200, `{"code":0.0}`), 1, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newReceiver(t, tc.reply, tc.reply, tc.reply)
			c := New(newConfig(t, map[string]string{"hook.retry": "2", "hook.retry_delay": "0.01"}), nil)
			_, err := c.Post(context.Background(), r.srv.URL, nil)
			if tc.wantErr == "" && err != nil || tc.wantErr != "" && (err == nil || !strings.HasPrefix(err.Error(), tc.wantErr)) {
				t.Errorf("err = %v，期望前缀 %q", err, tc.wantErr)
			}
			if r.count() != tc.wantCalls {
				t.Errorf("请求次数 %d，期望 %d", r.count(), tc.wantCalls)
			}
			if r.count() > 1 && r.at(1).body["hook_index"].(interface{ String() string }).String() != "1" {
				t.Errorf("重试的 hook_index 应递增: %v", r.at(1).body["hook_index"])
			}
		})
	}
}

// TestNonObjectResponseHangsUntilCancel 应答体是数组、字符串、数字、布尔时，官方版读 code 抛异常、回调永远不被调用：
// 调用方在等应答的 postAwait 一直不返回，直到 ctx 被取消，返回取消原因，并且不会重试（没人等的 Post 见 noreply_test.go）。
func TestNonObjectResponseHangsUntilCancel(t *testing.T) {
	for _, body := range []string{`[]`, `"x"`, `1`, `true`} {
		t.Run(body, func(t *testing.T) {
			r := newReceiver(t, textReply(200, body), textReply(200, body))
			c := New(newConfig(t, map[string]string{"hook.retry": "2", "hook.retry_delay": "0.01"}), nil)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := c.postAwait(ctx, r.srv.URL, nil)
				done <- err
			}()
			r.waitN(t, 1)
			select {
			case err := <-done:
				t.Fatalf("应一直挂起，却返回了 %v", err)
			case <-time.After(pendingCheck):
			}
			cancel()
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Errorf("err = %v，期望取消原因", err)
				}
			case <-time.After(waitLimit):
				t.Fatal("取消 ctx 后 postAwait 没有返回")
			}
			if r.count() != 1 {
				t.Errorf("请求次数 %d，挂起的请求不应重试", r.count())
			}
		})
	}
}

// TestRetryThenSuccess 前两次失败、第三次成功就返回成功。
func TestRetryThenSuccess(t *testing.T) {
	r := newReceiver(t, textReply(500, ""), textReply(200, "bad"), okReply)
	c := New(newConfig(t, map[string]string{"hook.retry": "2", "hook.retry_delay": "0.01"}), nil)
	if _, err := c.Post(context.Background(), r.srv.URL, nil); err != nil || r.count() != 3 {
		t.Errorf("err=%v count=%d", err, r.count())
	}
}

// TestNetworkErrorAndTimeout 连不上和超时都是可重试的网络错误；重试延迟期间取消 ctx 立即返回。
func TestNetworkErrorAndTimeout(t *testing.T) {
	c := New(newConfig(t, map[string]string{"hook.retry": "1", "hook.retry_delay": "0.01"}), nil)
	_, err := c.Post(context.Background(), "http://127.0.0.1:1/x", nil)
	if he, ok := err.(*Error); !ok || !he.Retryable || !strings.HasPrefix(he.Msg, "[network err]:") {
		t.Errorf("连不上: %v", err)
	}
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(waitLimit):
		}
	}))
	defer slow.Close()
	defer slow.CloseClientConnections()
	c = New(newConfig(t, map[string]string{"hook.retry": "0", "hook.timeoutSec": "0.2"}), nil)
	start := time.Now()
	if _, err := c.Post(context.Background(), slow.URL, nil); err == nil || time.Since(start) > waitLimit {
		t.Errorf("超时: %v %v", err, time.Since(start))
	}
	c = New(newConfig(t, map[string]string{"hook.retry": "5", "hook.retry_delay": "30"}), nil)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	start = time.Now()
	if _, err := c.Post(ctx, "http://127.0.0.1:1/x", nil); err == nil || time.Since(start) > waitLimit {
		t.Errorf("取消: %v %v", err, time.Since(start))
	}
}

// TestServerStarted 体是整份配置（含 api.secret）加 mediaServerId；开关关闭或地址为空时不发请求。
func TestServerStarted(t *testing.T) {
	r := newReceiver(t)
	cfg := newConfig(t, map[string]string{"hook.enable": "1", "hook.on_server_started": r.srv.URL + "/on_server_started", "api.secret": "sss", "hook.retry": "0"})
	c := New(cfg, nil)
	c.ServerStarted(context.Background())
	r.waitN(t, 1)
	got := r.at(0).body
	if got["api.secret"] != "sss" || got["general.mediaServerId"] == nil || got["mediaServerId"] != cfg.Snapshot().Get(config.KeyMediaServerID) {
		t.Errorf("体: %v", got)
	}
	if len(got) != len(cfg.Snapshot().All())+2 {
		t.Errorf("体的键数 %d，期望配置项数 %d 加 2", len(got), len(cfg.Snapshot().All()))
	}
	for _, off := range []map[string]string{{"hook.enable": "0"}, {"hook.on_server_started": ""}} {
		cfg2 := newConfig(t, map[string]string{"hook.enable": "1", "hook.on_server_started": r.srv.URL})
		if _, err := cfg2.Update(off, nil, filepath.Join(t.TempDir(), "c.ini")); err != nil {
			t.Fatal(err)
		}
		New(cfg2, nil).ServerStarted(context.Background())
	}
	if r.count() != 1 {
		t.Errorf("关闭或地址为空时不应发请求，实际 %d", r.count())
	}
}

// TestServerExited 体里只有自动附加的字段。
func TestServerExited(t *testing.T) {
	r := newReceiver(t)
	cfg := newConfig(t, map[string]string{"hook.enable": "1", "hook.on_server_exited": r.srv.URL, "hook.retry": "0"})
	New(cfg, nil).ServerExited(context.Background())
	r.waitN(t, 1)
	if len(r.at(0).body) != 2 {
		t.Errorf("体: %v", r.at(0).body)
	}
	New(newConfig(t, nil), nil).ServerExited(context.Background())
	if r.count() != 1 {
		t.Error("默认配置不应发请求")
	}
}

// TestKeepalive 按间隔连发多次，体是 {data: 统计}；停止后不再发；热加载后新地址立即生效；启动时地址为空则不启动。
func TestKeepalive(t *testing.T) {
	first, second := newReceiver(t), newReceiver(t)
	cfg := newConfig(t, map[string]string{"hook.enable": "1", "hook.on_server_keepalive": first.srv.URL, "hook.alive_interval": "0.05", "hook.retry": "0"})
	c := New(cfg, nil)
	stop := c.StartKeepalive(context.Background(), func() map[string]any { return map[string]any{"Socket": 1} })
	first.waitN(t, 3)
	if data, _ := first.at(0).body["data"].(map[string]any); data["Socket"] == nil {
		t.Errorf("keepalive 体: %v", first.at(0).body)
	}
	if _, err := cfg.Update(map[string]string{"hook.on_server_keepalive": second.srv.URL}, nil, filepath.Join(t.TempDir(), "c.ini")); err != nil {
		t.Fatal(err)
	}
	second.waitN(t, 1)
	stop()
	stop()
	n := second.count()
	time.Sleep(200 * time.Millisecond) //nolint:forbidigo // 反向断言：停止后确认一段时间内没有新请求，没有可等待的事件
	if second.count() != n {
		t.Error("停止后不应再发")
	}
	noop := New(newConfig(t, nil), nil).StartKeepalive(context.Background(), nil)
	noop()
}

// TestParseHelpers jsonInt 接受整数和没有小数的浮点数，拒绝其他类型。
func TestParseHelpers(t *testing.T) {
	v, err := jsonx.Parse([]byte(`[0, 1.0, 1.5, "1", true, null, 1e30]`))
	if err != nil {
		t.Fatal(err)
	}
	want := []bool{true, true, false, false, false, false, false}
	for i, x := range v.([]any) {
		if _, ok := jsonInt(x); ok != want[i] {
			t.Errorf("jsonInt(%v) ok=%v", x, ok)
		}
	}
}

// TestJSONSeconds second 字段的转换：整数、布尔、缺失、字符串、超范围。
func TestJSONSeconds(t *testing.T) {
	for _, c := range []struct {
		in   any
		want int
	}{
		{json.Number("60"), 60}, {json.Number("-1"), -1}, {json.Number("1.0"), 1}, {true, 1}, {false, 0},
		{nil, 0}, {"60", 0}, {json.Number("99999999999"), 0},
	} {
		if got := jsonSeconds(c.in); got != c.want {
			t.Errorf("jsonSeconds(%#v) = %d, want %d", c.in, got, c.want)
		}
	}
}
