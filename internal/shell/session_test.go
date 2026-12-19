package shell

import (
	"context"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/netx"
)

const (
	// rejectedPassword 是 passwordAuth 会拒绝的口令，rejectText 是拒绝时给出的原因。
	rejectedPassword = "wrong"
	rejectText       = "bad password"

	// concurrentClients 是并发用例里同时登录的客户端个数。
	concurrentClients = 16

	// shortIdle 是空闲断开用例里把空闲时长缩短到的值：比 testWait 短得多，连接空闲这么久服务端就该断开。
	shortIdle = 200 * time.Millisecond
)

// passwordAuth 是鉴权桩：口令是 rejectedPassword 时拒绝并给出 rejectText，其余口令一律放行。
// 它没有可变状态，可以被多个会话同时使用。
type passwordAuth struct{}

// ShellLoginEnabled 恒为开启：桩只用来模拟配置了 on_shell_login 的情况。
func (passwordAuth) ShellLoginEnabled() bool { return true }

// ShellLogin 按口令回应：被拒绝的口令返回原因，其余返回空串（放行）。
func (passwordAuth) ShellLogin(_ context.Context, _ hook.Session, _, passwd string) string {
	if passwd == rejectedPassword {
		return rejectText
	}
	return ""
}

// disabledAuth 模拟没有配置 on_shell_login：开关是关的，真被调用校验就是错误。
type disabledAuth struct{ t *testing.T }

// ShellLoginEnabled 恒为关闭。
func (disabledAuth) ShellLoginEnabled() bool { return false }

// ShellLogin 开关关闭时不应该被调用，被调用就让测试失败（并放行，避免卡住会话）。
func (a disabledAuth) ShellLogin(context.Context, hook.Session, string, string) string {
	a.t.Error("on_shell_login 没开启时不应该发起校验")
	return ""
}

// TestSession_loginRetryThenCommands 完整的登录流程：用户名、被拒绝的口令（提示原因并重新输入）、放行的口令，
// 然后在同一条连接上执行 help，最后 exit 断开。
func TestSession_loginRetryThenCommands(t *testing.T) {
	_, addr := startTestServer(t, Options{Auth: passwordAuth{}})
	c := dialShell(t, addr)
	c.send("admin\r\n")
	c.readUntil("Password: ")
	c.send(rejectedPassword + "\r\n")
	c.readUntil("Auth failed(" + rejectText + ")")
	c.send("right\r\n")
	c.readUntil("欢迎来到")
	c.send("help\r\n")
	c.readUntil(helpListing)
	c.send("exit\r\n")
	c.expectClosed()
}

// TestSession_noHookAcceptsAnyPassword 没有配置登录回调（没有鉴权对象，或者开关是关的）时，任何口令都直接放行，不发起校验。
func TestSession_noHookAcceptsAnyPassword(t *testing.T) {
	cases := []struct {
		name string
		auth func(t *testing.T) Auth
	}{
		{"没有鉴权对象", func(*testing.T) Auth { return nil }},
		{"开关关闭", func(t *testing.T) Auth { return disabledAuth{t} }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, addr := startTestServer(t, Options{Auth: tc.auth(t)})
			c := dialShell(t, addr)
			c.send("admin\r\nanything\r\n")
			c.readUntil("欢迎来到")
			c.readUntil("admin@")
		})
	}
}

// TestSession_credentialsReachAuth 交给鉴权的内容：用户名、口令、对端的地址和端口、连接编号。
func TestSession_credentialsReachAuth(t *testing.T) {
	auth := &recordAuth{}
	_, addr := startTestServer(t, Options{Auth: auth})
	c := dialShell(t, addr)
	c.send("admin\r\nsecret\r\n")
	c.readUntil("欢迎来到")
	got, local := auth.call(t, 0), c.conn.LocalAddr().(*net.TCPAddr)
	if got.user != "admin" || got.passwd != "secret" {
		t.Errorf("账号口令不对: %+v", got)
	}
	if got.session.IP != "127.0.0.1" || got.session.Port != local.Port || got.session.ID == "" {
		t.Errorf("对端信息不对: %+v，客户端本地端口 %d", got.session, local.Port)
	}
}

// TestSession_ctrlC 收到 Ctrl+C（IAC IP IAC）就发告别语并断开；它出现在别的内容后面也一样。
func TestSession_ctrlC(t *testing.T) {
	_, addr := startTestServer(t, Options{})
	c := dialShell(t, addr)
	c.send("ab" + ctrlC)
	c.readUntil("Bye bye!")
	c.expectClosed()
}

// TestSession_requestLimit 请求大小上限：一段数据达到上限，或者没成行的残留加上新数据达到上限，都不回话直接断开；
// 低于上限正常处理。
func TestSession_requestLimit(t *testing.T) {
	cfg := limitConfig(t, "64")
	t.Run("一段数据达到上限", func(t *testing.T) {
		_, addr := startTestServer(t, Options{Config: cfg})
		c := dialShell(t, addr)
		c.send(strings.Repeat("a", 64))
		c.expectClosed()
	})
	t.Run("低于上限正常处理", func(t *testing.T) {
		_, addr := startTestServer(t, Options{Config: cfg})
		c := dialShell(t, addr)
		c.send(strings.Repeat("a", 61) + "\r\n")
		c.readUntil("Password: ")
	})
	t.Run("没成行的残留也计入", func(t *testing.T) {
		_, addr := startTestServer(t, Options{Config: cfg})
		c := dialShell(t, addr)
		c.send(strings.Repeat("a", 40))
		c.send(strings.Repeat("a", 30))
		c.expectClosed()
	})
}

// TestSession_concurrentSessions 多个客户端同时登录、执行命令、退出，互不影响（配合 -race 查数据竞争）；结束后会话登记表清空。
func TestSession_concurrentSessions(t *testing.T) {
	auth := &recordAuth{}
	sessions := netx.NewRegistry()
	_, addr := startTestServer(t, Options{Auth: auth, Sessions: sessions})
	errs := make(chan error, concurrentClients)
	for i := range concurrentClients {
		go func() {
			errs <- runClient(addr, []clientStep{
				{send: fmt.Sprintf("user%d\r\n", i), want: "Password: "},
				{send: "pw\r\n", want: "欢迎来到"},
				{send: "help\r\n", want: helpListing},
				{send: "exit\r\n"},
			})
		}()
	}
	for range concurrentClients {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	if got := auth.calls.Load(); got != concurrentClients {
		t.Errorf("校验次数 %d，期望 %d", got, concurrentClients)
	}
	waitFor(t, "会话登记表清空", func() bool { return sessions.Len() == 0 })
}

// TestSession_idleTimeout 连接空闲超过空闲时长，服务端断开它（官方版是 5 分钟，这里缩短以便测试）。
func TestSession_idleTimeout(t *testing.T) {
	_, addr := startTestServer(t, Options{IdleTimeout: shortIdle})
	c := dialShell(t, addr)
	c.expectClosed()
}
