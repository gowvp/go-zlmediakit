package rtpserver

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/media"
)

// blockedNoneReaderHooks 在实际读取总人数之前阻塞无人回调，保证并发时序不依赖固定等待。
type blockedNoneReaderHooks struct {
	fakeHooks
	opt     media.ProtocolOption
	entered chan struct{}
	release chan struct{}
	calls   atomic.Int32
}

// Publish 用测试专用协议选项建立媒体来源，录制可配置为观众。
func (h *blockedNoneReaderHooks) Publish(context.Context, media.MediaInfo, media.OriginType, hook.Session) (media.ProtocolOption, error) {
	return h.opt, nil
}

// StreamNoneReader 发布已进入通知的事件，等测试明确允许应答，再返回 close=true。
func (h *blockedNoneReaderHooks) StreamNoneReader(ctx context.Context, _ *media.Source, _ bool) bool {
	h.calls.Add(1)
	select {
	case h.entered <- struct{}{}:
	default:
	}
	select {
	case <-h.release:
		return true
	case <-ctx.Done():
		return false
	}
}

// noneReaderRig 搭建实际国标解包、复用器和媒体注册表，输出读者数及 MP4 录制可由测试控制。
type noneReaderRig struct {
	p        *Process
	env      *Env
	out      *fakeHLSOutput
	src      *media.Source
	h        *blockedNoneReaderHooks
	release  func()
	detaches atomic.Int32
}

// newNoneReaderRig 让真实媒体源登记完成；较长的自然计时让测试可以直接驱动本次回调。
func newNoneReaderRig(t *testing.T, mp4AsPlayer bool) *noneReaderRig {
	t.Helper()
	env, out := newHLSEnv(t, nil, map[string]string{"general.streamNoneReaderDelayMS": "60000"})
	h := &blockedNoneReaderHooks{opt: media.NewProtocolOption(env.Config.Snapshot()), entered: make(chan struct{}, 1), release: make(chan struct{})}
	h.opt.MP4AsPlayer = mp4AsPlayer
	h.opt.EnableMP4 = false
	env.Hooks = h
	env.Outputs[media.OutputMP4] = func(media.MediaTuple, media.ProtocolOption) media.Output { return &fakeHLSOutput{} }
	r := &noneReaderRig{env: env, out: out, h: h, release: sync.OnceFunc(func() { close(h.release) })}
	t.Cleanup(r.release)
	r.p = newProcess(env, testTuple, TrackAll)
	t.Cleanup(r.p.Close)
	r.p.SetOnDetach(func(err error) {
		if !errors.Is(err, ErrShutdown) {
			t.Error("unexpected detach reason", err)
		}
		r.detaches.Add(1)
	})
	if err := feed(r.p, true, psPackets(t, 118, 30)); err != nil {
		t.Fatal(err)
	}
	eventually(t, "real GB source registered", func() bool {
		r.src = env.Registry.FindAny(testTuple.Vhost, testTuple.App, testTuple.Stream)
		return r.src != nil
	})
	return r
}

// beginNoneReader 在同一个收流对象上触发真实无人回调逻辑，等待接收方开始阻塞。
func (r *noneReaderRig) beginNoneReader(t *testing.T) <-chan struct{} {
	t.Helper()
	done := make(chan struct{})
	go func() { r.p.onNoneReader(false); close(done) }()
	select {
	case <-r.h.entered:
	case <-time.After(waitLimit):
		t.Fatal("无人观看回调未进入")
	}
	return done
}

// finishNoneReader 明确放行 Hook，应答返回后才能观察是否执行了 detach。
func (r *noneReaderRig) finishNoneReader(t *testing.T, done <-chan struct{}) {
	t.Helper()
	r.release()
	select {
	case <-done:
	case <-time.After(waitLimit):
		t.Fatal("无人观看回调未返回")
	}
}

// TestProcessLateNoneReaderForcedClose 回调等待中增加任意协议真实总读者不误断，且显式强制关闭仍生效。
func TestProcessLateNoneReaderForcedClose(t *testing.T) {
	r := newNoneReaderRig(t, false)
	done := r.beginNoneReader(t)
	r.out.readers.Store(2)
	if got := r.src.TotalReaderCount(); got != 2 {
		t.Fatalf("汇总读者数 %d", got)
	}
	r.finishNoneReader(t, done)
	if n := r.detaches.Load(); n != 0 {
		t.Fatal("迟到回调断开在播源", n)
	}
	if r.src.Close(false) || r.detaches.Load() != 0 {
		t.Fatal("非强制关闭断开在播源")
	}
	if !r.src.Close(true) || r.detaches.Load() != 1 {
		t.Fatal("强制关闭没有正常移除")
	}
	if n := r.h.calls.Load(); n != 1 {
		t.Fatal("关流重复调用无人回调", n)
	}
}

// TestProcessLateNoneReaderRecording 录制被配置为观众时，等待中的关流响应不得停止新开始的录像。
func TestProcessLateNoneReaderRecording(t *testing.T) {
	r := newNoneReaderRig(t, true)
	done := r.beginNoneReader(t)
	if !r.src.SetupRecord(media.OutputMP4, true, "", 0) || !r.src.IsOutputRecording(media.OutputMP4) || r.src.TotalReaderCount() != 1 {
		t.Fatal("MP4 录像没有正常计入观众")
	}
	r.finishNoneReader(t, done)
	if r.detaches.Load() != 0 || !r.src.IsOutputRecording(media.OutputMP4) {
		t.Fatal("迟到回调误停录像")
	}
	if !r.src.SetupRecord(media.OutputMP4, false, "", 0) || r.src.TotalReaderCount() != 0 {
		t.Fatal("停止录像未释放读者")
	}
	r.p.onNoneReader(false)
	if r.detaches.Load() != 1 || r.h.calls.Load() != 2 {
		t.Fatal("录像停止后无人回调未正常关闭")
	}
}

// TestProcessLateNoneReaderReplacedSource 旧源在回调期间被替换时，不得损坏同名的新收流对象。
func TestProcessLateNoneReaderReplacedSource(t *testing.T) {
	r := newNoneReaderRig(t, false)
	done := r.beginNoneReader(t)
	r.p.Close()
	next := newProcess(r.env, testTuple, TrackAll)
	defer next.Close()
	var detached atomic.Bool
	next.SetOnDetach(func(error) { detached.Store(true) })
	if err := feed(next, true, psPackets(t, 119, 30)); err != nil {
		t.Fatal(err)
	}
	var replacement *media.Source
	eventually(t, "同名新源已登记", func() bool {
		replacement = r.env.Registry.FindAny(testTuple.Vhost, testTuple.App, testTuple.Stream)
		return replacement != nil && replacement != r.src
	})
	r.finishNoneReader(t, done)
	if detached.Load() || r.env.Registry.FindAny(testTuple.Vhost, testTuple.App, testTuple.Stream) != replacement {
		t.Fatal("旧回调误关或误删同名新流")
	}
	if r.h.calls.Load() != 1 {
		t.Fatal("旧回调重复执行")
	}
}
