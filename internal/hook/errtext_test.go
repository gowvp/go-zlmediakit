package hook

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestParseFailText 应答体不是合法 JSON 时，错误文字是官方版 jsoncpp 的报错原文（逐字，含行列号和结尾换行）：
// 开头就不是值（纯文本、HTML、空体）报「value, object or array expected」，对象写到一半报缺少成员名。
func TestParseFailText(t *testing.T) {
	const syntax = "[parse json failed]:* Line 1, Column 1\n  Syntax error: value, object or array expected.\n"
	cases := []struct {
		name, body, want string
	}{
		{"纯文本", "not json", syntax},
		{"成功字样", "ok", syntax},
		{"HTML", "<html></html>", syntax},
		{"空体", "", syntax},
		{"对象写到一半", `{"code":0,`, "[parse json failed]:* Line 1, Column 11\n  Missing '}' or object member name\n"},
		{"缺少逗号", `{"code":0 "msg":""}`, "[parse json failed]:* Line 1, Column 11\n  Missing ',' or '}' in object declaration\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newReceiver(t, textReply(200, tc.body))
			c := New(newConfig(t, map[string]string{"hook.retry": "0"}), nil)
			_, err := c.Post(context.Background(), r.srv.URL, nil)
			he, ok := err.(*Error)
			if !ok || he.Msg != tc.want || !he.Retryable {
				t.Fatalf("err = %#v，想要文字 %q 且可重试", err, tc.want)
			}
		})
	}
}

// TestParseFailTextFallback jsoncpp 能解析、但 jsonx.Parse 不接受的畸形写法（官方版不会报错），
// 没有官方原文可用，退回 jsonx.Parse 自己的报错，不能返回空文字。
func TestParseFailTextFallback(t *testing.T) {
	r := newReceiver(t, textReply(200, `{"code":0,"x":1.}`))
	c := New(newConfig(t, map[string]string{"hook.retry": "0"}), nil)
	_, err := c.Post(context.Background(), r.srv.URL, nil)
	he, ok := err.(*Error)
	if !ok || len(he.Msg) <= len("[parse json failed]:") || he.Msg[:20] != "[parse json failed]:" {
		t.Fatalf("err = %#v", err)
	}
}

// TestNetworkErrText 网络层失败的文字是「[network err]:错误码(原因)」：超时是 2、连接被拒绝是 3，
// 错误码和原因都和官方版 SockException 的输出一致。
func TestNetworkErrText(t *testing.T) {
	c := New(newConfig(t, map[string]string{"hook.retry": "0"}), nil)
	_, err := c.Post(context.Background(), "http://127.0.0.1:1/x", nil)
	if he, ok := err.(*Error); !ok || he.Msg != "[network err]:3(connection refused)" {
		t.Fatalf("连接被拒绝: %#v", err)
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
	_, err = c.Post(context.Background(), slow.URL, nil)
	if he, ok := err.(*Error); !ok || he.Msg != "[network err]:2(wait http response complete timeout)" || !he.Retryable {
		t.Fatalf("超时: %#v", err)
	}
}
