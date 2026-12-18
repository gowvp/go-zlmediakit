package hls

import (
	"context"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// hlsInfo 返回播放某路 hls 流的请求信息；schema 故意写成别的协议，Find 要自己改成 hls。
func hlsInfo(app, stream string) media.MediaInfo {
	return media.MediaInfo{MediaTuple: tupleOf(app, stream), Schema: media.SchemaRTMP}
}

// TestService_Find 按流标识找已登记的 hls 流：协议一律按 hls 找，找到的是挂在流上的 Media。
func TestService_Find(t *testing.T) {
	te := newTestEnv(t, nil)
	svc := NewService(te.Env)
	m := te.newRecorder(tupleOf("live", "s"), te.option()).media
	m.SetIndex("A")
	if got := svc.Find(t.Context(), hlsInfo("live", "s"), testSock); got != m {
		t.Fatalf("Find = %v，期望已登记的流", got)
	}
}

// TestService_FindMissing 流不在线：等 general.maxStreamWaitMS 之后返回 nil，等待期间会发出「流不存在」事件。
func TestService_FindMissing(t *testing.T) {
	te := newTestEnv(t, map[string]string{"general.maxStreamWaitMS": "20"})
	svc := NewService(te.Env)
	events := make(chan media.NotFoundEvent, 1)
	te.Registry.NotFound.Subscribe(func(e media.NotFoundEvent) { events <- e })
	if got := svc.Find(t.Context(), hlsInfo("live", "none"), testSock); got != nil {
		t.Fatalf("流不在线应返回 nil：%v", got)
	}
	select {
	case e := <-events:
		if e.Info.Schema != schemaHLS || e.Info.Stream != "none" || e.Sock == nil || e.Sock.Identifier != "sess-1" {
			t.Fatalf("流不存在事件 %+v", e)
		}
	default:
		t.Fatal("应发出流不存在事件")
	}
}

// TestService_FindWaitsForPublish 先播后推：等待期间流注册了就返回它。
func TestService_FindWaitsForPublish(t *testing.T) {
	te := newTestEnv(t, map[string]string{"general.maxStreamWaitMS": "10000"})
	svc := NewService(te.Env)
	m := te.newRecorder(tupleOf("live", "s"), te.option()).media
	waiting := make(chan struct{}, 1)
	te.Registry.NotFound.Subscribe(func(media.NotFoundEvent) { waiting <- struct{}{} })
	got := make(chan *Media, 1)
	go func() { got <- svc.Find(t.Context(), hlsInfo("live", "s"), testSock) }()
	<-waiting
	m.SetIndex("A")
	if found := <-got; found != m {
		t.Fatalf("等到注册后应返回流：%v", found)
	}
}

// TestService_FindCancelled ctx 取消（客户端断开）时马上返回 nil，不用等满。
func TestService_FindCancelled(t *testing.T) {
	te := newTestEnv(t, map[string]string{"general.maxStreamWaitMS": "60000"})
	svc := NewService(te.Env)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	done := make(chan *Media, 1)
	go func() { done <- svc.Find(ctx, hlsInfo("live", "none"), testSock) }()
	select {
	case got := <-done:
		if got != nil {
			t.Fatal("ctx 取消应返回 nil")
		}
	case <-time.After(waitLimit):
		t.Fatal("ctx 取消后 Find 没有返回")
	}
}

// TestService_NewPlayer 创建的会话带着请求信息和连接信息，创建时间取环境的时钟。
func TestService_NewPlayer(t *testing.T) {
	te := newTestEnv(t, nil)
	p := NewService(te.Env).NewPlayer(hlsInfo("live", "s"), testSock)
	if p.sock != testSock || p.created != te.clock.now() || p.info.Stream != "s" {
		t.Fatalf("会话 %+v", p)
	}
}
