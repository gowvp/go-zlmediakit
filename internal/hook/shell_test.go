package hook

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

// shellTestSession 是 Shell 登录用例里用的连接信息。
var shellTestSession = Session{IP: "192.0.2.7", Port: 40123, ID: "7-42"}

// shellConfig 返回把 on_shell_login 指到 url、不重试的配置：重试规则在 TestRetryRules 里已经测过，这里只看 Shell 登录的结果文字。
func shellConfig(t *testing.T, url string) map[string]string {
	t.Helper()
	return map[string]string{"hook.enable": "1", "hook.on_shell_login": url, "hook.retry": "0"}
}

// TestShellLoginEnabled 总开关打开并且 on_shell_login 的地址不为空，才算开启；任何一项缺了，Shell 登录就不做校验。
func TestShellLoginEnabled(t *testing.T) {
	cases := []struct {
		name string
		cfg  map[string]string
		want bool
	}{
		{"默认配置", nil, false},
		{"开关打开且有地址", map[string]string{"hook.enable": "1", "hook.on_shell_login": "http://x/y"}, true},
		{"开关打开但地址为空", map[string]string{"hook.enable": "1", "hook.on_shell_login": ""}, false},
		{"有地址但开关关闭", map[string]string{"hook.enable": "0", "hook.on_shell_login": "http://x/y"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := New(newConfig(t, tc.cfg), nil)
			if got := c.ShellLoginEnabled(); got != tc.want {
				t.Errorf("ShellLoginEnabled = %v，期望 %v", got, tc.want)
			}
		})
	}
}

// TestShellLoginRequest 放行时返回空串；请求体是 ip、port、id、user_name、passwd 加自动补的 mediaServerId 和 hook_index，请求头是 JSON。
func TestShellLoginRequest(t *testing.T) {
	r := newReceiver(t)
	c := New(newConfig(t, shellConfig(t, r.srv.URL+"/index/hook/on_shell_login")), nil)
	if got := c.ShellLogin(context.Background(), shellTestSession, "admin", "secret"); got != "" {
		t.Fatalf("放行时应返回空串，得到 %q", got)
	}
	got := r.at(0)
	want := map[string]string{
		"ip": "192.0.2.7", "port": "40123", "id": "7-42", "user_name": "admin", "passwd": "secret", "hook_index": "0",
	}
	for key, value := range want {
		if fmt.Sprint(got.body[key]) != value {
			t.Errorf("体里 %s = %v，期望 %s", key, got.body[key], value)
		}
	}
	if _, ok := got.body["mediaServerId"]; !ok {
		t.Errorf("体里缺 mediaServerId: %v", got.body)
	}
	if got.header.Get("Content-Type") != "application/json" {
		t.Errorf("请求头不对: %v", got.header)
	}
}

// TestShellLoginFailureText 校验失败时返回的文字和官方版一致（原样显示给登录的人）：业务拒绝、状态码、非 JSON、code 类型不对、连不上。
func TestShellLoginFailureText(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"拒绝且带 msg", 200, `{"code":-1,"msg":"denied"}`, `[auth failed]: code:-1 msg:"denied"`},
		{"拒绝没有 msg", 200, `{"code":5}`, `[auth failed]: code:5 msg:null`},
		{"状态码不是 200", 500, `oops`, `[bad http status code]:500`},
		{"应答不是 JSON", 200, `not json`, `[parse json failed]:`},
		{"code 是字符串", 200, `{"code":"0"}`, `[json code]:code not int:"0"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newReceiver(t, textReply(tc.status, tc.body))
			c := New(newConfig(t, shellConfig(t, r.srv.URL)), nil)
			if got := c.ShellLogin(context.Background(), shellTestSession, "u", "p"); !strings.HasPrefix(got, tc.want) {
				t.Errorf("失败文字 %q，期望前缀 %q", got, tc.want)
			}
		})
	}
}

// TestShellLoginNetworkError 业务服务连不上时返回网络错误文字，不会被当成放行。
func TestShellLoginNetworkError(t *testing.T) {
	c := New(newConfig(t, shellConfig(t, "http://127.0.0.1:1/index/hook/on_shell_login")), nil)
	if got := c.ShellLogin(context.Background(), shellTestSession, "u", "p"); !strings.HasPrefix(got, "[network err]:") {
		t.Errorf("连不上时的文字 %q", got)
	}
}

// TestShellLoginSpecialCharacters 用户名和密码里的引号、反斜杠、尖括号、中文原样送到业务服务，请求体里非 ASCII 字符写成 \uXXXX。
func TestShellLoginSpecialCharacters(t *testing.T) {
	r := newReceiver(t)
	c := New(newConfig(t, shellConfig(t, r.srv.URL)), nil)
	user, passwd := "张三\"\\<&>", "密\"码\\ \u00e9 <&>"
	if got := c.ShellLogin(context.Background(), shellTestSession, user, passwd); got != "" {
		t.Fatalf("放行时应返回空串，得到 %q", got)
	}
	got := r.at(0)
	if got.body["user_name"] != user || got.body["passwd"] != passwd {
		t.Errorf("账号密码没有原样送到: %v %v", got.body["user_name"], got.body["passwd"])
	}
	if !strings.Contains(got.raw, `\u5f20\u4e09`) {
		t.Errorf("非 ASCII 字符应写成 \\uXXXX: %q", got.raw)
	}
}

// TestShellLoginCanceled 会话已经结束、ctx 被取消时返回非空的失败文字，调用方不会把「没问完」当成放行。
func TestShellLoginCanceled(t *testing.T) {
	r := newReceiver(t, textReply(500, "x"))
	cfg := shellConfig(t, r.srv.URL)
	cfg["hook.retry"], cfg["hook.retry_delay"] = "5", "30"
	c := New(newConfig(t, cfg), nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-r.arrived // 第一次请求到达：不管取消时请求还在途中、还是已经进了 30 秒的重试等待，都不能得到放行
		cancel()
	}()
	done := make(chan string, 1)
	go func() { done <- c.ShellLogin(ctx, shellTestSession, "u", "p") }()
	select {
	case got := <-done:
		if got == "" {
			t.Error("取消后不应返回放行")
		}
	case <-time.After(waitLimit):
		t.Fatal("取消 ctx 后 ShellLogin 没有及时返回")
	}
}
