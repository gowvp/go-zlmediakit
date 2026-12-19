package hook

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// nonObjectBodies 是 JSON 合法、但不是对象也不是 null 的几种应答体：官方版读 code 时会抛异常。
var nonObjectBodies = []string{`[]`, `"x"`, `1`, `true`}

// noReplyClient 创建一个只开 url 对应回调、不重试以外都用默认值的客户端，所有回调都指向 r，应答体由 r 决定。
func noReplyClient(t *testing.T, r *receiver) *Client {
	t.Helper()
	return New(newConfig(t, map[string]string{
		"hook.enable": "1", "hook.retry": "2", "hook.retry_delay": "0.01", "hook.timeoutSec": "5",
		"hook.on_publish": r.srv.URL, "hook.on_play": r.srv.URL, "hook.on_http_access": r.srv.URL,
		"hook.on_shell_login": r.srv.URL, "hook.on_stream_not_found": r.srv.URL, "hook.on_server_keepalive": r.srv.URL,
	}), nil)
}

// expectPending 断言 done 在 pendingCheck 内没有任何结果，随后调用 cancel，并要求在 waitLimit 内返回。
func expectPending(t *testing.T, done <-chan struct{}, cancel context.CancelFunc) {
	t.Helper()
	select {
	case <-done:
		t.Fatal("应一直挂起，却返回了")
	case <-time.After(pendingCheck):
	}
	cancel()
	select {
	case <-done:
	case <-time.After(waitLimit):
		t.Fatal("取消 ctx 后调用没有返回")
	}
}

// TestNonObjectResponseNoReply 没有人在等应答的调用（Post）遇到应答体不是对象：官方版没有人等这个回调，
// 所以这里立即返回 errNoReply，不重试、不挂起，也不会在进程里留下一直等下去的 goroutine。
func TestNonObjectResponseNoReply(t *testing.T) {
	for _, body := range nonObjectBodies {
		t.Run(body, func(t *testing.T) {
			r := newReceiver(t, textReply(200, body), textReply(200, body), textReply(200, body))
			c := noReplyClient(t, r)
			done := make(chan error, 1)
			go func() {
				_, err := c.Post(t.Context(), r.srv.URL, nil)
				done <- err
			}()
			select {
			case err := <-done:
				if !errors.Is(err, errNoReply) {
					t.Errorf("err = %v，期望 errNoReply", err)
				}
			case <-time.After(waitLimit):
				t.Fatal("Post 不该为这种应答挂起")
			}
			if r.count() != 1 {
				t.Errorf("请求次数 %d，这种应答不应重试", r.count())
			}
		})
	}
}

// TestNotificationCallsDoNotHang 通知类回调（保活等 report、先播后推的 on_stream_not_found）遇到应答体不是对象：
// 只记日志就返回，结果和失败一样（不关播放）。
func TestNotificationCallsDoNotHang(t *testing.T) {
	r := newReceiver(t, textReply(200, `[]`), textReply(200, `[]`))
	c := noReplyClient(t, r)
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.report(t.Context(), r.srv.URL, map[string]any{"k": "v"})
		if c.StreamNotFound(t.Context(), testInfo(), testSession) {
			t.Error("应答体不是对象时不该关闭播放")
		}
	}()
	select {
	case <-done:
	case <-time.After(waitLimit):
		t.Fatal("通知类回调不该为这种应答挂起")
	}
}

// waitingCalls 列出调用方在等应答的四个回调，每项发起一次调用，并断言被取消之后得到的是失败（取消原因），不是放行。
func waitingCalls(t *testing.T) map[string]func(context.Context, *Client) {
	return map[string]func(context.Context, *Client){
		"on_publish": func(ctx context.Context, c *Client) {
			if _, err := c.Publish(ctx, testInfo(), media.OriginRTMPPush, testSession); err == nil {
				t.Error("Publish 应得到取消原因")
			}
		},
		"on_play": func(ctx context.Context, c *Client) {
			if err := c.Play(ctx, testInfo(), testSession); err == nil {
				t.Error("Play 应得到取消原因")
			}
		},
		"on_http_access": func(ctx context.Context, c *Client) {
			if res := c.HTTPAccess(ctx, AccessRequest{Path: "/x"}); res.Err == "" {
				t.Error("HTTPAccess 应得到取消原因")
			}
		},
		"on_shell_login": func(ctx context.Context, c *Client) {
			if c.ShellLogin(ctx, testSession, "u", "p") == "" {
				t.Error("ShellLogin 应得到取消原因")
			}
		},
	}
}

// TestWaitingCallsHangOnNonObject 调用方在等应答的回调（推流鉴权、播放鉴权、HTTP 访问鉴权、Shell 登录鉴权）遇到应答体不是对象：
// 官方版回调永远不会被调用，等候的一方一直挂着；这里同样挂起，直到 ctx 结束（连接断开）才返回，并且不重试。
func TestWaitingCallsHangOnNonObject(t *testing.T) {
	for name, call := range waitingCalls(t) {
		t.Run(name, func(t *testing.T) {
			r := newReceiver(t, textReply(200, `[]`), textReply(200, `[]`))
			c := noReplyClient(t, r)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan struct{})
			go func() {
				defer close(done)
				call(ctx, c)
			}()
			r.waitN(t, 1)
			expectPending(t, done, cancel)
			if r.count() != 1 {
				t.Errorf("请求次数 %d，挂起的请求不应重试", r.count())
			}
		})
	}
}

// rtspReplyClient 使用与官方对照相同的单次应答，保证失败回退不被下一次成功回复掩盖。
func rtspReplyClient(t *testing.T, r *receiver) *Client {
	t.Helper()
	return New(newConfig(t, map[string]string{
		"hook.enable": "1", "hook.retry": "0", "hook.timeoutSec": "4",
		"hook.on_rtsp_realm": r.srv.URL, "hook.on_rtsp_auth": r.srv.URL,
	}), nil)
}

// TestRtspInvalidResponse 验证坏 JSON 和 null 都立即进入鉴权回退，和官方 DESCRIBE 返回 401 一致。
func TestRtspInvalidResponse(t *testing.T) {
	for _, body := range []string{"oops", "null"} {
		t.Run(body, func(t *testing.T) {
			r := newReceiver(t, textReply(200, body), textReply(200, body))
			c := rtspReplyClient(t, r)
			ctx, cancel := context.WithTimeout(t.Context(), waitLimit)
			defer cancel()
			if got := c.RtspRealm(ctx, testInfo(), testSession); got != UnAuthedRealm {
				t.Fatalf("取域失败时应返回占位域，得到 %q", got)
			}
			res, err := c.RtspAuth(ctx, testInfo(), testSession, "zlm_realm", "admin", true)
			if err == nil || res.Encrypted || len(res.Passwd) != 12 || ctx.Err() != nil || r.count() != 2 {
				t.Fatalf("应立即得到随机错密码，请求 %d 次，错误 %v，上下文 %v", r.count(), err, ctx.Err())
			}
		})
	}
}

// TestRtspNonObjectResponse 验证取域和取密码时，合法非对象 JSON 让鉴权等待连接结束，取消后要释放且不能放行。
func TestRtspNonObjectResponse(t *testing.T) {
	for _, stage := range []string{"realm", "auth"} {
		for _, body := range nonObjectBodies {
			t.Run(stage+"/"+body, func(t *testing.T) {
				t.Parallel()
				r := newReceiver(t, textReply(200, body))
				c := rtspReplyClient(t, r)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan struct{})
				go func() {
					defer close(done)
					if stage == "realm" {
						if c.RtspRealm(ctx, testInfo(), testSession) != UnAuthedRealm {
							t.Error("取消取域后不能放行")
						}
						return
					}
					res, err := c.RtspAuth(ctx, testInfo(), testSession, "zlm_realm", "admin", true)
					if !errors.Is(err, context.Canceled) || res.Encrypted || len(res.Passwd) != 12 {
						t.Errorf("取消后应返回错误和随机错密码，得到错误 %v", err)
					}
				}()
				r.waitN(t, 1)
				expectPending(t, done, cancel)
				if r.count() != 1 {
					t.Errorf("等待回复期间不应重试，收到 %d 次请求", r.count())
				}
			})
		}
	}
}
