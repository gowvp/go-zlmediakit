package media

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"
)

// fakeClock 是可以手动拨动的时钟，让等待超时的测试不用 sleep。
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

// newFakeClock 创建从一个固定时刻开始的时钟。
func newFakeClock() *fakeClock { return &fakeClock{t: time.Unix(1700000000, 0)} }

// now 返回当前的假时间。
func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

// advance 把假时间拨快 d。
func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// sinkRec 记录 Sink 出口收到的所有通知。
type sinkRec struct {
	mu       sync.Mutex
	ready    []CodecID
	all      [][]CodecID
	frames   []Frame
	allCalls int
	clk      *fakeClock
}

// handler 返回把通知记进 sinkRec 的回调。
func (r *sinkRec) handler() SinkHandler {
	return SinkHandler{
		OnTrackReady: func(t Track) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.ready = append(r.ready, t.Codec())
		},
		OnAllTrackReady: func(ts []Track) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.allCalls++
			var cs []CodecID
			for _, t := range ts {
				cs = append(cs, t.Codec())
			}
			r.all = append(r.all, cs)
		},
		OnFrame: func(f Frame) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.frames = append(r.frames, f)
		},
	}
}

// testSinkConfig 是测试用的就绪等待配置，数值取官方默认。
func testSinkConfig() SinkConfig {
	return SinkConfig{WaitTrackReady: 10 * time.Second, WaitAddTrack: 3 * time.Second, WaitAudioData: time.Second, UnreadyFrameCache: 100, EnableAudio: true}
}

// h264Config 返回真实码流里的 SPS、PPS、IDR 三帧（来自 testdata/media）。
func h264Config(t *testing.T) []Frame {
	t.Helper()
	fr := annexBFrames(t, readMaterial(t, "h264_320x240_15.h264"), CodecH264, 40)
	if len(fr) < 4 {
		t.Fatal("素材帧数太少")
	}
	return fr
}

// g711Frame 构造一帧 G.711 音频。
func g711Frame(dts uint64) Frame {
	return Frame{Codec: CodecG711A, DTS: dts, PTS: dts, Data: make([]byte, 160)}
}

// newTestSink 创建带假时钟和记录器的 Sink，并加入给定编码的空轨道。
func newTestSink(t *testing.T, cfg SinkConfig, codecs ...CodecID) (*Sink, *sinkRec) {
	t.Helper()
	clk := newFakeClock()
	rec := &sinkRec{clk: clk}
	s := NewSink(cfg, rec.handler(), clk.now)
	f := NewFactory()
	for _, c := range codecs {
		tr, err := f.NewTrack(c, TrackParams{SampleRate: 8000, Channels: 1, SampleBit: 16}, clk.now)
		if err != nil {
			t.Fatal(err)
		}
		if !s.AddTrack(tr) {
			t.Fatalf("加入 %v 轨道被拒绝", c)
		}
	}
	return s, rec
}

// feedAll 依次输入帧，遇到错误就让测试失败。
func feedAll(t *testing.T, s *Sink, frames []Frame) {
	t.Helper()
	for _, f := range frames {
		if _, err := s.InputFrame(f); err != nil {
			t.Fatal(err)
		}
	}
}

// TestSinkVideoAndAudioReadyTogether 视频和音频都收到数据且就绪后立刻全部就绪，不用等超时；
// 就绪之前的帧被缓存，就绪时按轨道顺序补发。
func TestSinkVideoAndAudioReadyTogether(t *testing.T) {
	s, rec := newTestSink(t, testSinkConfig(), CodecH264, CodecG711A)
	fr := h264Config(t)
	feedAll(t, s, fr[:2])
	if s.AllTrackReady() {
		t.Fatal("只有 SPS、PPS 时不该全部就绪")
	}
	feedAll(t, s, []Frame{fr[2], g711Frame(0)})
	if !s.AllTrackReady() || rec.allCalls != 1 {
		t.Fatalf("应当全部就绪一次，AllTrackReady=%v 次数=%d", s.AllTrackReady(), rec.allCalls)
	}
	if len(rec.all[0]) != 2 || !s.HaveVideo() {
		t.Fatalf("就绪的轨道 = %v，HaveVideo=%v", rec.all[0], s.HaveVideo())
	}
	if len(rec.frames) < 3 {
		t.Fatalf("补发帧数 = %d", len(rec.frames))
	}
	feedAll(t, s, []Frame{g711Frame(20)})
	if rec.frames[len(rec.frames)-1].Codec != CodecG711A {
		t.Error("就绪之后的帧应直接发出")
	}
}

// TestSinkReplayOrderIsReverseOfFirstCached 就绪时补发缓存帧的顺序和官方一致：
// 官方用 unordered_map 存缓存，遍历顺序与各轨道第一次被缓存的先后相反。
// 先到视频、后到音频时先补音频；先到音频、后到视频时先补视频。
func TestSinkReplayOrderIsReverseOfFirstCached(t *testing.T) {
	s, rec := newTestSink(t, testSinkConfig(), CodecH264, CodecG711A)
	feedAll(t, s, h264Config(t)[:3])
	feedAll(t, s, []Frame{g711Frame(0)})
	if len(rec.frames) == 0 || rec.frames[0].Codec != CodecG711A {
		t.Fatalf("先到视频时应先补发音频，实际第一帧 = %v", rec.frames)
	}
	s, rec = newTestSink(t, testSinkConfig(), CodecH264, CodecG711A)
	feedAll(t, s, []Frame{g711Frame(0)})
	feedAll(t, s, h264Config(t)[:3])
	if len(rec.frames) == 0 || rec.frames[0].Codec != CodecH264 {
		t.Fatalf("先到音频时应先补发视频，实际第一帧 = %v", rec.frames)
	}
}

// TestSinkAudioFirstThenVideo 先来音频、后来视频也能就绪。
func TestSinkAudioFirstThenVideo(t *testing.T) {
	s, rec := newTestSink(t, testSinkConfig(), CodecH264, CodecG711A)
	feedAll(t, s, []Frame{g711Frame(0), g711Frame(20)})
	if s.AllTrackReady() {
		t.Fatal("视频还没就绪")
	}
	feedAll(t, s, h264Config(t)[:3])
	if !s.AllTrackReady() || len(rec.all) != 1 {
		t.Fatal("视频就绪后应全部就绪")
	}
}

// TestSinkVideoOnlyWaitsForAddTrack 只有一条视频轨道：等补轨超时后才宣布就绪，并补一路静音音轨。
func TestSinkVideoOnlyWaitsForAddTrack(t *testing.T) {
	cfg := testSinkConfig()
	s2, rec := newTestSink(t, cfg, CodecH264)
	fr := h264Config(t)
	feedAll(t, s2, fr[:3])
	if s2.AllTrackReady() {
		t.Fatal("等补轨时间没到，不该就绪")
	}
	rec.clk.advance(cfg.WaitAddTrack + time.Millisecond)
	feedAll(t, s2, fr[3:4])
	if !s2.AllTrackReady() {
		t.Fatal("等补轨超时后应就绪")
	}
	if got := rec.all[0]; len(got) != 2 || got[0] != CodecH264 || got[1] != CodecAAC {
		t.Fatalf("就绪的轨道 = %v，期望视频加静音 AAC", got)
	}
}

// TestSinkVideoOnlyAudioDisabled 禁用音频时只有视频轨道立刻就绪，不补静音。
func TestSinkVideoOnlyAudioDisabled(t *testing.T) {
	cfg := testSinkConfig()
	cfg.EnableAudio = false
	s, rec := newTestSink(t, cfg, CodecH264)
	feedAll(t, s, h264Config(t)[:3])
	if !s.AllTrackReady() || len(rec.all[0]) != 1 {
		t.Fatalf("应只有视频轨道，all=%v", rec.all)
	}
}

// TestSinkMuteAudioDisabled 关掉静音补音轨后，视频单轨道就绪时没有音频。
func TestSinkMuteAudioDisabled(t *testing.T) {
	cfg := testSinkConfig()
	s, rec := newTestSink(t, cfg, CodecH264)
	s.SetMuteAudio(false)
	feedAll(t, s, h264Config(t)[:3])
	rec.clk.advance(cfg.WaitAddTrack + time.Millisecond)
	feedAll(t, s, h264Config(t)[3:4])
	if len(rec.all) != 1 || len(rec.all[0]) != 1 {
		t.Fatalf("all=%v", rec.all)
	}
}

// TestSinkMuteTrack 补静音前和关闭补静音时 MuteTrack 为空；视频单轨道就绪补出静音后返回这条 AAC 音轨。
func TestSinkMuteTrack(t *testing.T) {
	cfg := testSinkConfig()
	cfg.EnableAudio = true
	s, rec := newTestSink(t, cfg, CodecH264)
	if s.MuteTrack() != nil {
		t.Fatal("还没就绪不应有静音音轨")
	}
	feedAll(t, s, h264Config(t)[:3])
	rec.clk.advance(cfg.WaitAddTrack + time.Millisecond)
	feedAll(t, s, h264Config(t)[3:4])
	if mt := s.MuteTrack(); mt == nil || mt.Codec() != CodecAAC {
		t.Fatalf("应补出 AAC 静音音轨：%v", mt)
	}
	off, orec := newTestSink(t, cfg, CodecH264)
	off.SetMuteAudio(false)
	feedAll(t, off, h264Config(t)[:3])
	orec.clk.advance(cfg.WaitAddTrack + time.Millisecond)
	feedAll(t, off, h264Config(t)[3:4])
	if off.MuteTrack() != nil {
		t.Fatal("关闭补静音后不应有静音音轨")
	}
}

// TestSinkMuteAudioFrames 补静音后，每 128 毫秒的视频时间补一帧静音 AAC，时间戳是序号乘 128。
func TestSinkMuteAudioFrames(t *testing.T) {
	cfg := testSinkConfig()
	cfg.EnableAudio = true
	s, rec := newTestSink(t, cfg, CodecH264)
	fr := h264Config(t)
	feedAll(t, s, fr[:3])
	rec.clk.advance(cfg.WaitAddTrack + time.Millisecond)
	feedAll(t, s, []Frame{{Codec: CodecH264, DTS: 130, PTS: 130, Data: append([]byte{0, 0, 0, 1, 0x41, 0x9a}, make([]byte, 10)...), Prefix: 4},
		{Codec: CodecH264, DTS: 140, PTS: 140, Data: append([]byte{0, 0, 0, 1, 0x41, 0x9a}, make([]byte, 10)...), Prefix: 4},
		{Codec: CodecH264, DTS: 300, PTS: 300, Data: append([]byte{0, 0, 0, 1, 0x41, 0x9a}, make([]byte, 10)...), Prefix: 4}})
	var mute []uint64
	for _, f := range rec.frames {
		if f.Codec == CodecAAC {
			mute = append(mute, f.DTS)
			if len(f.Data) != len(muteADTS) {
				t.Errorf("静音帧长度 = %d", len(f.Data))
			}
		}
	}
	if len(mute) != 2 || mute[0] != 128 || mute[1] != 256 {
		t.Errorf("静音帧时间戳 = %v，期望 [128 256]", mute)
	}
}

// TestSinkDecodedFrameMute 已解包的帧（如 RTMP 直通）全部就绪后同样按 128 毫秒补静音：
// 同一个 128 毫秒区间重复输入不多补，补出的帧和普通输入一样送到下游。
func TestSinkDecodedFrameMute(t *testing.T) {
	cfg := testSinkConfig()
	cfg.EnableAudio = true
	s, rec := newTestSink(t, cfg, CodecH264)
	feedAll(t, s, h264Config(t)[:3])
	rec.clk.advance(cfg.WaitAddTrack + time.Millisecond)
	inter := func(dts uint64) Frame {
		return Frame{Codec: CodecH264, DTS: dts, PTS: dts, Data: append([]byte{0, 0, 0, 1, 0x41, 0x9a}, make([]byte, 10)...), Prefix: 4}
	}
	feedAll(t, s, []Frame{inter(10)})
	if !s.AllTrackReady() {
		t.Fatal("视频轨道应已就绪")
	}
	for _, dts := range []uint64{130, 140, 300, 300} {
		if err := s.InputDecodedFrame(inter(dts)); err != nil {
			t.Fatal(err)
		}
	}
	var mute []uint64
	for _, f := range rec.frames {
		if f.Codec == CodecAAC {
			mute = append(mute, f.DTS)
		}
	}
	if len(mute) != 2 || mute[0] != 128 || mute[1] != 256 {
		t.Errorf("静音帧时间戳 = %v，期望 [128 256]", mute)
	}
}

// TestSinkTimeoutNoValidTrack 视频轨道一直没有参数集，等待超时后没有任何有效轨道，返回 ErrNoValidTrack。
func TestSinkTimeoutNoValidTrack(t *testing.T) {
	cfg := testSinkConfig()
	s, rec := newTestSink(t, cfg, CodecH264)
	if _, err := s.InputFrame(nal(CodecH264, 0, 0x41, 0x9a)); err != nil {
		t.Fatal(err)
	}
	rec.clk.advance(cfg.WaitTrackReady + time.Millisecond)
	_, err := s.InputFrame(nal(CodecH264, 40, 0x41, 0x9a))
	if !errors.Is(err, ErrNoValidTrack) {
		t.Fatalf("err = %v", err)
	}
}

// TestSinkTimeoutKeepsReadyTracks 超时时只保留已就绪并且有数据的轨道：视频就绪，音频一直没数据被丢掉。
func TestSinkTimeoutKeepsReadyTracks(t *testing.T) {
	cfg := testSinkConfig()
	cfg.WaitAudioData = time.Hour
	s, rec := newTestSink(t, cfg, CodecH264, CodecG711A)
	s.SetMuteAudio(false)
	feedAll(t, s, h264Config(t)[:3])
	if s.AllTrackReady() {
		t.Fatal("音频没数据，不该就绪")
	}
	rec.clk.advance(cfg.WaitTrackReady + time.Millisecond)
	feedAll(t, s, h264Config(t)[3:4])
	if !s.AllTrackReady() || len(rec.all[0]) != 1 || rec.all[0][0] != CodecH264 {
		t.Fatalf("all=%v", rec.all)
	}
}

// TestSinkDropsIdleAudio 音频轨道超过 WaitAudioData 仍没数据就被丢弃，等待数减一，视频就绪后立即全部就绪。
func TestSinkDropsIdleAudio(t *testing.T) {
	cfg := testSinkConfig()
	s, rec := newTestSink(t, cfg, CodecH264, CodecG711A)
	s.SetMuteAudio(false)
	fr := h264Config(t)
	feedAll(t, s, fr[:2])
	rec.clk.advance(cfg.WaitAudioData + time.Millisecond)
	feedAll(t, s, fr[2:3])
	if !s.AllTrackReady() || len(rec.all[0]) != 1 {
		t.Fatalf("all=%v", rec.all)
	}
}

// TestSinkUnreadyCacheLimit 未就绪期间每条轨道缓存超过上限（严格大于）就整条清空，之后重新累计。
func TestSinkUnreadyCacheLimit(t *testing.T) {
	cfg := testSinkConfig()
	cfg.UnreadyFrameCache = 3
	s, rec := newTestSink(t, cfg, CodecH264, CodecG711A)
	for i := range 5 {
		feedAll(t, s, []Frame{g711Frame(uint64(i * 20))})
	}
	feedAll(t, s, h264Config(t)[:3])
	var audio int
	for _, f := range rec.frames {
		if f.Codec == CodecG711A {
			audio++
		}
	}
	// 第 5 帧到达时缓存里已有 4 帧（> 3），清空后只留下第 5 帧。
	if audio != 1 {
		t.Fatalf("补发的音频帧 = %d，期望 1", audio)
	}
}

// TestSinkAddTrackRejections 加轨道的各种拒绝情况：同类型重复、轨道数已满、只要音频时的视频、禁用音频时的音频、已全部就绪。
func TestSinkAddTrackRejections(t *testing.T) {
	clk := newFakeClock()
	f := NewFactory()
	mk := func(c CodecID) Track {
		tr, err := f.NewTrack(c, TrackParams{}, clk.now)
		if err != nil {
			t.Fatal(err)
		}
		return tr
	}
	s := NewSink(testSinkConfig(), SinkHandler{}, clk.now)
	if !s.AddTrack(mk(CodecH264)) || s.AddTrack(mk(CodecH265)) {
		t.Error("同类型的第二条视频轨道应被拒绝")
	}
	if !s.AddTrack(mk(CodecG711A)) || s.AddTrack(mk(CodecOpus)) {
		t.Error("同类型的第二条音频轨道应被拒绝")
	}
	if err := s.SetMaxTrackCount(1); err != nil {
		t.Fatal(err)
	}
	s.ResetTracks()
	s.SetEnableAudio(false)
	if s.AddTrack(mk(CodecG711A)) {
		t.Error("禁用音频时音频轨道应被拒绝")
	}
	s.SetOnlyAudio()
	if s.AddTrack(mk(CodecH264)) || !s.AddTrack(mk(CodecG711A)) {
		t.Error("只要音频时视频被拒绝、音频被接受")
	}
	s.ResetTracks()
	if err := s.SetMaxTrackCount(0); err != nil {
		t.Fatal(err)
	}
	if !s.AddTrack(mk(CodecG711A)) || s.AddTrack(mk(CodecOpus)) {
		t.Error("等待数被下限 1 约束后，第二条轨道应被拒绝")
	}
}

// TestSinkOnlyAudio 只要音频时，音频一就绪就全部就绪，且不补静音。
func TestSinkOnlyAudio(t *testing.T) {
	s, rec := newTestSink(t, testSinkConfig())
	s.SetOnlyAudio()
	tr, err := NewFactory().NewTrack(CodecG711A, TrackParams{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !s.AddTrack(tr) {
		t.Fatal("音频应被接受")
	}
	feedAll(t, s, []Frame{g711Frame(0)})
	if !s.AllTrackReady() || len(rec.all[0]) != 1 {
		t.Fatalf("all=%v", rec.all)
	}
}

// TestSinkAddTrackCompleted 声明轨道加完后，以当前轨道数作为等待数：一条视频轨道不再等补轨。
func TestSinkAddTrackCompleted(t *testing.T) {
	s, rec := newTestSink(t, testSinkConfig(), CodecH264)
	s.SetMuteAudio(false)
	feedAll(t, s, h264Config(t)[:3])
	if s.AllTrackReady() {
		t.Fatal("声明之前还要等补轨")
	}
	if err := s.AddTrackCompleted(); err != nil {
		t.Fatal(err)
	}
	if !s.AllTrackReady() || len(rec.all) != 1 {
		t.Fatal("声明加完后应立即就绪")
	}
	if err := s.AddTrackCompleted(); err != nil {
		t.Fatal(err)
	}
	if err := s.SetMaxTrackCount(5); err != nil || rec.allCalls != 1 {
		t.Fatal("就绪之后设置等待数无效，也不重复通知")
	}
}

// TestSinkUnknownFrame 没有对应轨道的帧返回 false；空 Sink 加完轨道不报错。
func TestSinkUnknownFrame(t *testing.T) {
	s := NewSink(testSinkConfig(), SinkHandler{}, nil)
	if ok, err := s.InputFrame(g711Frame(0)); ok || err != nil {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if err := s.AddTrackCompleted(); err != nil {
		t.Fatal(err)
	}
	if len(s.Tracks(false)) != 0 {
		t.Fatal("不该有轨道")
	}
}

// TestSinkTracksReadyOnly Tracks(true) 只返回已就绪的轨道。
func TestSinkTracksReadyOnly(t *testing.T) {
	s, rec := newTestSink(t, testSinkConfig(), CodecH264, CodecG711A)
	if len(s.Tracks(false)) != 2 || len(s.Tracks(true)) != 1 {
		t.Fatalf("全部 %d，就绪 %d", len(s.Tracks(false)), len(s.Tracks(true)))
	}
	if len(rec.ready) != 0 {
		t.Errorf("没有轨道就绪通知，实际 %v", rec.ready)
	}
}

// TestSinkTracksOrderIsReverseOfAdd Tracks 的顺序和官方 getTracks 一致：与加入顺序相反。
// 先加视频、后加音频时音频在前；先加音频、后加视频时视频在前；只看就绪的轨道时相对顺序不变；
// 补的静音音频是最后加入的，所以排在最前面。
func TestSinkTracksOrderIsReverseOfAdd(t *testing.T) {
	codecs := func(ts []Track) []CodecID {
		var out []CodecID
		for _, tr := range ts {
			out = append(out, tr.Codec())
		}
		return out
	}
	s, rec := newTestSink(t, testSinkConfig(), CodecH264, CodecG711A)
	if got := codecs(s.Tracks(false)); len(got) != 2 || got[0] != CodecG711A || got[1] != CodecH264 {
		t.Errorf("先加视频后加音频: %v", got)
	}
	if rec.allCalls != 0 {
		t.Fatal("没有输入帧，不该回调全部就绪")
	}
	s, rec = newTestSink(t, testSinkConfig(), CodecG711A, CodecH264)
	if got := codecs(s.Tracks(false)); len(got) != 2 || got[0] != CodecH264 || got[1] != CodecG711A {
		t.Errorf("先加音频后加视频: %v", got)
	}
	if got := codecs(s.Tracks(true)); len(got) != 1 || got[0] != CodecG711A {
		t.Errorf("视频还没拿到配置帧，只看就绪的应只有音频: %v", got)
	}
	feedAll(t, s, h264Config(t)[:3])
	if got := codecs(s.Tracks(true)); len(got) != 2 || got[0] != CodecH264 || got[1] != CodecG711A {
		t.Errorf("都就绪后顺序不变: %v", got)
	}
	cfg := testSinkConfig()
	s, rec = newTestSink(t, cfg, CodecH264)
	feedAll(t, s, h264Config(t)[:3])
	rec.clk.advance(cfg.WaitAddTrack + time.Millisecond)
	feedAll(t, s, h264Config(t)[3:4])
	if got := codecs(s.Tracks(false)); len(got) != 2 || got[0] != CodecAAC || got[1] != CodecH264 {
		t.Errorf("补静音音频后: %v", got)
	}
}

// TestSinkConcurrentInput 多个 goroutine 同时输入帧（配合 -race），各自的 Sink 互不影响。
func TestSinkConcurrentInput(t *testing.T) {
	fr := h264Config(t)
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			s, rec := newTestSink(t, testSinkConfig(), CodecH264, CodecG711A)
			var inner sync.WaitGroup
			inner.Go(func() {
				for i := range 50 {
					if _, err := s.InputFrame(g711Frame(uint64(i * 20))); err != nil {
						t.Error(err)
					}
				}
			})
			for _, f := range fr[:3] {
				if _, err := s.InputFrame(f); err != nil {
					t.Error(err)
				}
			}
			inner.Wait()
			if !s.AllTrackReady() || rec.allCalls != 1 {
				t.Error("应当全部就绪且只通知一次")
			}
		})
	}
	wg.Wait()
}

// TestSinkPlaybackTracks 参数快照只含就绪轨道（readyOnly 时），带 H.264 的 SPS、PPS；
// 之后轨道继续变化也不影响已取的快照；几乎同时就绪时视频在前。
func TestSinkPlaybackTracks(t *testing.T) {
	s, rec := newTestSink(t, testSinkConfig(), CodecH264, CodecG711A)
	if rec.allCalls != 0 {
		t.Fatalf("还没有数据，不该全部就绪：%d", rec.allCalls)
	}
	if got := s.PlaybackTracks(true); len(got) != 1 || got[0].Codec() != CodecG711A {
		t.Fatalf("没有数据时只有参数固定的音频就绪：%d", len(got))
	}
	if got := s.PlaybackTracks(false); len(got) != 2 {
		t.Fatalf("不限就绪应返回 2 条，实际 %d", len(got))
	}
	fr := h264Config(t)
	feedAll(t, s, []Frame{fr[0], fr[1], fr[2], g711Frame(0)})
	got := s.PlaybackTracks(true)
	all := s.Tracks(true)
	if len(got) != 2 || len(all) != 2 {
		t.Fatalf("应有 2 条就绪轨道，实际 %d、%d", len(got), len(all))
	}
	for i, tr := range got {
		if want := []CodecID{CodecH264, CodecG711A}[i]; tr.Codec() != want || !tr.Ready() {
			t.Fatalf("第 %d 条应是 %v 且已就绪：%v", i, want, tr.Codec())
		}
	}
	for _, tr := range got {
		cfg, ok := tr.(interface {
			PlaybackConfig() (TrackInfo, int, [][]byte)
		})
		if !ok {
			t.Fatal("快照没有 PlaybackConfig")
		}
		info, rate, params := cfg.PlaybackConfig()
		if tr.Codec() == CodecH264 && (len(params) != 2 || len(params[0]) == 0 || len(params[1]) == 0 || info.Width == 0) {
			t.Fatalf("H.264 快照缺 SPS、PPS 或宽高：%+v %v", info, params)
		}
		if rate != 0 {
			t.Fatalf("码率应为 0，实际 %d", rate)
		}
	}
}

<<<<<<< HEAD
// TestSinkTracksReadableInCallback 全部就绪回调里读轨道（不要求就绪状态）不会死锁，并且读到的是补好静音轨之后的列表。
// 登记流并立刻生成通知的调用方（on_stream_changed）就在这个回调里读轨道。
func TestSinkTracksReadableInCallback(t *testing.T) {
	clk := newFakeClock()
	var s *Sink
	var inCallback []Track
	h := SinkHandler{OnAllTrackReady: func([]Track) { inCallback = s.Tracks(false) }}
	s = NewSink(testSinkConfig(), h, clk.now)
	if got := len(s.Tracks(false)); got != 0 {
		t.Fatalf("没有轨道时数量 = %d", got)
	}
	tr, err := NewFactory().NewTrack(CodecH264, TrackParams{}, clk.now)
	if err != nil {
		t.Fatal(err)
	}
	if !s.AddTrack(tr) {
		t.Fatal("加入视频轨道被拒绝")
	}
	if got := len(s.Tracks(false)); got != 1 || len(s.Tracks(true)) != 0 {
		t.Fatalf("就绪前全部轨道 = %d，就绪轨道 = %d", got, len(s.Tracks(true)))
	}
	fr := h264Config(t)
	feedAll(t, s, fr[:3])
	clk.advance(testSinkConfig().WaitAddTrack + time.Millisecond)
	feedAll(t, s, fr[3:4])
	if !s.AllTrackReady() || len(inCallback) != 2 {
		t.Fatalf("全部就绪=%v，回调里读到的轨道数 = %d，期望视频加静音音频共 2 条", s.AllTrackReady(), len(inCallback))
	}
	s.ResetTracks()
	if got := len(s.Tracks(false)); got != 0 {
		t.Fatalf("重置后轨道数 = %d", got)
	}
}

// TestSinkViewAfterEmit 超时宣布全部就绪时丢掉没数据的音轨，只读副本（Tracks(false)）要在通知上游之前刷新，
// 不能再返回已经被丢弃的轨道。on_stream_changed 就是在「全部就绪」回调里读这份副本；
// 音轨在这里只会被 emit 丢掉（WaitAudioData 设成很长），回调之后的重放输入也会顺带刷新副本，所以必须在回调里读。
func TestSinkViewAfterEmit(t *testing.T) {
	cfg := testSinkConfig()
	cfg.WaitAudioData = time.Hour
	clk := newFakeClock()
	var s *Sink
	var inCallback []Track
	s = NewSink(cfg, SinkHandler{OnAllTrackReady: func([]Track) { inCallback = s.Tracks(false) }}, clk.now)
	f := NewFactory()
	for _, c := range []CodecID{CodecH264, CodecG711A} {
		tr, err := f.NewTrack(c, TrackParams{SampleRate: 8000, Channels: 1, SampleBit: 16}, clk.now)
		if err != nil {
			t.Fatal(err)
		}
		if !s.AddTrack(tr) {
			t.Fatalf("加入 %v 轨道被拒绝", c)
		}
	}
	s.SetMuteAudio(false)
	feedAll(t, s, h264Config(t)[:3])
	if got := len(s.Tracks(false)); got != 2 {
		t.Fatalf("超时前轨道数 = %d，期望 2", got)
	}
	clk.advance(cfg.WaitTrackReady + time.Millisecond)
	feedAll(t, s, h264Config(t)[3:4])
	if !s.AllTrackReady() || len(inCallback) != 1 || inCallback[0].Info().CodecID != CodecH264 {
		t.Fatalf("全部就绪=%v，回调里读到的轨道 = %v，期望只有视频", s.AllTrackReady(), inCallback)
	}
}

// TestSinkViewAfterDropIdleAudio 闲置音轨超过 WaitAudioData 被丢弃时，只读副本要同步刷新。
// 视频还没就绪、没有宣布全部就绪，所以这里只能靠 dropIdleAudio 自己刷新副本。
func TestSinkViewAfterDropIdleAudio(t *testing.T) {
	cfg := testSinkConfig()
	s, rec := newTestSink(t, cfg, CodecH264, CodecG711A)
	s.SetMuteAudio(false)
	fr := h264Config(t)
	feedAll(t, s, fr[:1])
	if got := len(s.Tracks(false)); got != 2 {
		t.Fatalf("丢弃前轨道数 = %d，期望 2", got)
	}
	rec.clk.advance(cfg.WaitAudioData + time.Millisecond)
	feedAll(t, s, fr[:1]) // 再来一个 SPS：触发就绪检查，但视频仍缺 PPS
	got := s.Tracks(false)
	if s.AllTrackReady() || len(got) != 1 || got[0].Info().CodecID != CodecH264 {
		t.Fatalf("全部就绪=%v，只读副本里的轨道 = %v", s.AllTrackReady(), got)
	}
}

// TestSinkPlaybackOrder 编号按就绪先后：相差超过 readyTieWindow 时先就绪的在前，以内固定视频在前；
// 还没就绪的排在最后。
func TestSinkPlaybackOrder(t *testing.T) {
	for _, tc := range []struct {
		name string
		gap  time.Duration
		want []CodecID
	}{
		{"音频明显先到", readyTieWindow + time.Millisecond, []CodecID{CodecG711A, CodecH264}},
		{"几乎同时", readyTieWindow, []CodecID{CodecH264, CodecG711A}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, rec := newTestSink(t, testSinkConfig(), CodecH264, CodecG711A)
			feedAll(t, s, []Frame{g711Frame(0)})
			if got := codecsOf(s.PlaybackTracks(false)); !slices.Equal(got, []CodecID{CodecG711A, CodecH264}) {
				t.Fatalf("视频还没就绪时应排在最后：%v", got)
			}
			rec.clk.advance(tc.gap)
			feedAll(t, s, h264Config(t)[:3])
			if got := codecsOf(s.PlaybackTracks(true)); !slices.Equal(got, tc.want) {
				t.Fatalf("编号顺序 = %v，期望 %v", got, tc.want)
			}
		})
	}
}

// codecsOf 取轨道的编码列表。
func codecsOf(tracks []Track) []CodecID {
	out := make([]CodecID, len(tracks))
	for i, tr := range tracks {
		out[i] = tr.Codec()
	}
	return out
}
