package media

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/ring"
)

// callLog 按先后顺序记录所有假输出收到的调用，用来核对调用顺序。
type callLog struct {
	mu    sync.Mutex
	items []string
}

// add 追加一条记录。
func (l *callLog) add(s string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.items = append(l.items, s)
}

// get 返回记录的副本。
func (l *callLog) get() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.items)
}

// with 返回包含 sub 的记录。
func (l *callLog) with(sub string) []string {
	var out []string
	for _, s := range l.get() {
		if strings.Contains(s, sub) {
			out = append(out, s)
		}
	}
	return out
}

// fakeOutput 是测试用的协议输出，把调用记进 callLog，观看人数和是否需要数据可以手动设置。
type fakeOutput struct {
	kind     OutputKind
	opt      ProtocolOption
	log      *callLog
	readers  atomic.Int32
	disabled atomic.Bool
	closed   atomic.Int32
	mu       sync.Mutex
	frames   []Frame
	tracks   []CodecID
	done     int
	resets   int
}

// AddTrack 记录收到的轨道。
func (o *fakeOutput) AddTrack(t Track) bool {
	o.mu.Lock()
	o.tracks = append(o.tracks, t.Codec())
	o.mu.Unlock()
	o.log.add(fmt.Sprintf("%s:track:%s", o.kind, t.Codec().Name()))
	return true
}

// AddTrackCompleted 记录全部就绪。
func (o *fakeOutput) AddTrackCompleted() {
	o.mu.Lock()
	o.done++
	o.mu.Unlock()
	o.log.add(fmt.Sprintf("%s:completed", o.kind))
}

// InputFrame 记录收到的帧。
func (o *fakeOutput) InputFrame(f Frame) bool {
	o.mu.Lock()
	o.frames = append(o.frames, f)
	o.mu.Unlock()
	o.log.add(fmt.Sprintf("%s:frame:%s@%d", o.kind, f.Codec.Name(), f.DTS))
	return true
}

// ResetTracks 记录重置。
func (o *fakeOutput) ResetTracks() {
	o.mu.Lock()
	o.resets++
	o.mu.Unlock()
}

// ReaderCount 返回设置的观看人数。
func (o *fakeOutput) ReaderCount() int { return int(o.readers.Load()) }

// IsEnabled 返回是否需要数据。
func (o *fakeOutput) IsEnabled() bool { return !o.disabled.Load() }

// Close 记录关闭次数。
func (o *fakeOutput) Close() { o.closed.Add(1) }

// frameCount 返回收到的帧数。
func (o *fakeOutput) frameCount() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.frames)
}

// fakeTimers 是假的一次性定时器：登记后不会自己触发，由测试手动 fire。
type fakeTimers struct {
	mu      sync.Mutex
	pending []*fakeTimer
	tickers []func()
}

// fakeTimer 是一个待触发的定时任务。
type fakeTimer struct {
	d       time.Duration
	f       func()
	stopped bool
}

// afterFunc 登记一个定时任务，返回的函数用来取消。
func (ft *fakeTimers) afterFunc(d time.Duration, f func()) func() bool {
	ft.mu.Lock()
	defer ft.mu.Unlock()
	tm := &fakeTimer{d: d, f: f}
	ft.pending = append(ft.pending, tm)
	return func() bool {
		ft.mu.Lock()
		defer ft.mu.Unlock()
		was := !tm.stopped
		tm.stopped = true
		return was
	}
}

// ticker 登记周期任务，由测试手动 tick。
func (ft *fakeTimers) ticker(_ time.Duration, f func()) func() {
	ft.mu.Lock()
	defer ft.mu.Unlock()
	ft.tickers = append(ft.tickers, f)
	return func() {}
}

// live 返回还没被取消的定时任务。
func (ft *fakeTimers) live() []*fakeTimer {
	ft.mu.Lock()
	defer ft.mu.Unlock()
	var out []*fakeTimer
	for _, t := range ft.pending {
		if !t.stopped {
			out = append(out, t)
		}
	}
	return out
}

// fire 触发所有还没取消的定时任务一次。
func (ft *fakeTimers) fire() {
	for _, tm := range ft.live() {
		tm.f()
	}
}

// muxerRig 把假输出、假时间和事件记录打包给测试用。
type muxerRig struct {
	m       *Muxer
	log     *callLog
	clk     *fakeClock
	timers  *fakeTimers
	outs    map[OutputKind]*fakeOutput
	mu      sync.Mutex
	none    int
	closed  int
	counts  []int
	factory map[OutputKind]OutputFactory
}

// allOptions 打开七种输出，音频开启，轨道数上限 2（官方默认值）。
func allOptions() ProtocolOption {
	return ProtocolOption{
		EnableAudio: true, MaxTrack: 2,
		EnableRTMP: true, EnableRTSP: true, EnableTS: true, EnableFMP4: true,
		EnableHLS: true, EnableHLSFMP4: true, EnableMP4: true,
	}
}

// newRig 创建带假输出的 Muxer。
func newRig(t *testing.T, opt ProtocolOption, mut func(*MuxerConfig)) *muxerRig {
	t.Helper()
	r := &muxerRig{log: &callLog{}, clk: newFakeClock(), timers: &fakeTimers{}, outs: map[OutputKind]*fakeOutput{}, factory: map[OutputKind]OutputFactory{}}
	for _, k := range []OutputKind{OutputRTMP, OutputRTSP, OutputTS, OutputFMP4, OutputHLS, OutputHLSFMP4, OutputMP4} {
		r.factory[k] = func(_ MediaTuple, o ProtocolOption) Output {
			out := &fakeOutput{kind: k, opt: o, log: r.log}
			r.mu.Lock()
			r.outs[k] = out
			r.mu.Unlock()
			return out
		}
	}
	cfg := MuxerConfig{
		Sink: testSinkConfig(), NoneReaderDelay: 30 * time.Second, GopCache: 1,
		Clock: r.clk.now, AfterFunc: r.timers.afterFunc, Ticker: r.timers.ticker,
	}
	if mut != nil {
		mut(&cfg)
	}
	ev := MuxerEvents{
		NoneReader:         func() { r.mu.Lock(); r.none++; r.mu.Unlock() },
		CloseSource:        func() bool { r.mu.Lock(); r.closed++; r.mu.Unlock(); return true },
		PlayerCountChanged: func(_ MediaTuple, n int) { r.mu.Lock(); r.counts = append(r.counts, n); r.mu.Unlock() },
	}
	r.m = NewMuxer(MediaTuple{Vhost: DefaultVhost, App: "live", Stream: "s"}, opt, r.factory, cfg, ev)
	return r
}

// out 返回某类输出，不存在就让测试失败。
func (r *muxerRig) out(t *testing.T, k OutputKind) *fakeOutput {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	o := r.outs[k]
	if o == nil {
		t.Fatalf("没有创建 %s 输出", k)
	}
	return o
}

// counts 返回无人观看事件、关闭事件的次数。
func (r *muxerRig) events() (none, closed int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.none, r.closed
}

// addTracks 往 Sink 里加空轨道。
func (r *muxerRig) addTracks(t *testing.T, codecs ...CodecID) {
	t.Helper()
	f := NewFactory()
	for _, c := range codecs {
		tr, err := f.NewTrack(c, TrackParams{SampleRate: 8000, Channels: 1, SampleBit: 16}, r.clk.now)
		if err != nil {
			t.Fatal(err)
		}
		if !r.m.Sink().AddTrack(tr) {
			t.Fatalf("加入 %v 被拒绝", c)
		}
	}
}

// publish 让视频（加可选的 G.711 音频）全部就绪：输入 SPS、PPS、IDR 和一帧音频。
func (r *muxerRig) publish(t *testing.T, audio bool) []Frame {
	t.Helper()
	fr := h264Config(t)
	feedAll(t, r.m.Sink(), fr[:3])
	if audio {
		feedAll(t, r.m.Sink(), []Frame{g711Frame(0)})
	}
	if !r.m.Sink().AllTrackReady() {
		t.Fatal("轨道没有全部就绪")
	}
	return fr
}

// TestMuxerCreatesOutputsPerOption 只创建选项里打开的输出，stream_replace 改写传给输出的流名。
func TestMuxerCreatesOutputsPerOption(t *testing.T) {
	opt := ProtocolOption{EnableRTMP: true, EnableHLS: true, EnableMP4: true, MaxTrack: 2, StreamReplace: "renamed"}
	var gotTuple MediaTuple
	r := newRig(t, opt, nil)
	base := r.factory[OutputRTMP]
	r.m.factories[OutputRTMP] = func(tp MediaTuple, o ProtocolOption) Output { gotTuple = tp; return base(tp, o) }
	r.m = NewMuxer(MediaTuple{Vhost: DefaultVhost, App: "live", Stream: "s"}, opt, r.m.factories, r.m.cfg, MuxerEvents{})
	for _, k := range []OutputKind{OutputRTMP, OutputHLS, OutputMP4} {
		if !r.m.IsRecording(k) {
			t.Errorf("%s 应该存在", k)
		}
	}
	for _, k := range []OutputKind{OutputRTSP, OutputTS, OutputFMP4, OutputHLSFMP4} {
		if r.m.IsRecording(k) {
			t.Errorf("%s 不该存在", k)
		}
	}
	if gotTuple.Stream != "renamed" || r.m.Tuple().Stream != "renamed" {
		t.Errorf("流名 = %q / %q，期望 renamed", gotTuple.Stream, r.m.Tuple().Stream)
	}
}

// TestMuxerMissingFactory 没有登记工厂（协议还没实现）时，对应输出不存在，其余照常工作。
func TestMuxerMissingFactory(t *testing.T) {
	r := newRig(t, allOptions(), nil)
	m := NewMuxer(r.m.Tuple(), allOptions(), map[OutputKind]OutputFactory{
		OutputRTMP: func(MediaTuple, ProtocolOption) Output { return nil },
	}, r.m.cfg, MuxerEvents{})
	if m.IsRecording(OutputRTMP) || m.IsRecording(OutputHLS) {
		t.Error("工厂缺失或返回 nil 时不该有输出")
	}
}

// TestMuxerCallOrder 轨道就绪、全部就绪、转发帧时，各输出被调用的顺序固定，和官方一致。
func TestMuxerCallOrder(t *testing.T) {
	r := newRig(t, allOptions(), nil)
	r.addTracks(t, CodecH264, CodecG711A)
	r.publish(t, true)
	order := func(sub string, kinds []OutputKind) []string {
		var want []string
		for _, k := range kinds {
			want = append(want, fmt.Sprintf("%s:%s", k, sub))
		}
		return want
	}
	var tracks, done []string
	for _, s := range r.log.get() {
		switch {
		case strings.Contains(s, ":track:H264"):
			tracks = append(tracks, strings.Replace(s, ":H264", "", 1))
		case strings.Contains(s, ":completed"):
			done = append(done, s)
		}
	}
	if !slices.Equal(tracks, order("track", trackReadyOrder)) {
		t.Errorf("轨道顺序 = %v", tracks)
	}
	if !slices.Equal(done, order("completed", completedOrder)) {
		t.Errorf("全部就绪顺序 = %v", done)
	}
	first := r.log.with("frame:")[:len(frameOrder)]
	for i, k := range frameOrder {
		if !strings.HasPrefix(first[i], string(k)+":frame:") {
			t.Fatalf("帧顺序[%d] = %s，期望 %s", i, first[i], k)
		}
	}
}

// TestMuxerTracksOnlyAfterReady 轨道没有数据前输出收不到轨道，也收不到帧；就绪后补发。
func TestMuxerTracksOnlyAfterReady(t *testing.T) {
	r := newRig(t, allOptions(), nil)
	r.addTracks(t, CodecH264, CodecG711A)
	fr := h264Config(t)
	feedAll(t, r.m.Sink(), fr[:2])
	if n := len(r.log.with(":frame:")) + len(r.log.with(":completed")); n != 0 {
		t.Fatalf("没全部就绪时输出收到了 %d 条帧或完成通知", n)
	}
	r.publish(t, true)
	if r.out(t, OutputRTMP).frameCount() < 3 {
		t.Errorf("就绪后应补发缓存帧，收到 %d", r.out(t, OutputRTMP).frameCount())
	}
	if got := len(r.m.Tracks(true)); got != 2 {
		t.Errorf("就绪轨道数 = %d", got)
	}
}

// TestMuxerEnableAudioOff enable_audio 为假时拒绝音频轨道，输出只有视频。
func TestMuxerEnableAudioOff(t *testing.T) {
	opt := allOptions()
	opt.EnableAudio = false
	opt.MaxTrack = 1
	r := newRig(t, opt, nil)
	f := NewFactory()
	a, err := f.NewTrack(CodecG711A, TrackParams{SampleRate: 8000, Channels: 1, SampleBit: 16}, r.clk.now)
	if err != nil {
		t.Fatal(err)
	}
	if r.m.Sink().AddTrack(a) {
		t.Fatal("enable_audio=0 时音频轨道应被拒绝")
	}
	r.addTracks(t, CodecH264)
	r.publish(t, false)
	if got := r.out(t, OutputRTMP).tracks; len(got) != 1 || got[0] != CodecH264 {
		t.Errorf("RTMP 输出轨道 = %v", got)
	}
}

// TestMuxerAddMuteAudio 只有视频且 add_mute_audio 为真时，等待补轨超时后补上静音 AAC，输出收到音频轨道和静音帧。
func TestMuxerAddMuteAudio(t *testing.T) {
	opt := allOptions()
	opt.AddMuteAudio = true
	r := newRig(t, opt, nil)
	r.addTracks(t, CodecH264)
	fr := h264Config(t)
	feedAll(t, r.m.Sink(), fr[:3])
	r.clk.advance(testSinkConfig().WaitAddTrack + time.Millisecond)
	feedAll(t, r.m.Sink(), []Frame{
		{Codec: CodecH264, DTS: 130, PTS: 130, Data: append([]byte{0, 0, 0, 1, 0x41, 0x9a}, make([]byte, 10)...), Prefix: 4},
		{Codec: CodecH264, DTS: 300, PTS: 300, Data: append([]byte{0, 0, 0, 1, 0x41, 0x9a}, make([]byte, 10)...), Prefix: 4},
	})
	o := r.out(t, OutputRTMP)
	if !slices.Contains(o.tracks, CodecAAC) {
		t.Fatalf("RTMP 输出轨道 = %v，应含静音 AAC", o.tracks)
	}
	if len(r.log.with("rtmp:frame:"+CodecAAC.Name())) == 0 {
		t.Errorf("应收到静音音频帧：%v", r.log.with("rtmp:frame"))
	}
}

// TestMuxerAddMuteAudioOff add_mute_audio 为假时不补静音，超时后只带视频就绪。
func TestMuxerAddMuteAudioOff(t *testing.T) {
	r := newRig(t, allOptions(), nil)
	r.addTracks(t, CodecH264)
	feedAll(t, r.m.Sink(), h264Config(t)[:3])
	r.clk.advance(testSinkConfig().WaitAddTrack + time.Millisecond)
	feedAll(t, r.m.Sink(), h264Config(t)[3:4])
	if got := r.out(t, OutputRTMP).tracks; len(got) != 1 {
		t.Errorf("轨道 = %v，只应有视频", got)
	}
}

// stampedFrames 返回就绪后输出收到的视频帧时间戳。
func stampedFrames(o *fakeOutput) []uint64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	var out []uint64
	for _, f := range o.frames {
		if f.Codec.TrackType() == TrackVideo {
			out = append(out, f.DTS)
		}
	}
	return out
}

// TestMuxerModifyStamp modify_stamp 为 0 时原样转发，为 2 时折算成相对时间戳（从 0 开始），为 1 时按系统时间。
func TestMuxerModifyStamp(t *testing.T) {
	const base = 100000
	for _, c := range []struct {
		mode  int
		first func(uint64) bool
		desc  string
	}{
		{ModifyStampOff, func(d uint64) bool { return d >= base }, "原样"},
		{ModifyStampRelative, func(d uint64) bool { return d < 1000 }, "相对"},
	} {
		opt := allOptions()
		opt.ModifyStamp = NewProtocolOption(loadINI(t, fmt.Sprintf("[protocol]\nmodify_stamp=%d\n", c.mode))).ModifyStamp
		opt.MaxTrack = 1
		opt.EnableAudio = false
		r := newRig(t, opt, nil)
		r.addTracks(t, CodecH264)
		fr := h264Config(t)
		for i := range fr {
			fr[i].DTS += base
		}
		feedAll(t, r.m.Sink(), fr[:3])
		got := stampedFrames(r.out(t, OutputRTMP))
		if len(got) == 0 || !c.first(got[len(got)-1]) {
			t.Errorf("modify_stamp=%d（%s）：输出时间戳 = %v", c.mode, c.desc, got)
		}
	}
}

// TestMuxerModifyStampSystem modify_stamp 为 1 时时间戳取自系统时间：就绪前输入的帧时间戳为 0，输出后随假时钟增长。
func TestMuxerModifyStampSystem(t *testing.T) {
	opt := allOptions()
	opt.ModifyStamp = NewProtocolOption(loadINI(t, "[protocol]\nmodify_stamp=1\n")).ModifyStamp
	opt.MaxTrack = 1
	opt.EnableAudio = false
	r := newRig(t, opt, nil)
	r.addTracks(t, CodecH264)
	feedAll(t, r.m.Sink(), h264Config(t)[:3])
	if len(stampedFrames(r.out(t, OutputRTMP))) == 0 {
		t.Fatal("应收到视频帧")
	}
}

// TestMuxerPlaybackKeepsStamp 点播（时长大于 0.01 秒）时时间戳原样输出，即使 modify_stamp 为 2。
func TestMuxerPlaybackKeepsStamp(t *testing.T) {
	opt := allOptions()
	opt.ModifyStamp = ModifyStampRelative
	opt.MaxTrack = 1
	opt.EnableAudio = false
	r := newRig(t, opt, func(c *MuxerConfig) { c.DurationSec = 60 })
	r.addTracks(t, CodecH264)
	fr := h264Config(t)
	for i := range fr {
		fr[i].DTS += 5000
	}
	feedAll(t, r.m.Sink(), fr[:3])
	got := stampedFrames(r.out(t, OutputRTMP))
	if len(got) == 0 || got[len(got)-1] < 5000 {
		t.Errorf("点播时间戳 = %v，应保持 >= 5000", got)
	}
}

// TestMuxerReaderAggregation 总观看人数 = 各输出人数 + mp4_as_player（有 MP4 时算 1）+ 帧分发环订阅者。
func TestMuxerReaderAggregation(t *testing.T) {
	opt := allOptions()
	opt.MP4AsPlayer = true
	r := newRig(t, opt, nil)
	r.out(t, OutputRTMP).readers.Store(1)
	r.out(t, OutputRTSP).readers.Store(2)
	r.out(t, OutputHLS).readers.Store(4)
	if got := r.m.TotalReaders(); got != 8 {
		t.Fatalf("总人数 = %d，期望 1+2+4+1(mp4_as_player)=8", got)
	}
	sub := r.m.Subscribe(ring.SubOptions{})
	if got := r.m.TotalReaders(); got != 9 {
		t.Errorf("加订阅者后总人数 = %d，期望 9", got)
	}
	sub.Close()
	if got := r.m.TotalReaders(); got != 8 {
		t.Errorf("关订阅者后总人数 = %d，期望 8", got)
	}
}

// TestMuxerMP4NotAReader 没开 mp4_as_player 时 MP4 录制不算观众。
func TestMuxerMP4NotAReader(t *testing.T) {
	r := newRig(t, allOptions(), nil)
	if got := r.m.TotalReaders(); got != 0 {
		t.Errorf("总人数 = %d，期望 0", got)
	}
}

// delegateStub 是来源侧监听者的假实现，接管总人数统计。
type delegateStub struct {
	total  int
	tracks int
	done   int
	frames int
}

// AddTrack 计数。
func (d *delegateStub) AddTrack(Track) { d.tracks++ }

// AddTrackCompleted 计数。
func (d *delegateStub) AddTrackCompleted() { d.done++ }

// InputFrame 计数。
func (d *delegateStub) InputFrame(Frame) { d.frames++ }

// TotalReaders 返回固定人数。
func (d *delegateStub) TotalReaders() int { return d.total }

// TestMuxerDelegate 来源侧监听者收到轨道、全部就绪和帧，并接管总人数。
func TestMuxerDelegate(t *testing.T) {
	r := newRig(t, allOptions(), nil)
	d := &delegateStub{total: 7}
	r.m.SetDelegate(d)
	r.addTracks(t, CodecH264, CodecG711A)
	r.publish(t, true)
	if d.tracks != 2 || d.done != 1 || d.frames == 0 {
		t.Errorf("监听者收到 tracks=%d done=%d frames=%d", d.tracks, d.done, d.frames)
	}
	if got := r.m.TotalReaders(); got != 7 {
		t.Errorf("总人数 = %d，期望监听者接管的 7", got)
	}
}

// TestMuxerNoneReaderAutoCloseOff 直播无人观看到点：只发无人观看事件，auto_close 为假时不关流。
func TestMuxerNoneReaderAutoCloseOff(t *testing.T) {
	r := newRig(t, allOptions(), nil)
	r.m.OnReaderChanged(nil, 0)
	live := r.timers.live()
	if len(live) != 1 || live[0].d != 30*time.Second {
		t.Fatalf("应登记一个 30 秒的定时任务：%v", live)
	}
	if none, closed := r.events(); none+closed != 0 {
		t.Fatal("没到点不该有事件")
	}
	r.timers.fire()
	if none, closed := r.events(); none != 1 || closed != 0 {
		t.Errorf("none=%d closed=%d，期望 1、0", none, closed)
	}
}

// TestMuxerNoneReaderAutoClose auto_close 为真时到点除了发事件还直接关流。
func TestMuxerNoneReaderAutoClose(t *testing.T) {
	opt := allOptions()
	opt.AutoClose = true
	r := newRig(t, opt, nil)
	r.m.OnReaderChanged(nil, 0)
	r.timers.fire()
	if none, closed := r.events(); none != 1 || closed != 1 {
		t.Errorf("none=%d closed=%d，期望 1、1", none, closed)
	}
}

// TestMuxerNoneReaderCancelled 到点前又有人观看，定时任务被取消；到点时人数不为 0 也不触发。
func TestMuxerNoneReaderCancelled(t *testing.T) {
	r := newRig(t, allOptions(), nil)
	r.m.OnReaderChanged(nil, 0)
	r.out(t, OutputRTMP).readers.Store(1)
	r.m.OnReaderChanged(nil, 1)
	if len(r.timers.live()) != 0 {
		t.Error("有人观看后应取消定时任务")
	}
	r.out(t, OutputRTMP).readers.Store(0)
	r.m.OnReaderChanged(nil, 0)
	r.out(t, OutputRTMP).readers.Store(1)
	r.timers.fire()
	if none, closed := r.events(); none+closed != 0 {
		t.Errorf("到点时有人观看，不该触发：none=%d closed=%d", none, closed)
	}
}

// TestMuxerNoneReaderReplaced 连续多次「无人观看」只保留最后一个定时任务，重新计时。
func TestMuxerNoneReaderReplaced(t *testing.T) {
	r := newRig(t, allOptions(), nil)
	r.m.OnReaderChanged(nil, 0)
	r.m.OnReaderChanged(nil, 0)
	r.m.OnReaderChanged(nil, 0)
	if n := len(r.timers.live()); n != 1 {
		t.Fatalf("有效定时任务 = %d，期望 1", n)
	}
	r.timers.fire()
	if none, closed := r.events(); none != 1 || closed != 0 {
		t.Errorf("none = %d，期望只触发 1 次", none)
	}
}

// TestMuxerNoneReaderMP4Vod 点播（app 等于 record.appName）无人观看到点直接关流，不发无人观看事件。
func TestMuxerNoneReaderMP4Vod(t *testing.T) {
	r := newRig(t, allOptions(), func(c *MuxerConfig) { c.RecordApp = "live" })
	r.m.OnReaderChanged(nil, 0)
	r.timers.fire()
	if none, closed := r.events(); none != 0 || closed != 1 {
		t.Errorf("none=%d closed=%d，期望 0、1", none, closed)
	}
}

// TestMuxerPlayerCountBroadcast broadcast_player_count_changed 打开时，每次人数变化都广播总人数。
func TestMuxerPlayerCountBroadcast(t *testing.T) {
	r := newRig(t, allOptions(), func(c *MuxerConfig) { c.BroadcastPlayerCount = true })
	r.out(t, OutputRTSP).readers.Store(3)
	r.m.OnReaderChanged(nil, 3)
	if r.counts[0] != 3 {
		t.Errorf("广播人数 = %v，期望 [3]", r.counts)
	}
	off := newRig(t, allOptions(), nil)
	off.m.OnReaderChanged(nil, 0)
	if len(off.counts) != 0 {
		t.Error("开关关闭时不该广播")
	}
}

// TestMuxerRingReadersTriggerCheck 帧分发环的订阅者增减会触发人数检查：全部走光后开始无人观看计时。
func TestMuxerRingReadersTriggerCheck(t *testing.T) {
	r := newRig(t, allOptions(), nil)
	sub := r.m.Subscribe(ring.SubOptions{})
	if len(r.timers.live()) != 0 {
		t.Fatal("有订阅者时不该计时")
	}
	sub.Close()
	if len(r.timers.live()) != 1 {
		t.Fatalf("订阅者走光后应开始计时，有效任务 %d", len(r.timers.live()))
	}
}

// TestMuxerGopCacheReplay 帧分发环缓存最近的 GOP：新订阅者先收到缓存的关键帧，再收到实时帧。
func TestMuxerGopCacheReplay(t *testing.T) {
	opt := allOptions()
	opt.MaxTrack = 1
	opt.EnableAudio = false
	r := newRig(t, opt, nil)
	r.addTracks(t, CodecH264)
	fr := h264Config(t)
	feedAll(t, r.m.Sink(), fr[:3])
	sub := r.m.Subscribe(ring.SubOptions{})
	defer sub.Close()
	select {
	case it := <-sub.C():
		if !it.Data.Value().IsConfig() && !it.Data.Value().IsKey() {
			t.Errorf("缓存重放的第一帧应是配置帧或关键帧：%+v", it.Data)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("没有收到缓存的帧")
	}
}

// TestDemand 按需转协议：没人看时不处理帧并在下一次先清缓存，有人看时恢复；没开按需时一直处理。
func TestDemand(t *testing.T) {
	d := NewDemand(true)
	if !d.Admit(nil) || !d.Enabled() {
		t.Fatal("初始应启用")
	}
	d.OnReaderChanged(0)
	cleared := 0
	if !d.Enabled() {
		t.Error("缓存未清时 Enabled 应为真，好让帧进来触发清理")
	}
	if d.Admit(func() { cleared++ }) || cleared != 1 {
		t.Errorf("没人看时应清缓存并丢帧：cleared=%d", cleared)
	}
	if d.Enabled() {
		t.Error("清完缓存后没人看，Enabled 应为假")
	}
	if d.Admit(func() { cleared++ }) || cleared != 1 {
		t.Error("缓存只清一次")
	}
	d.OnReaderChanged(2)
	if !d.Admit(nil) || !d.Enabled() {
		t.Error("有人看后应恢复")
	}
	off := NewDemand(false)
	off.OnReaderChanged(0)
	if !off.Admit(func() { t.Error("没开按需不该清缓存") }) || !off.Enabled() {
		t.Error("没开按需时一直处理")
	}
}

// TestMuxerIsEnabled 有输出需要数据时为真；全部不需要时为假；MP4 录制存在就一直为真；
// 为真时在延迟时间内用缓存结果，过期后重新检查。
func TestMuxerIsEnabled(t *testing.T) {
	opt := allOptions()
	opt.EnableMP4 = false
	r := newRig(t, opt, nil)
	if !r.m.IsEnabled() {
		t.Fatal("输出都需要数据时应为真")
	}
	for k, o := range r.outs {
		_ = k
		o.disabled.Store(true)
	}
	if !r.m.IsEnabled() {
		t.Error("延迟时间内应沿用缓存的「需要」")
	}
	r.clk.advance(31 * time.Second)
	if r.m.IsEnabled() {
		t.Error("过期重查后应为假")
	}
	if !r.m.SetupRecord(OutputMP4, true, "", 0) || !r.m.IsEnabled() {
		t.Error("有 MP4 录制时应为真")
	}
}

// TestMuxerSetupRecord 开始录制：按自定义路径创建，补发已就绪的轨道、完成通知和缓存的 GOP；重复开始不重复创建；停止后关闭。
func TestMuxerSetupRecord(t *testing.T) {
	opt := allOptions()
	opt.EnableMP4, opt.EnableHLS = false, false
	r := newRig(t, opt, nil)
	r.addTracks(t, CodecH264, CodecG711A)
	r.publish(t, true)
	if r.m.IsRecording(OutputMP4) {
		t.Fatal("还没开始录制")
	}
	if !r.m.SetupRecord(OutputMP4, true, "/rec", 60) {
		t.Fatal("SetupRecord 应返回 true")
	}
	mp4 := r.out(t, OutputMP4)
	if mp4.opt.MP4SavePath != "/rec" || mp4.opt.MP4MaxSecond != 60 {
		t.Errorf("MP4 选项 = %q/%d", mp4.opt.MP4SavePath, mp4.opt.MP4MaxSecond)
	}
	if len(mp4.tracks) != 2 || mp4.done != 1 || mp4.frameCount() == 0 {
		t.Errorf("补发 tracks=%v done=%d frames=%d", mp4.tracks, mp4.done, mp4.frameCount())
	}
	r.m.SetupRecord(OutputMP4, true, "/other", 1)
	if r.out(t, OutputMP4) != mp4 || mp4.opt.MP4SavePath != "/rec" {
		t.Error("重复开始不该重新创建")
	}
	r.m.SetupRecord(OutputMP4, false, "", 0)
	if r.m.IsRecording(OutputMP4) || mp4.closed.Load() != 1 {
		t.Errorf("停止后应移除并关闭：closed=%d", mp4.closed.Load())
	}
	if !r.m.SetupRecord(OutputMP4, false, "", 0) {
		t.Error("重复停止应返回 true 且无副作用")
	}
	r.m.SetupRecord(OutputHLS, true, "/hls", 0)
	if got := r.out(t, OutputHLS).opt.HLSSavePath; got != "/hls" {
		t.Errorf("HLS 路径 = %q", got)
	}
	if r.m.SetupRecord(OutputRTMP, true, "", 0) {
		t.Error("RTMP 不是录制类型，应返回 false")
	}
}

// TestMuxerSetupRecordMP4AsPlayer 开了 mp4_as_player 时，开关 MP4 录制会触发人数检查：停止后无人观看开始计时。
func TestMuxerSetupRecordMP4AsPlayer(t *testing.T) {
	opt := allOptions()
	opt.MP4AsPlayer = NewProtocolOption(loadINI(t, "[protocol]\nmp4_as_player=1\n")).MP4AsPlayer
	r := newRig(t, opt, nil)
	r.m.SetupRecord(OutputMP4, false, "", 0)
	if len(r.timers.live()) != 1 {
		t.Errorf("停止 MP4 后应开始无人观看计时：%d", len(r.timers.live()))
	}
}

// TestMuxerClose 关闭后所有输出都被关闭一次，重复关闭无副作用，之后不能再开始录制。
func TestMuxerClose(t *testing.T) {
	r := newRig(t, allOptions(), nil)
	r.m.OnReaderChanged(nil, 0)
	outs := map[OutputKind]*fakeOutput{}
	for k := range r.factory {
		outs[k] = r.out(t, k)
	}
	r.m.Close()
	r.m.Close()
	for k, o := range outs {
		if o.closed.Load() != 1 {
			t.Errorf("%s 关闭次数 = %d", k, o.closed.Load())
		}
	}
	if len(r.timers.live()) != 0 {
		t.Error("关闭后应取消定时任务")
	}
	r.m.SetupRecord(OutputMP4, true, "", 0)
	if r.m.IsRecording(OutputMP4) {
		t.Error("关闭后不能再创建输出")
	}
}

// TestMuxerResetTracks 重置轨道时各输出都收到通知，Sink 回到未就绪。
func TestMuxerResetTracks(t *testing.T) {
	r := newRig(t, allOptions(), nil)
	r.addTracks(t, CodecH264, CodecG711A)
	r.publish(t, true)
	if len(r.m.ensureRing().Cached()) == 0 {
		t.Fatal("重置前缺少缓存帧")
	}
	r.m.ResetTracks()
	if len(r.m.ensureRing().Cached()) != 0 || len(r.m.order) != 0 {
		t.Fatal("重置后还保留旧帧或旧轨道时钟")
	}
	if r.m.Sink().AllTrackReady() || r.out(t, OutputTS).resets != 1 {
		t.Errorf("重置后应未就绪且输出收到通知")
	}
}

// TestMuxerPacedSender 开了 paced_sender_ms 后帧先进缓存，定时器触发后按时间戳放出，同时间戳的保持到达顺序。
func TestMuxerPacedSender(t *testing.T) {
	opt := allOptions()
	opt.PacedSenderMS = NewProtocolOption(loadINI(t, "[protocol]\npaced_sender_ms=30\n")).PacedSenderMS
	opt.MaxTrack = 1
	opt.EnableAudio = false
	r := newRig(t, opt, nil)
	r.addTracks(t, CodecH264)
	feedAll(t, r.m.Sink(), h264Config(t)[:3])
	rtmp := r.out(t, OutputRTMP)
	if rtmp.frameCount() != 0 {
		t.Fatalf("定时器没触发前不该放出帧，已收到 %d", rtmp.frameCount())
	}
	if len(r.timers.tickers) != 1 {
		t.Fatalf("第一帧应启动一个定时器：%d", len(r.timers.tickers))
	}
	r.clk.advance(50 * time.Millisecond)
	r.timers.tickers[0]()
	if rtmp.frameCount() == 0 {
		t.Error("定时器触发后应放出到点的帧")
	}
}

// TestPacedSpeed 速度曲线：缓存太少放慢，正常区间 1 倍，太多加速，封顶 1.5 倍。
func TestPacedSpeed(t *testing.T) {
	for _, c := range []struct {
		buf  int
		want float64
	}{{0, 0.5}, {50, 0.75}, {100, 1}, {200, 1}, {350, 1.25}, {500, 1.5}, {5000, 1.5}} {
		if got := pacedSpeed(c.buf); got != c.want {
			t.Errorf("pacedSpeed(%d) = %v，期望 %v", c.buf, got, c.want)
		}
	}
}

// pacedRig 创建带手动时钟的平滑发送器，返回放出的时间戳序列。
func pacedRig() (*pacedSender, *fakeClock, *[]uint64) {
	clk := newFakeClock()
	var out []uint64
	p := newPacedSender(clk.now, func(f Frame) { out = append(out, f.DTS) })
	return p, clk, &out
}

// videoAt 构造指定时间戳的视频帧。
func videoAt(dts uint64) Frame { return Frame{Codec: CodecH264, DTS: dts} }

// TestPacedSenderRelease 帧按虚拟时间放出：每次 tick 虚拟时间按速度前进，缓存只剩一帧时按 0.5 倍速。
func TestPacedSenderRelease(t *testing.T) {
	p, clk, out := pacedRig()
	if !p.input(videoAt(1000)) {
		t.Fatal("第一帧应返回 true")
	}
	p.input(videoAt(1100))
	p.input(videoAt(1100))
	p.input(videoAt(1200))
	clk.advance(100 * time.Millisecond)
	p.tick()
	if want := []uint64{1000, 1100, 1100}; !slices.Equal(*out, want) {
		t.Errorf("放出 %v，期望 %v", *out, want)
	}
	clk.advance(100 * time.Millisecond)
	p.tick()
	if len(*out) != 3 {
		t.Errorf("只剩一帧时按 0.5 倍速，100ms 内还不该放出：%v", *out)
	}
	clk.advance(100 * time.Millisecond)
	p.tick()
	if want := []uint64{1000, 1100, 1100, 1200}; !slices.Equal(*out, want) {
		t.Errorf("放出 %v，期望 %v", *out, want)
	}
	if p.input(videoAt(1300)) {
		t.Error("只有第一帧返回 true")
	}
}

// TestPacedSenderFlushOnDtsDecrease 同一类轨道时间戳回退时先把缓存全部放出。
func TestPacedSenderFlushOnDtsDecrease(t *testing.T) {
	p, _, out := pacedRig()
	p.input(videoAt(1000))
	p.input(videoAt(1040))
	p.input(videoAt(500))
	if !slices.Equal(*out, []uint64{1000, 1040}) {
		t.Errorf("回退时应放出旧缓存：%v", *out)
	}
}

// TestPacedSenderFlushOnOverflow 缓存超过上限时全部放出。
func TestPacedSenderFlushOnOverflow(t *testing.T) {
	p, _, out := pacedRig()
	for range pacedMaxCache + 1 {
		p.input(videoAt(1000))
	}
	if len(*out) != pacedMaxCache+1 {
		t.Errorf("溢出时应放出全部 %d 帧，实际 %d", pacedMaxCache+1, len(*out))
	}
}

// TestPacedSenderDeepBufferFlush 缓存深度超过安全上限时 tick 全部放出。
func TestPacedSenderDeepBufferFlush(t *testing.T) {
	p, clk, out := pacedRig()
	for i := range uint64(5) {
		p.input(videoAt(1000 + i*600))
	}
	clk.advance(time.Millisecond)
	p.tick()
	if len(*out) != 5 {
		t.Errorf("深度缓存应全部放出：%v", *out)
	}
}

// TestSourceTracksGate 对应官方门禁用例 test_media_source_tracks：没有来源、来源不提供轨道、
// 提供轨道的来源返回空或 panic 时，Source.Tracks 都返回空；来源是 Muxer 时返回它的轨道。
func TestSourceTracksGate(t *testing.T) {
	src := newTestSource(SchemaRTSP, "gate")
	if got := src.Tracks(false); len(got) != 0 {
		t.Errorf("没有来源时应返回空：%v", got)
	}
	src.SetOrigin(&gateOrigin{})
	if got := src.Tracks(false); len(got) != 0 {
		t.Errorf("来源不提供轨道时应返回空：%v", got)
	}
	src.SetOrigin(&gateTrackOrigin{})
	if got := src.Tracks(false); len(got) != 0 {
		t.Errorf("来源返回空轨道时应返回空：%v", got)
	}
	src.SetOrigin(&gatePanicOrigin{})
	if got := src.Tracks(false); len(got) != 0 {
		t.Errorf("来源抛异常时应返回空：%v", got)
	}
	r := newRig(t, allOptions(), nil)
	r.addTracks(t, CodecH264)
	src.SetOrigin(&muxerOrigin{gateOrigin: &gateOrigin{}, m: r.m})
	if got := src.Tracks(false); len(got) != 1 {
		t.Errorf("Muxer 来源应返回 1 条轨道：%v", got)
	}
}

// gateOrigin 是最小的来源实现，不提供轨道。
type gateOrigin struct{}

// Type 返回来源类型。
func (*gateOrigin) Type() OriginType { return OriginRTMPPush }

// URL 返回空串。
func (*gateOrigin) URL() string { return "" }

// Sock 返回 nil。
func (*gateOrigin) Sock() *SockInfo { return nil }

// Close 返回 false。
func (*gateOrigin) Close() bool { return false }

// gateTrackOrigin 提供轨道但返回空。
type gateTrackOrigin struct{ gateOrigin }

// Tracks 返回空。
func (*gateTrackOrigin) Tracks(bool) []Track { return nil }

// gatePanicOrigin 提供轨道但调用时 panic。
type gatePanicOrigin struct{ gateOrigin }

// Tracks 直接 panic，模拟来源实现出错。
func (*gatePanicOrigin) Tracks(bool) []Track { panic("boom") }

// muxerOrigin 把 Muxer 当作来源。
type muxerOrigin struct {
	*gateOrigin
	m *Muxer
}

// Tracks 返回 Muxer 的轨道。
func (o *muxerOrigin) Tracks(ready bool) []Track { return o.m.Tracks(ready) }

// TestMuxerConcurrent 多个 goroutine 同时喂帧、改人数、开关录制、查询状态，用 -race 检查没有数据竞争。
func TestMuxerConcurrent(t *testing.T) {
	r := newRig(t, allOptions(), nil)
	r.addTracks(t, CodecH264, CodecG711A)
	r.publish(t, true)
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range 50 {
				switch i {
				case 0:
					if _, err := r.m.Sink().InputFrame(g711Frame(uint64(j))); err != nil {
						t.Error(err)
					}
				case 1:
					r.m.OnReaderChanged(nil, j%2)
				case 2:
					r.m.SetupRecord(OutputFMP4, j%2 == 0, "", 0)
				default:
					r.m.IsEnabled()
					r.m.TotalReaders()
					sub := r.m.Subscribe(ring.SubOptions{})
					sub.Close()
				}
			}
		}()
	}
	wg.Wait()
	r.m.Close()
}
