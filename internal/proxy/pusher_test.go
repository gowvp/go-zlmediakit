package proxy

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// pushFixture 每个用例独占注册表和任务，源关闭不影响其他用例。
func pushFixture(t *testing.T, run PushFunc) (*PusherManager, PushOptions) {
	t.Helper()
	r := media.NewRegistry(nil)
	src := media.NewSource("rtmp", media.MediaTuple{Vhost: media.DefaultVhost, App: "live", Stream: "in"}, false, nil)
	if err := r.Register(src); err != nil {
		t.Fatal(err)
	}
	o := PushOptions{Schema: "rtmp", Tuple: src.Tuple(), URL: "rtmp://localhost/live/out"}
	return NewPusherManager(t.Context(), r, run), o
}

// TestPusherManagerRetryLimit 在虚拟时钟下等重试循环退出，核对实际次数和两次重试间隔。
func TestPusherManagerRetryLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var times []time.Time
		finished := make(chan struct{})
		mgr, opt := pushFixture(t, func(ctx context.Context, s PushSession) error {
			if len(times) == 0 {
				s.Published()
			}
			times = append(times, time.Now())
			if len(times) == 3 {
				close(finished)
			}
			return errors.New("断开")
		})
		opt.Retry = 2
		if _, err := mgr.Add(t.Context(), opt); err != nil {
			t.Fatal(err)
		}
		select {
		case <-finished:
		case <-time.After(6 * time.Second):
			t.Fatal("重试未结束")
		}
		synctest.Wait()
		if len(times) != 3 || times[1].Sub(times[0]) != 2*time.Second || times[2].Sub(times[1]) != 3*time.Second || len(mgr.List("")) != 0 {
			t.Fatal(times)
		}
	})
}

// TestPusherManagerRace 同一任务并发添加和查看只能建立一次连接，不同目标应独立关闭。
func TestPusherManagerRace(t *testing.T) {
	var starts atomic.Int32
	mgr, opt := pushFixture(t, func(ctx context.Context, s PushSession) error {
		starts.Add(1)
		s.Published()
		<-ctx.Done()
		return ctx.Err()
	})
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			k, err := mgr.Add(t.Context(), opt)
			if err != nil || len(mgr.List(k)) != 1 {
				t.Errorf("添加失败 %s %v", k, err)
			}
		})
	}
	wg.Wait()
	if starts.Load() != 1 {
		t.Fatal(starts.Load())
	}
	opt.URL += "2"
	key, err := mgr.Add(t.Context(), opt)
	if err != nil || len(mgr.List("")) != 2 || !mgr.Delete(key) || mgr.Delete(key) {
		t.Fatal(err)
	}
	if !mgr.media.Find(opt.Schema, opt.Tuple.Vhost, opt.Tuple.App, opt.Tuple.Stream).Unregister() {
		t.Fatal("源未注销")
	}
	if len(mgr.List("")) != 0 {
		t.Fatal("源断开后残留任务")
	}
}

// TestPusherManagerTimeout 首次握手超时必须移除任务，即便默认允许无限重试。
func TestPusherManagerTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mgr, opt := pushFixture(t, func(ctx context.Context, s PushSession) error { <-ctx.Done(); return context.Cause(ctx) })
		opt.Retry = -1
		opt.Timeout = time.Second
		start := time.Now()
		if _, err := mgr.Add(t.Context(), opt); err == nil || time.Since(start) != opt.Timeout || len(mgr.List("")) != 0 {
			t.Fatal(err)
		}
	})
}

// TestPusherManagerReconnect 模拟无限重试期间再次握手失败，确认恢复后仍可取消，不会留下后续连接。
func TestPusherManagerReconnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		attempts := 0
		connected := make(chan struct{})
		mgr, opt := pushFixture(t, func(ctx context.Context, s PushSession) error {
			attempts++
			if attempts != 2 {
				s.Published()
			}
			if attempts < 3 {
				return errors.New("对端中断")
			}
			close(connected)
			<-ctx.Done()
			return ctx.Err()
		})
		opt.Retry = -1
		key, err := mgr.Add(t.Context(), opt)
		if err != nil {
			t.Fatal(err)
		}
		select {
		case <-connected:
		case <-time.After(6 * time.Second):
			t.Fatal("没有重连")
		}
		info := mgr.List(key)
		if len(info) != 1 || info[0].Retries != 2 || info[0].Status != 0 || !mgr.Delete(key) {
			t.Fatalf("重连结果 %v", info)
		}
		synctest.Wait()
		if attempts != 3 || len(mgr.List("")) != 0 {
			t.Fatalf("关闭后还在重连 %d", attempts)
		}
	})
}
