package hook

import "context"

// keyOnShellLogin 是 on_shell_login 的地址配置键。
const keyOnShellLogin = "hook.on_shell_login"

// ShellLoginEnabled 返回 on_shell_login 是否开启（总开关打开且地址不为空）。
// 没开启时 Shell 登录不做校验，账号密码填什么都能进。
func (c *Client) ShellLoginEnabled() bool { return c.Enabled(keyOnShellLogin) }

// ShellLogin 发送 on_shell_login 询问某个账号密码能不能登录 Shell。调用前要先确认 ShellLoginEnabled。
// 返回空串表示放行；校验失败（网络错误、状态码不是 200、响应不是合法的 JSON、code 不是 0 等）时返回失败原因，
// 由 Shell 原样显示给登录的人。同步等待响应，所以要放在后台 goroutine 里调用。
func (c *Client) ShellLogin(ctx context.Context, s Session, user, passwd string) string {
	body := map[string]any{"ip": s.IP, "port": s.Port, "id": s.ID, "user_name": user, "passwd": passwd}
	if _, err := c.postAwait(ctx, c.cfg.Snapshot().Get(keyOnShellLogin), body); err != nil {
		return err.Error()
	}
	return ""
}
