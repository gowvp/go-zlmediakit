package hls

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/media"
)

// waitLimit 是测试里等异步事件的上限：事件到了立刻返回，只有失败时才会等满。
const waitLimit = 10 * time.Second

// flowCall 是记录下来的一次 on_flow_report 调用。
type flowCall struct {
	info     media.MediaInfo
	session  hook.Session
	total    uint64
	duration uint64
	isPlayer bool
}

// recordingHooks 是假的 Hooks：记录 on_record_ts 和 on_flow_report，流量阈值由 flowOver 决定。
type recordingHooks struct {
	mu       sync.Mutex
	records  []hook.RecordInfo
	flows    []flowCall
	flowOver bool
}

// RecordTs 记录一次切片完成通知。
func (h *recordingHooks) RecordTs(_ context.Context, info hook.RecordInfo) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.records = append(h.records, info)
}

// FlowThresholdReached 由 flowOver 决定。
func (h *recordingHooks) FlowThresholdReached(uint64) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.flowOver
}

// FlowReport 记录一次流量上报。
func (h *recordingHooks) FlowReport(_ context.Context, info media.MediaInfo, s hook.Session, total, duration uint64, isPlayer bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.flows = append(h.flows, flowCall{info: info, session: s, total: total, duration: duration, isPlayer: isPlayer})
}

// recordCount 返回收到的切片完成通知个数。
func (h *recordingHooks) recordCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.records)
}

// flowCount 返回收到的流量上报个数。
func (h *recordingHooks) flowCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.flows)
}

// testClock 是可以手动拨动的假时钟，并发安全。
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

// now 返回当前假时间。
func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

// advance 把假时间往后拨 d。
func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// timerTask 是一个等着被触发的延迟任务。
type timerTask struct {
	delay time.Duration
	f     func()
}

// timerQueue 收集 Env.AfterFunc 安排的延迟任务，由测试手动触发，避免等真实时间。
type timerQueue struct {
	mu    sync.Mutex
	tasks []timerTask
}

// afterFunc 只登记任务，不真的计时。
func (q *timerQueue) afterFunc(d time.Duration, f func()) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.tasks = append(q.tasks, timerTask{delay: d, f: f})
}

// delays 返回当前登记的任务的延迟时间。
func (q *timerQueue) delays() []time.Duration {
	q.mu.Lock()
	defer q.mu.Unlock()
	var out []time.Duration
	for _, tk := range q.tasks {
		out = append(out, tk.delay)
	}
	return out
}

// fireAll 把登记的任务全部执行一遍并清空。
func (q *timerQueue) fireAll() {
	q.mu.Lock()
	tasks := q.tasks
	q.tasks = nil
	q.mu.Unlock()
	for _, tk := range tasks {
		tk.f()
	}
}

// testEnv 是一次测试用的 HLS 环境：默认配置（可覆盖）、真实的流注册表、临时目录当保存根目录、假 Hook、假时钟和手动触发的定时器。
type testEnv struct {
	*Env
	root   string
	hooks  *recordingHooks
	clock  *testClock
	timers *timerQueue
}

// newTestEnv 创建测试环境，kv 是要覆盖的 config.ini 键值；假时钟固定在一个本地时间上，切片目录名因此是确定的。
func newTestEnv(t *testing.T, kv map[string]string) *testEnv {
	t.Helper()
	cfg := config.New()
	if len(kv) > 0 {
		if _, err := cfg.Update(kv, nil, filepath.Join(t.TempDir(), "config.ini")); err != nil {
			t.Fatal(err)
		}
	}
	te := &testEnv{
		root:   filepath.ToSlash(t.TempDir()),
		hooks:  &recordingHooks{},
		clock:  &testClock{t: time.Date(2026, 12, 18, 23, 28, 6, 0, time.Local)},
		timers: &timerQueue{},
	}
	// 根目录里放一个哨兵文件：删空目录是一路往上删的，有它在就会停在根目录，不会把测试的临时目录往上清掉。
	if err := os.WriteFile(filepath.Join(te.root, "keep.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	te.Env = &Env{
		Config:       cfg,
		Registry:     media.NewRegistry(func() media.RegistryConfig { return media.RegistryConfigFrom(cfg.Snapshot()) }),
		Hooks:        te.hooks,
		AbsolutePath: te.absolutePath,
		Clock:        te.clock.now,
		AfterFunc:    te.timers.afterFunc,
	}
	return te
}

// absolutePath 把相对路径接在保存根目录后面：根目录本身是相对路径时先落到测试的临时目录下。
func (te *testEnv) absolutePath(rel, root string) string {
	if filepath.IsAbs(root) {
		return filepath.ToSlash(filepath.Join(root, rel))
	}
	return filepath.ToSlash(filepath.Join(te.root, strings.TrimPrefix(root, "./"), rel))
}

// streamDir 返回某路流在默认保存根目录下的目录。
func (te *testEnv) streamDir(app, stream string) string {
	return te.absolutePath(app+"/"+stream, "./hls_root")
}

// option 返回按当前配置生成的转协议选项。
func (te *testEnv) option() media.ProtocolOption {
	return media.NewProtocolOption(te.Config.Snapshot())
}

// tupleOf 返回默认虚拟主机下测试用的流标识。
func tupleOf(app, stream string) media.MediaTuple {
	return media.MediaTuple{Vhost: media.DefaultVhost, App: app, Stream: stream}
}

// newRecorderFor 创建一路流的 HLS 输出并加入一条 H.264 视频轨道，返回输出本身。
func (te *testEnv) newRecorderFor(t *testing.T, app, stream string, opt media.ProtocolOption) *Recorder {
	t.Helper()
	rec := te.newRecorder(tupleOf(app, stream), opt)
	if !rec.AddTrack(fakeTrack{codec: media.CodecH264}) {
		t.Fatal("H.264 轨道应当被接受")
	}
	return rec
}

// fakeTrack 是只有编码类型的假轨道：HLS 输出只看 Codec。
type fakeTrack struct{ codec media.CodecID }

// Codec 返回编码类型。
func (f fakeTrack) Codec() media.CodecID { return f.codec }

// Ready 总是就绪。
func (f fakeTrack) Ready() bool { return true }

// Input 原样转发。
func (f fakeTrack) Input(fr media.Frame) ([]media.Frame, error) { return []media.Frame{fr}, nil }

// Info 返回最简单的轨道信息。
func (f fakeTrack) Info() media.TrackInfo { return media.TrackInfo{CodecID: f.codec, Ready: true} }

// 一个 H.264 访问单元里的各个 NAL（带 4 字节起始码）。第二个字节的最高位是 1，
// 表示 first_mb_in_slice 为 0，帧才算「能独立解码」。
var (
	nalSPS = []byte{0, 0, 0, 1, 0x67, 0x42, 0x00, 0x1f, 0xe9}
	nalPPS = []byte{0, 0, 0, 1, 0x68, 0xce, 0x3c, 0x80}
	nalIDR = []byte{0, 0, 0, 1, 0x65, 0x88, 0x84, 0x00, 0x33}
	nalP   = []byte{0, 0, 0, 1, 0x41, 0x9a, 0x24, 0x6c}
)

// h264Frame 把一个 NAL 包成时间戳为 dts 的视频帧。
func h264Frame(nal []byte, dts uint64) media.Frame {
	return media.Frame{Codec: media.CodecH264, DTS: dts, PTS: dts, Data: nal, Prefix: 4}
}

// aacFrame 造一个带 7 字节 ADTS 头的 AAC 帧；prefix 为 0 表示没有 ADTS 头。
func aacFrame(dts uint64, prefix int) media.Frame {
	data := []byte{0xFF, 0xF1, 0x50, 0x80, 0x01, 0x1F, 0xFC, 0x21, 0x22}
	return media.Frame{Codec: media.CodecAAC, DTS: dts, PTS: dts, Data: data, Prefix: prefix}
}

// feedVideo 以 step 毫秒的间隔往输出里喂 n 个视频访问单元，每 gop 个一个关键帧（SPS、PPS、IDR 同一时间戳）。
// 返回最后一个访问单元的时间戳。合并器要等下一个时间戳的帧到来才输出上一个，所以最后一个要靠 Close 冲出去。
func feedVideo(out media.Output, start uint64, n, gop int, step uint64) uint64 {
	var dts uint64
	for i := range n {
		dts = start + uint64(i)*step
		if i%gop == 0 {
			out.InputFrame(h264Frame(nalSPS, dts))
			out.InputFrame(h264Frame(nalPPS, dts))
			out.InputFrame(h264Frame(nalIDR, dts))
			continue
		}
		out.InputFrame(h264Frame(nalP, dts))
	}
	return dts
}

// eventually 轮询条件直到成立或超时，不用固定时间的等待。
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(waitLimit)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("等待超时：%s", what)
		}
		time.Sleep(time.Millisecond)
	}
}
