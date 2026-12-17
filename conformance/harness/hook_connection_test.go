package harness

import "testing"

// keepAliveReplyCases 是脚本应答里“不要求关闭连接”的几种头：连接都必须保持，
// 同一条连接上能连续收到两次应答。
var keepAliveReplyCases = []struct {
	name    string
	headers []Header
}{
	{name: "Connection 是 keep-alive", headers: []Header{{"Connection", "keep-alive"}}},
	{name: "别的头的值里碰巧含有 close 字样", headers: []Header{{"X-Note", "disclosed"}}},
	{name: "没有 Connection 头", headers: []Header{{"Content-Type", "application/json"}}},
}

// TestHookServer_replyKeepsConnection 只有应答里的 Connection 头要求 close 才关闭连接，
// Connection: keep-alive 或别的头的值里含 close 字样都不关。
func TestHookServer_replyKeepsConnection(t *testing.T) {
	for _, tc := range keepAliveReplyCases {
		t.Run(tc.name, func(t *testing.T) {
			h := StartHookServer(t)
			h.SetHandler("/index/hook/on_a", HookHandler{Headers: tc.headers})
			conn := dialHook(t, h)
			for i := 1; i <= 2; i++ {
				resp, err := conn.RoundTrip(hookPost("/index/hook/on_a", "n"))
				if err != nil || resp.Status != 200 {
					t.Fatalf("第 %d 个请求: 状态 %d 错误 %v", i, resp.Status, err)
				}
			}
		})
	}
}

// TestConnectionClose 只有头名是 Connection 且值含 close（大小写不敏感）才算要求关闭连接。
func TestConnectionClose(t *testing.T) {
	cases := []struct {
		name    string
		headers []Header
		want    bool
	}{
		{name: "Connection: close", headers: []Header{{"Connection", "close"}}, want: true},
		{name: "大小写不敏感", headers: []Header{{"connection", "Close"}}, want: true},
		{name: "多个值里带 close", headers: []Header{{"Connection", "TE, close"}}, want: true},
		{name: "Connection: keep-alive", headers: []Header{{"Connection", "keep-alive"}}, want: false},
		{name: "别的头里有 close", headers: []Header{{"X-Note", "close"}}, want: false},
		{name: "没有头", headers: nil, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := connectionClose(tc.headers); got != tc.want {
				t.Fatalf("connectionClose(%+v) = %v，期望 %v", tc.headers, got, tc.want)
			}
		})
	}
}
