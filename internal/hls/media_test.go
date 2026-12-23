package hls

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// fakeOrigin 是假的流来源（推流会话），记录被关闭的次数。
type fakeOrigin struct{ closed atomic.Int32 }

// Type 返回 RTMP 推流。
func (o *fakeOrigin) Type() media.OriginType { return media.OriginRTMPPush }

// URL 返回来源地址。
func (o *fakeOrigin) URL() string { return "rtmp://1.2.3.4/live/s" }

// Sock 返回来源的连接信息。
func (o *fakeOrigin) Sock() *media.SockInfo {
	return &media.SockInfo{PeerIP: "1.2.3.4", PeerPort: 5000, Identifier: "origin-id"}
}

// Close 记一次关闭。
func (o *fakeOrigin) Close() bool {
	o.closed.Add(1)
	return true
}

// LossRate 返回固定的丢包率。
func (o *fakeOrigin) LossRate(media.TrackType) float32 { return 0.25 }

// newMuxer 创建只带 HLS 输出的 Muxer（其他输出没有工厂），返回 Muxer 和它创建出来的 HLS 输出。
// 无人观看的延迟任务和平滑发送的定时器都换成空实现，测试结束后没有后台任务。
func (te *testEnv) newMuxer(t *testing.T, app, stream string) (*media.Muxer, *Recorder) {
	t.Helper()
	var rec *Recorder
	factory := func(tuple media.MediaTuple, opt media.ProtocolOption) media.Output {
		rec = te.newRecorder(tuple, opt)
		return rec
	}
	cfg := media.MuxerConfig{
		AfterFunc: func(time.Duration, func()) func() bool { return func() bool { return true } },
		Ticker:    func(time.Duration, func()) func() { return func() {} },
	}
	factories := map[media.OutputKind]media.OutputFactory{media.OutputHLS: factory}
	mx := media.NewMuxer(tupleOf(app, stream), te.option(), factories, cfg, media.MuxerEvents{})
	if rec == nil {
		t.Fatal("protocol.enable_hls 默认开，Muxer 应创建 HLS 输出")
	}
	return mx, rec
}

// TestMedia_SetIndexRegisters 第一次设置索引（哪怕是空串）时登记到注册表；之后只更新文本。
func TestMedia_SetIndexRegisters(t *testing.T) {
	te := newTestEnv(t, nil)
	m := te.newRecorder(tupleOf("live", "s"), te.option()).media
	find := func() *media.Source { return te.Registry.Find(schemaHLS, media.DefaultVhost, "live", "s") }
	if find() != nil {
		t.Fatal("还没设置过索引不该登记")
	}
	m.SetIndex("")
	if find() != m.Source() || m.Index() != "" {
		t.Fatal("第一次设置（空串）就应登记")
	}
	m.SetIndex("A")
	m.SetIndex("B")
	if m.Index() != "B" || find() != m.Source() {
		t.Fatalf("索引 %q", m.Index())
	}
	if m.Source().Attachment() != m {
		t.Fatal("流上应挂着 Media，HTTP 层靠它取内存里的索引")
	}
}

// waitResult 是 WaitIndex 的返回值，用来从 goroutine 里传出来。
type waitResult struct {
	text string
	ok   bool
}

// TestMedia_WaitIndex 有索引立即返回；没有时等到设置；ctx 取消、索引被清空后取消、流关闭都返回 false。
func TestMedia_WaitIndex(t *testing.T) {
	te := newTestEnv(t, nil)
	m := te.newRecorder(tupleOf("live", "s"), te.option()).media
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if text, ok := m.WaitIndex(cancelled); ok || text != "" {
		t.Fatalf("没有索引且 ctx 已取消：%q %v", text, ok)
	}

	got := make(chan waitResult, 1)
	go func() {
		text, ok := m.WaitIndex(t.Context())
		got <- waitResult{text: text, ok: ok}
	}()
	m.SetIndex("A")
	if r := <-got; !r.ok || r.text != "A" {
		t.Fatalf("等到的索引 %+v", r)
	}
	if text, ok := m.WaitIndex(t.Context()); !ok || text != "A" {
		t.Fatalf("已有索引应立即返回：%q %v", text, ok)
	}

	m.SetIndex("")
	if text, ok := m.WaitIndex(cancelled); ok || text != "" {
		t.Fatalf("索引被清空后应重新等待：%q %v", text, ok)
	}
	m.close()
	if text, ok := m.WaitIndex(t.Context()); ok || text != "" {
		t.Fatalf("流关闭后不再等待：%q %v", text, ok)
	}
	m.SetIndex("late")
	if m.Index() != "" {
		t.Fatal("关闭后设置索引应被忽略")
	}
}

// TestMedia_CloseWakesWaiters 关闭流会唤醒正在等索引的请求。
func TestMedia_CloseWakesWaiters(t *testing.T) {
	te := newTestEnv(t, nil)
	m := te.newRecorder(tupleOf("live", "s"), te.option()).media
	done := make(chan bool, 1)
	go func() {
		_, ok := m.WaitIndex(t.Context())
		done <- ok
	}()
	m.close()
	if ok := <-done; ok {
		t.Fatal("流关闭时等索引的请求应返回 false")
	}
}

// TestMedia_RegisterConflict 同名的 hls 流还在时，第二个只记日志，注册表里仍是第一个，自己的索引照常更新。
func TestMedia_RegisterConflict(t *testing.T) {
	te := newTestEnv(t, nil)
	first := te.newRecorder(tupleOf("live", "s"), te.option()).media
	second := te.newRecorder(tupleOf("live", "s"), te.option()).media
	first.SetIndex("A")
	second.SetIndex("B")
	if te.Registry.Find(schemaHLS, media.DefaultVhost, "live", "s") != first.Source() {
		t.Fatal("注册表里应仍是第一个")
	}
	if second.Index() != "B" {
		t.Fatal("第二个的索引照常更新")
	}
}

// TestMedia_Players 通过 Cookie 观看的会话进入观看者列表，信息取自创建会话时的连接两端；会话结束后移除。
func TestMedia_Players(t *testing.T) {
	te := newTestEnv(t, nil)
	rec := te.newRecorder(tupleOf("live", "s"), te.option())
	sock := media.SockInfo{PeerIP: "10.0.0.2", PeerPort: 4000, LocalIP: "10.0.0.1", LocalPort: 80, Identifier: "sess-1"}
	p := NewPlayer(te.Env, media.MediaInfo{MediaTuple: tupleOf("live", "s"), Schema: schemaHLS}, sock)
	p.SetMedia(rec.media)
	p.AddByteUsage(0)
	players := rec.media.Source().Players()
	if len(players) != 1 || players[0].Sock != sock || players[0].TypeID != "mediakit::SockInfoImp" {
		t.Fatalf("观看者 %+v", players)
	}
	if rec.media.SavePath() != rec.savePath {
		t.Fatal("SavePath 应是转协议选项里的保存路径")
	}
	p.Release()
	if got := rec.media.Source().Players(); len(got) != 0 {
		t.Fatalf("会话结束后应移除：%+v", got)
	}
}

// TestMedia_AttachAfterClose 流关闭之后不再接受新的观看会话。
func TestMedia_AttachAfterClose(t *testing.T) {
	te := newTestEnv(t, nil)
	m := te.newRecorder(tupleOf("live", "s"), te.option()).media
	p := NewPlayer(te.Env, media.MediaInfo{}, media.SockInfo{})
	m.close()
	if m.attach(p) {
		t.Fatal("流关闭后不该再接受会话")
	}
}

// TestMedia_OriginWithoutMuxer 没有 Muxer 时，hls 流的来源信息都是「未知」的默认值。
func TestMedia_OriginWithoutMuxer(t *testing.T) {
	te := newTestEnv(t, nil)
	src := te.newRecorder(tupleOf("live", "s"), te.option()).media.Source()
	if src.OriginType() != media.OriginUnknown || src.OriginURL() != src.URL() || src.OriginSock() != nil {
		t.Fatal("来源应是未知，地址用流自己的")
	}
	if src.Close(true) || src.LossRate(media.TrackVideo) != -1 || len(src.Tracks(false)) != 0 {
		t.Fatal("没有来源时不能关闭、丢包率未知、没有轨道")
	}
	if src.IsRecording(media.RecordHLS) || src.IsRecording(media.RecordMP4) {
		t.Fatal("没有 Muxer 时不算在录制")
	}
	if src.AddReader(); src.TotalReaderCount() != 1 {
		t.Fatalf("没有 Muxer 时总人数就是自己的人数：%d", src.TotalReaderCount())
	}
}

// TestMedia_OriginThroughMuxer 有 Muxer 时，来源、轨道、录制状态、总人数都转给它；人数变化也回报给它。
func TestMedia_OriginThroughMuxer(t *testing.T) {
	te := newTestEnv(t, nil)
	mx, rec := te.newMuxer(t, "live", "s")
	origin := &fakeOrigin{}
	mx.SetOrigin(origin)
	src := rec.media.Source()
	if src.OriginType() != media.OriginRTMPPush || src.OriginURL() != origin.URL() || src.OriginSock().PeerIP != "1.2.3.4" {
		t.Fatalf("来源信息：%v %q %+v", src.OriginType(), src.OriginURL(), src.OriginSock())
	}
	if src.LossRate(media.TrackVideo) != 0.25 || !src.IsRecording(media.RecordHLS) || src.IsRecording(media.RecordMP4) {
		t.Fatal("丢包率和录制状态应来自 Muxer")
	}
	if src.AddReader(); src.TotalReaderCount() != 1 || rec.ReaderCount() != 1 {
		t.Fatalf("总人数 %d", src.TotalReaderCount())
	}
	src.RemoveReader()
	if !mx.Sink().AddTrack(fakeTrack{codec: media.CodecH264}) || len(src.Tracks(false)) != 1 {
		t.Fatal("轨道应来自 Muxer")
	}
	if !src.Close(true) || origin.closed.Load() != 1 {
		t.Fatal("关闭应转给真实来源")
	}
}

// TestMedia_CloseRegistersWithoutTracks 输出收尾时 Muxer 已不再是 hls 流的监听者，收尾时才第一次登记的流通知里没有轨道；
// 收尾之前轨道照旧来自 Muxer。
func TestMedia_CloseRegistersWithoutTracks(t *testing.T) {
	te := newTestEnv(t, nil)
	mx, rec := te.newMuxer(t, "live", "s")
	if !mx.Sink().AddTrack(fakeTrack{codec: media.CodecH264}) {
		t.Fatal("加入轨道被拒绝")
	}
	var seen []int
	stop := te.Registry.Changed.Subscribe(func(e media.ChangedEvent) {
		if e.Regist && e.Source.Schema() == schemaHLS {
			seen = append(seen, len(e.Source.Tracks(false)))
		}
	})
	defer stop()
	if got := len(rec.media.Source().Tracks(false)); got != 1 {
		t.Fatalf("收尾前轨道数 = %d", got)
	}
	rec.Close()
	if !rec.media.detached.Load() {
		t.Fatal("Close 应先把 hls 流标成已脱离 Muxer")
	}
	if len(seen) != 0 {
		t.Fatalf("没有切片时收尾不该登记：%v", seen)
	}
	te2 := newTestEnv(t, nil)
	_, rec2 := te2.newMuxer(t, "live", "s")
	rec2.media.detached.Store(true)
	stop2 := te2.Registry.Changed.Subscribe(func(e media.ChangedEvent) {
		if e.Regist && e.Source.Schema() == schemaHLS {
			seen = append(seen, len(e.Source.Tracks(false)))
		}
	})
	defer stop2()
	rec2.media.SetIndex("#EXTM3U\n")
	if len(seen) != 1 || seen[0] != 0 {
		t.Fatalf("脱离后登记通知里的轨道数 = %v，期望 [0]", seen)
	}
}
