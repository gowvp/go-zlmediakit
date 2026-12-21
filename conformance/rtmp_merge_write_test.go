package conformance

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"runtime"
	"strings"

	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
	"github.com/gowvp/go-zlmediakit/internal/flv"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

const (
	// mergeWindowMS 是用例里打开的 general.mergeWriteMS；远大于推流间隔，才能看出批量到达。
	mergeWindowMS = 400
	// mergeTick 是推流节奏：每 mergeTick 推一个视频包，错开一半再推一个音频包，保证关闭合并时两类包不会同时到达。
	mergeTick = 40 * time.Millisecond
	// mergeSettle 是拉流开始后忽略的时长，避开 GOP 缓存回放造成的初始突发。
	mergeSettle = 800 * time.Millisecond
	// mergeBurstWindow 是判断「同时到达」的时间窗，真实网络里同一次发送的包相隔远小于它。
	mergeBurstWindow = 10 * time.Millisecond
	// mergeBurstMin 是判定为批量到达的最小包数；即时发送时最多把相邻两个包粘在一起。
	mergeBurstMin = 6
	// mergeBurstCount 要求独立的两批，读端偶尔被暂停一次不会把逐包发送算成合并写。
	mergeBurstCount = 2
	// mergeReloadAfter 是拉流开始后修改配置的时刻，mergeReloadSkip 是修改后忽略的过渡时长。
	mergeReloadAfter = 2 * time.Second
	mergeReloadSkip  = 800 * time.Millisecond
	// mergeStream 是推流流名；每个子用例各有一台服务，不会重名。
	mergeStream = "merge"
	// mergeDeadline 留出服务启动、推流与拉流握手的时间。
	mergeDeadline = 30 * time.Second
	// mergeViewers 用两个观众证明合并写对每个观众都完整、互不影响。
	mergeViewers = 2
)

// mergeEvent 是推流端按时间表发送的一个媒体包。
type mergeEvent struct {
	at      time.Duration
	typ     uint8
	stamp   uint32
	payload []byte
}

// mergeSource 按真实节奏依次吐出媒体包：先发两个配置包和一个关键帧，之后每个节拍一组视频和音频。
type mergeSource struct {
	events []mergeEvent
	next   int
	start  time.Time
	ready  chan struct{}
	before func(mergeEvent) error
}

// newMergeSource 生成 total 时长的推流时间表。
func newMergeSource(t *testing.T, total time.Duration) *mergeSource {
	t.Helper()
	// 用连续编码的视频验证解码顺序。重复同一 P 帧会破坏解码器的参考帧状态。
	gop := "250"
	if total == longGOPDuration {
		gop = "500"
	}
	raw, err := exec.CommandContext(t.Context(), "ffmpeg", "-v", "error", "-f", "lavfi", "-i", "color=black:s=64x48:r=25", "-frames:v", fmt.Sprint(int(total/mergeTick)), "-c:v", "libx264", "-threads", "1", "-profile:v", "baseline", "-g", gop, "-bsf:v", "filter_units=remove_types=6", "-f", "flv", "pipe:1").Output()
	if err != nil {
		t.Fatal(err)
	}
	var video [][]byte
	if err := flv.ParseStream(bytes.NewReader(raw), func(pkt *rtmp.Packet) error {
		if pkt.Type == rtmp.TypeVideo && len(pkt.Payload) > 5 {
			video = append(video, pkt.Payload)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(video) != int(total/mergeTick)+1 {
		t.Fatalf("视频素材缺少帧，只有 %d 包", len(video))
	}
	s := &mergeSource{ready: make(chan struct{})}
	s.events = append(s.events,
		mergeEvent{typ: rtmp.TypeVideo, payload: video[0]},
		mergeEvent{typ: rtmp.TypeAudio, payload: w.AACConfig()},
		mergeEvent{typ: rtmp.TypeVideo, payload: video[1]},
	)
	for at := mergeTick; at < total; at += mergeTick {
		s.events = append(s.events,
			mergeEvent{at: at, typ: rtmp.TypeVideo, stamp: uint32(at / time.Millisecond), payload: video[1+at/mergeTick]},
			mergeEvent{at: at + mergeTick/2, typ: rtmp.TypeAudio, stamp: uint32((at + mergeTick/2) / time.Millisecond), payload: w.AACFrame()},
		)
	}
	return s
}

// MetaData 随源发布宽高和编码，拉流端据此确认是本次推流。
func (s *mergeSource) MetaData() (any, bool) {
	return rtmp.Object{"width": 64, "height": 48, "videocodecid": 7, "audiocodecid": 10}, true
}

// ReadPacket 等到事件的计划时刻再返回；时间表用完后主动断开，观察服务端如何清空尾包。
func (s *mergeSource) ReadPacket(ctx context.Context) (uint8, uint32, []byte, error) {
	if s.start.IsZero() {
		s.start = time.Now()
	}
	if s.next >= len(s.events) {
		return 0, 0, nil, io.EOF
	}
	ev := s.events[s.next]
	s.next++
	select {
	case <-time.After(time.Until(s.start.Add(ev.at))):
	case <-ctx.Done():
		return 0, 0, nil, ctx.Err()
	}
	if s.before != nil {
		if err := s.before(ev); err != nil {
			return 0, 0, nil, err
		}
	}
	if s.next == 3 {
		close(s.ready)
	}
	return ev.typ, ev.stamp, ev.payload, nil
}

// mergeArrival 是拉流端收到的一个媒体包。
type mergeArrival struct {
	at      time.Time
	typ     uint8
	stamp   uint32
	payload []byte
}

// mergeSink 记录每个媒体包的到达时刻和载荷，关流后再解码。
type mergeSink struct {
	configured chan struct{}
	arrivals   []mergeArrival
}

// SetMetaData 元数据不参与比较。
func (s *mergeSink) SetMetaData(any) error { return nil }

// WritePacket 记录到达时刻。
func (s *mergeSink) WritePacket(typ uint8, stamp uint32, payload []byte) error {

	s.arrivals = append(s.arrivals, mergeArrival{at: time.Now(), typ: typ, stamp: stamp, payload: bytes.Clone(payload)})
	if len(s.arrivals) == 2 {
		close(s.configured)
	}
	return nil
}

// Close 满足接收端接口。
func (s *mergeSink) Close() error { return nil }

// mergeDoc 是写进金样的布尔结论，不含任何毫秒数。
type mergeDoc struct {
	// FirstDelayed 比较推流起点与首个关键帧，仅在起播阶段以半个窗口区分等待合并和即时到达。
	FirstDelayed bool `json:"first_delayed,omitempty"`
	// Batched 表示分析区间内出现多次独立的批量到达。
	Batched bool `json:"batched"`
	// Complete 表示分析区间内每类媒体的时间戳都按推流间隔递增且两轨齐全。
	Complete bool `json:"complete"`
}

// mergeAnalyze 用 O(n) 滑动窗口统计独立的到达批次，同时逐轨检查每包时间戳。
func mergeAnalyze(arrivals []mergeArrival, from, to time.Time) mergeDoc {
	var seg []mergeArrival
	for _, a := range arrivals {
		if !a.at.Before(from) && a.at.Before(to) && a.stamp > 0 {
			seg = append(seg, a)
		}
	}
	doc := mergeDoc{Complete: true}
	last := map[uint8]uint32{}
	left, batches := 0, 0
	var burst time.Time
	for i, a := range seg {
		if prev, ok := last[a.typ]; ok && a.stamp != prev+uint32(mergeTick/time.Millisecond) {
			doc.Complete = false
		}
		last[a.typ] = a.stamp
		for a.at.Sub(seg[left].at) > mergeBurstWindow {
			left++
		}
		if i-left+1 >= mergeBurstMin && seg[left].at.Sub(burst) > mergeBurstWindow {
			batches++
			burst = a.at
		}
	}
	doc.Batched = batches >= mergeBurstCount
	doc.Complete = doc.Complete && last[rtmp.TypeAudio] != 0 && last[rtmp.TypeVideo] != 0
	return doc
}

// mergePlay 让一个观众拉流并持续记录，直到上下文结束。
func mergePlay(ctx context.Context, url string) (*mergeSink, <-chan error) {
	sink := &mergeSink{configured: make(chan struct{})}
	done := make(chan error, 1)
	go func() { done <- rtmp.NewPuller(url).Run(ctx, sink) }()
	return sink, done
}

// mergeSetConfig 在线修改 general.mergeWriteMS。
func mergeSetConfig(srv harness.Server, ms int) error {
	q := url.Values{"secret": {srv.Secret()}, "general.mergeWriteMS": {fmt.Sprint(ms)}}
	resp, err := (&http.Client{Timeout: mergeDeadline}).Get(srv.HTTPBaseURL() + "/index/api/setServerConfig?" + q.Encode())
	if err != nil {
		return err
	}
	defer resp.Body.Close() // 尽力清理：释放响应体
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("setServerConfig %s %s", resp.Status, body)
	}
	return nil
}

// mergeObserve 推流并让 mergeViewers 个观众同时拉流，reloadTo>=0 时在拉流 mergeReloadAfter 后改配置。
// 返回每个观众在配置改动前后两个区间的结论；不改配置时只有一个区间。
// 允许超长：在同一条时间线上完成发布、并发订阅、修改配置和等待关流，保留各阶段的边界。
func mergeObserve(t *testing.T, srv harness.Server, total time.Duration, reloadTo int) (any, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), total+mergeDeadline)
	defer cancel()
	src := newMergeSource(t, total)
	pushURL := "rtmp://" + harness.ServerAddr(srv, srv.Ports().RTMP) + "/live/" + mergeStream
	pushed := make(chan error, 1)
	go func() { pushed <- rtmp.NewPusher(pushURL).Run(ctx, src) }()
	select {
	case err := <-pushed:
		return nil, fmt.Errorf("推流失败 %w", err)
	case <-src.ready:
	}
	begin := src.start
	sinks := make([]*mergeSink, mergeViewers)
	var plays []<-chan error
	for i := range sinks {
		var done <-chan error
		sinks[i], done = mergePlay(ctx, pushURL)
		plays = append(plays, done)
	}
	var reloadAt time.Time
	if reloadTo >= 0 {
		<-time.After(mergeReloadAfter)
		if err := mergeSetConfig(srv, reloadTo); err != nil {
			return nil, err
		}
		reloadAt = time.Now()
		late, done := mergePlay(ctx, pushURL)
		sinks, plays = append(sinks, late), append(plays, done)
	}
	if err := <-pushed; !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("推流提前退出: %w", err)
	}
	for i, done := range plays {
		if err := <-done; !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("观众 %d 播放结束: %w", i, err)
		}
	}
	return mergeDocs(t, sinks, begin, reloadAt, src.events)
}

// mergeDocs 汇总各观众的结论：先按到达时间切区间，再逐个观众分析。
func mergeDocs(t *testing.T, sinks []*mergeSink, begin, reloadAt time.Time, events []mergeEvent) (any, error) {
	t.Helper()
	end := time.Now()
	var out []map[string]mergeDoc
	for i, s := range sinks {
		arr := s.arrivals
		if len(arr) < 3 {
			return nil, fmt.Errorf("观众 %d 只收到 %d 个包", i, len(arr))
		}
		joined := begin
		if i >= mergeViewers {
			joined = reloadAt
		}
		first := arr[2].at.Sub(joined)
		last := arr[len(arr)-1]
		t.Logf("观众 %d 收到 %d 包，首帧 %v，末包 %d，末包相对计划延迟 %v", i, len(arr), first, last.stamp, last.at.Sub(begin)-time.Duration(events[len(events)-1].stamp)*time.Millisecond)
		if err := mergeCheckFrames(t, arr, events); err != nil {
			return nil, fmt.Errorf("观众 %d: %w", i, err)
		}
		if i >= mergeViewers {
			out = append(out, map[string]mergeDoc{"late": mergeAnalyze(arr, reloadAt.Add(mergeReloadSkip), end)})
			continue
		}
		if reloadAt.IsZero() {
			run := mergeAnalyze(arr, begin.Add(mergeSettle), end)
			run.FirstDelayed = first >= mergeWindowMS*time.Millisecond/2
			out = append(out, map[string]mergeDoc{"run": run})
			continue
		}
		before := mergeAnalyze(arr, begin.Add(mergeSettle), reloadAt)
		before.FirstDelayed = first >= mergeWindowMS*time.Millisecond/2
		out = append(out, map[string]mergeDoc{
			"before": before,
			"after":  mergeAnalyze(arr, reloadAt.Add(mergeReloadSkip), end),
		})
	}
	return out, nil
}

// mergeCheckFrames 逐帧核对推流原文和尾包，再让 ffprobe 解码，检查视频和音频的帧顺序。
// 允许超长：逐包核对原始时间戳和载荷后，直接用同一份数据解码并核对每一帧。
func mergeCheckFrames(t *testing.T, arr []mergeArrival, events []mergeEvent) error {
	t.Helper()
	var data, want bytes.Buffer
	if err := flv.WriteFileHeader(&data, true, true); err != nil {
		return err
	}
	if len(arr) != len(events) {
		return fmt.Errorf("收到 %d 包，预期 %d", len(arr), len(events))
	}
	// 即时模式越过缓存上限后只剩非关键视频帧，ffprobe 只能解出音频。
	withoutKey := events[2].stamp != 0
	for i, a := range arr {
		if i >= 2 {
			e := events[i]
			if a.typ != e.typ || a.stamp != e.stamp || !bytes.Equal(a.payload, e.payload) {
				return fmt.Errorf("第 %d 包 类型和时间戳 %d/%d，期望 %d/%d，载荷一致=%t", i, a.typ, a.stamp, e.typ, e.stamp, bytes.Equal(a.payload, e.payload))
			}
			kind := "video"
			if e.typ == rtmp.TypeAudio {
				kind = "audio"
			}
			if !withoutKey || e.typ == rtmp.TypeAudio {
				want.WriteString(fmt.Sprintf("%s,%d\n", kind, e.stamp))
			}
		}
		if err := flv.WriteTag(&data, &rtmp.Packet{Type: a.typ, Timestamp: a.stamp, Payload: a.payload}); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), mergeDeadline)
	defer cancel()
	level := "error"
	if withoutKey {
		level = "quiet"
	}
	cmd := exec.CommandContext(ctx, "ffprobe", "-v", level, "-show_frames", "-show_entries", "frame=media_type,pts", "-of", "csv=p=0", "-i", "pipe:0")
	cmd.Stdin = &data
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("ffprobe: %w %s", err, out)
	}
	if strings.ReplaceAll(string(out), "\r\n", "\n") != want.String() {
		return fmt.Errorf("解码不一致，期望 %d 帧，得到 %s", len(events)-2, out)
	}
	return nil
}

// TestRTMPMergeWrite 对照 general.mergeWriteMS 对 RTMP 播放出包节奏的影响：关闭时逐包到达，
// 打开时按时间窗成批到达，运行中修改配置改变媒体缓存，但保留已有连接的套接字设置。
func TestRTMPMergeWrite(t *testing.T) {
	for _, spec := range []struct {
		name     string
		merge    string
		total    time.Duration
		reloadTo int
	}{
		{name: "zero", merge: "0", total: 4 * time.Second, reloadTo: -1},
		{name: "merge", merge: fmt.Sprint(mergeWindowMS), total: 4 * time.Second, reloadTo: -1},
		{name: "reload", merge: "0", total: 6 * time.Second, reloadTo: mergeWindowMS},
		{name: "reload_down", merge: fmt.Sprint(mergeWindowMS), total: 6 * time.Second, reloadTo: 0},
	} {
		t.Run(spec.name, func(t *testing.T) {
			c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Name: "TestRTMPMergeWrite_" + spec.name, Mutates: "推入 RTMP 流并拉流观察出包节奏", Start: harness.StartOptions{
				// 只有 Linux 有 MSG_MORE，反向切换必须用同一平台的内核行为比较。
				LinuxFFmpeg:   spec.name == "reload_down" && runtime.GOOS != "linux",
				ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("general", "mergeWriteMS", spec.merge), hlsOverlay("protocol", "continue_push_ms", "500")},
			}})
			c.Doc("viewers", func(srv harness.Server) (any, error) {
				return mergeObserve(t, srv, spec.total, spec.reloadTo)
			})
		})
	}
}

// TestMergeAnalyze 人为制造一次读端停顿和重复批次，保证单次积压不会改变判定，丢帧仍会被识别。
func TestMergeAnalyze(t *testing.T) {
	start := time.Unix(0, 0)
	arrivals := make([]mergeArrival, 0, 60)
	for i := 1; i <= cap(arrivals); i++ {
		elapsed := time.Duration(i) * mergeTick / 2
		typ := uint8(rtmp.TypeVideo)
		if i%2 == 1 {
			typ = rtmp.TypeAudio
		}
		arrivals = append(arrivals, mergeArrival{at: start.Add(max(elapsed, 400*time.Millisecond)), stamp: uint32(elapsed.Milliseconds()), typ: typ})
	}
	end := start.Add(2 * time.Second)
	if got := mergeAnalyze(arrivals, start, end); got.Batched || !got.Complete {
		t.Fatalf("逐包模式下单次停顿被误判为合并写：%+v", got)
	}
	for i := range arrivals {
		arrivals[i].at = start.Add(time.Duration(1+i/10) * 200 * time.Millisecond)
	}
	if got := mergeAnalyze(arrivals, start, end); !got.Batched || !got.Complete {
		t.Fatalf("重复的批量到达没有被识别：%+v", got)
	}
	arrivals[3].stamp = arrivals[1].stamp
	if mergeAnalyze(arrivals, start, end).Complete {
		t.Fatal("视频重复时间戳应判为不完整")
	}
}
