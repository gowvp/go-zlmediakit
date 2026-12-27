package vod

import (
	"bytes"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
	"github.com/gowvp/go-zlmediakit/internal/rtmpmedia"
)

// playbackEnv 使用真正的注册表和播放环，测试退出时由上下文停止文件读取。
func playbackEnv(t *testing.T) (*media.Registry, *rtmpmedia.Registry, Options) {
	t.Helper()
	cfg := config.New().Snapshot()
	reg := media.NewRegistry(func() media.RegistryConfig { return media.RegistryConfigFrom(cfg) })
	streams := rtmpmedia.NewServiceRegistry(func() rtmpmedia.Config { return rtmpmedia.ConfigFrom(cfg) }, rtmpmedia.Services{Media: reg})
	opt := Options{MediaTuple: media.MediaTuple{Vhost: media.DefaultVhost, App: "live", Stream: "fixture"}, Path: fixture, Protocol: Protocol(cfg)}
	opt.Protocol.EnableHLS = false
	return reg, streams, opt
}

// TestConcurrentLoad 同名并发加载只能成功一次，控制操作和读帧同时执行时也不能发生竞争。
func TestConcurrentLoad(t *testing.T) {
	reg, streams, opt := playbackEnv(t)
	opt.Repeat = true
	var group sync.WaitGroup
	var success atomic.Int32
	for range 8 {
		group.Go(func() {
			if _, err := Load(t.Context(), streams, opt); err == nil {
				success.Add(1)
			}
		})
	}
	group.Wait()
	src := reg.FindAny(opt.Vhost, opt.App, opt.Stream)
	if success.Load() != 1 || src == nil {
		t.Fatalf("成功次数 %d，源 %v", success.Load(), src)
	}
	for i := range 8 {
		group.Go(func() {
			for j := range 20 {
				if !src.Seek(uint32(j*50)) || !src.SetSpeed(float32(i+1)) {
					t.Error("并发控制失败")
					return
				}
			}
		})
	}
	group.Wait()
	if src.Seek(3000) || src.SetSpeed(0) || src.SetSpeed(21) || !src.Close(true) {
		t.Fatal("越界或关闭结果错误")
	}
}

// TestPlaybackClock 通过真实订阅核实倍速改变送帧间隔、回环重发关键帧、跳转后立即恢复播放。
func TestPlaybackClock(t *testing.T) {
	reg, streams, opt := playbackEnv(t)
	opt.Repeat = true
	if duration, err := Load(t.Context(), streams, opt); err != nil || duration != 2000 {
		t.Fatalf("加载 %d %v", duration, err)
	}
	src := reg.FindAny(opt.Vhost, opt.App, opt.Stream)
	if src == nil {
		t.Fatal("未注册播放源")
	}
	sub := src.Attachment().(rtmp.Source).Subscribe()
	defer sub.Close()
	first := nextKey(t, sub)
	start := time.Now()
	if !src.SetSpeed(4) {
		t.Fatal("变速失败")
	}
	loop := nextKey(t, sub)
	if elapsed := time.Since(start); elapsed < 300*time.Millisecond || elapsed > 1200*time.Millisecond {
		t.Fatalf("2 秒文件 4 倍播放耗时 %v", elapsed)
	}
	if !src.SetSpeed(0.1) || !src.Seek(700) {
		t.Fatal("跳转失败")
	}
	seek := nextKey(t, sub)
	if seek.Timestamp != 0 || !bytes.Equal(seek.Payload, first.Payload) || !bytes.Equal(loop.Payload, first.Payload) {
		t.Fatal("回环或跳转未回到首个关键帧")
	}
	if !src.Close(true) {
		t.Fatal("关闭失败")
	}
}

// nextKey 等待真实媒体环的关键帧，超时表示播放时钟停止或跳转没有生效。
func nextKey(t *testing.T, sub rtmp.Subscription) *rtmp.Packet {
	t.Helper()
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	for {
		select {
		case item, ok := <-sub.C():
			if !ok {
				t.Fatalf("播放提前结束 %v", sub.Err())
			}
			if item.Key {
				return item.Data
			}
		case <-deadline.C:
			t.Fatal("关键帧超时")
		}
	}
}

// TestEndOfFile 不循环时等待媒体注销事件，播完后必须允许同名加载。
func TestEndOfFile(t *testing.T) {
	reg, streams, opt := playbackEnv(t)
	opt.Speed = 20
	closed := make(chan struct{}, 1)
	stop := reg.Changed.Subscribe(func(e media.ChangedEvent) {
		if !e.Regist && e.Source.Schema() == media.SchemaRTMP {
			closed <- struct{}{}
		}
	})
	defer stop()
	for range 2 {
		if _, err := Load(t.Context(), streams, opt); err != nil {
			t.Fatal(err)
		}
		select {
		case <-closed:
		case <-time.After(3 * time.Second):
			t.Fatal("播放完毕没有注销")
		}
	}
}

// TestDemand 只有录像目录里的本地文件才应触发按需加载，避免把普通缺流和跨目录请求当成点播。
func TestDemand(t *testing.T) {
	reg, streams, opt := playbackEnv(t)
	root := t.TempDir()
	dir := filepath.Join(root, "mp4_root", "record")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "clip.mp4"), b, 0600); err != nil {
		t.Fatal(err)
	}
	reg.LoadVOD = Demand(t.Context(), config.New(), streams, root)
	info := media.MediaInfo{MediaTuple: opt.MediaTuple, Schema: media.SchemaRTMP}
	info.Stream = "clip.mp4"
	if reg.LoadVOD(info) {
		t.Fatal("普通应用触发点播")
	}
	info.App = "record"
	for _, name := range []string{"bad.mp4", "../clip.mp4", "test.ts"} {
		info.Stream = name
		if reg.LoadVOD(info) {
			t.Fatalf("错误加载 %s", name)
		}
	}
	assertLocalFirst(t, reg, info)
}

// assertLocalFirst 命中本地录像时不广播缺流，文件不存在时则交给已有的回源逻辑处理。
func assertLocalFirst(t *testing.T, reg *media.Registry, info media.MediaInfo) {
	t.Helper()
	misses := 0
	stop := reg.NotFound.Subscribe(func(e media.NotFoundEvent) {
		misses++
		e.Reject()
	})
	defer stop()
	info.Stream = "clip.mp4"
	if reg.FindWait(t.Context(), info, nil) == nil || misses != 0 {
		t.Fatal("本地录像未优先播放")
	}
	info.Stream = "missing.mp4"
	if reg.FindWait(t.Context(), info, nil) != nil || misses != 1 {
		t.Fatal("缺失文件未交给回源")
	}
}

// TestPlaybackPause 让同一来源同时接收暂停、恢复、跳转和调速，确保控制始终转到共享时钟。
func TestPlaybackPause(t *testing.T) {
	reg, streams, opt := playbackEnv(t)
	opt.Repeat = true
	if _, err := Load(t.Context(), streams, opt); err != nil {
		t.Fatal(err)
	}
	src := reg.FindAny(opt.Vhost, opt.App, opt.Stream)
	if src == nil || !src.Pause(true) || !src.Pause(true) {
		t.Fatal("暂停未传给点播源")
	}
	var group sync.WaitGroup
	for i := range 4 {
		group.Go(func() {
			for j := range 20 {
				if !src.Pause(j%2 == 0) || !src.SetSpeed(float32(i+1)) || !src.Seek(uint32(j*50)) {
					t.Error("并发控制失败")
					return
				}
			}
		})
	}
	group.Wait()
	if !src.Pause(false) || !src.Close(true) {
		t.Fatal("恢复或释放失败")
	}
}

// TestConfigRepeat 通过实际点播入口读两秒录像，选择循环播放后应重发第一帧而非结束。
func TestConfigRepeat(t *testing.T) {
	reg, streams, opt := playbackEnv(t)
	cfg := config.New()
	dir, err := filepath.Abs(filepath.Dir(fixture))
	if err != nil {
		t.Fatal(err)
	}
	root, app := filepath.Dir(dir), filepath.Base(dir)
	if _, err := cfg.Update(map[string]string{"protocol.mp4_save_path": filepath.ToSlash(root), "record.appName": app, "record.fileRepeat": "1", "record.sampleMS": "50"}, nil, filepath.Join(t.TempDir(), "config.ini")); err != nil {
		t.Fatal(err)
	}
	info := media.MediaInfo{MediaTuple: opt.MediaTuple, Schema: media.SchemaRTMP}
	info.App, info.Stream = app, filepath.Base(fixture)
	if !Demand(t.Context(), cfg, streams, root)(info) {
		t.Fatal("没有命中录像")
	}
	src := reg.FindAny(info.Vhost, info.App, info.Stream)
	if src == nil {
		t.Fatal("没有登记录像源")
	}
	sub := src.Attachment().(rtmp.Source).Subscribe()
	defer sub.Close()
	first := nextKey(t, sub)
	if !src.SetSpeed(4) {
		t.Fatal("不能加速点播")
	}
	loop := nextKey(t, sub)
	if !bytes.Equal(first.Payload, loop.Payload) || !src.Close(true) {
		t.Fatal("未回到首帧或无法关闭")
	}
}
