package httpclient

import (
	"context"
	"errors"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/netx"
)

// TestErrCode_networkFailures 各种网络层失败要带上官方版 SockException 的错误码，文字保持不变：
// 三种超时是 2，连接被拒绝是 3，响应没收完就被对端关闭是 1。
func TestErrCode_networkFailures(t *testing.T) {
	silent := startRaw(t, func(int, string) []byte { return nil })
	headerOnly := startRaw(t, func(int, string) []byte { return []byte("HTTP/1.1 200 OK\r\nContent-Length: 10\r\n\r\n") })
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	refused := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name     string
		url      string
		opts     Options
		wantText string
		wantCode int
	}{
		{"等响应头超时", "http://" + silent.addr() + "/", Options{HeaderTimeout: 100 * time.Millisecond}, errTextHeaderTimeout, netx.SockTimeout},
		{"等响应体超时", "http://" + headerOnly.addr() + "/", Options{BodyTimeout: 100 * time.Millisecond}, errTextBodyTimeout, netx.SockTimeout},
		{"总超时", "http://" + silent.addr() + "/", Options{CompleteTimeout: 100 * time.Millisecond}, errTextCompleteTimeout, netx.SockTimeout},
		{"连接被拒绝", "http://" + refused + "/", Options{}, "connection refused", netx.SockRefused},
		{"没声明长度也没数据就关闭", "http://" + closingServer(t, "HTTP/1.1 200 OK\r\n\r\n") + "/", Options{}, errTextEOF, netx.SockEOF},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := New().Do(context.Background(), c.url, c.opts)
			if err == nil || err.Error() != c.wantText {
				t.Fatalf("err = %v，想要文字 %q", err, c.wantText)
			}
			if got := ErrCode(err); got != c.wantCode {
				t.Fatalf("ErrCode = %d，想要 %d", got, c.wantCode)
			}
		})
	}
}

// TestErrCode_other 不是网络层产生的错误（地址非法、响应体过大、普通错误、被包裹的错误、空错误）：
// 不带码的都按「其他错误」255；被 fmt.Errorf 包裹的网络错误仍能取到原来的码。
func TestErrCode_other(t *testing.T) {
	_, err := New().Do(context.Background(), "ftp://x/", Options{})
	if err == nil || ErrCode(err) != netx.SockOther {
		t.Fatalf("非法地址: err=%v code=%d", err, ErrCode(err))
	}
	if got := ErrCode(errBodyTooLarge); got != netx.SockOther {
		t.Fatalf("响应体过大: code=%d", got)
	}
	if got := ErrCode(errors.New("随便什么错误")); got != netx.SockOther {
		t.Fatalf("普通错误: code=%d", got)
	}
	if got := ErrCode(nil); got != netx.SockOther {
		t.Fatalf("空错误: code=%d", got)
	}
	wrapped := fmt.Errorf("外层: %w", timeoutError(errTextHeaderTimeout))
	if got := ErrCode(wrapped); got != netx.SockTimeout {
		t.Fatalf("被包裹的超时: code=%d", got)
	}
}
