package conformance

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
)

const (
	// rtspMergeTick 是视频帧间隔；每帧由两个 RTP 包组成，间隔 rtspMergeGap，这样即时发送时包之间有明显间隔。
	rtspMergeTick = 40 * time.Millisecond
	rtspMergeGap  = 10 * time.Millisecond
	// rtspMergeAudioTick 是音频包间隔，音频和视频各自按时间戳分组，互不影响。
	rtspMergeAudioTick = 20 * time.Millisecond
	// rtspMergeGOP 是每隔多少帧推一个关键帧（SPS、PPS、IDR 三个包）。
	rtspMergeGOP = 25
	// rtspMergeSettle 是拉流开始后忽略的时长，避开 GOP 缓存回放造成的初始突发。
	rtspMergeSettle = 800 * time.Millisecond
	// rtspMergeBurstWindow 是判断「同时到达」的时间窗，同一次发送的包相隔远小于它，即时发送的包相隔 rtspMergeGap。
	rtspMergeBurstWindow = 5 * time.Millisecond
	// rtspMergeHeld 是中位延迟达到多少就认为包被缓冲留住了；即时发送时延迟只有几毫秒，按帧合并时约一帧。
	rtspMergeHeld = 15 * time.Millisecond
	// rtspMergeWindowMS 是用例里打开的合并写窗口，远大于推流间隔，才能看出整批到达。
	rtspMergeWindowMS = 400
	// rtspMergeReloadAfter 是拉流开始后修改配置的时刻，rtspMergeReloadSkip 是修改后忽略的过渡时长。
	rtspMergeReloadAfter = 2 * time.Second
	rtspMergeReloadSkip  = 1200 * time.Millisecond
	// rtspMergeDeadline 留出服务启动、推流与拉流握手的时间。
	rtspMergeDeadline = 30 * time.Second
	// rtspMergeViewers 用两个观众证明合并写对每个观众都完整、互不影响。
	rtspMergeViewers = 2
	// rtspMergeStream 是推流流名；每个子用例各有一台服务，不会重名。
	rtspMergeStream = "merge"
	// rtspMergeVideoCh、rtspMergeAudioCh 是推流端使用的交织通道。
	rtspMergeVideoCh = 0
	rtspMergeAudioCh = 2
	// rtspMergeBatchMin、rtspMergeWideMin 是把到达突发的包数归成 batch、wide 的下限。
	rtspMergeBatchMin = 5
	// TCP 的 100ms 窗口与低延迟都可能被 200ms 内核计时器压成 11～14 包。
	// 400ms 窗口每 11 帧发约 22 包，取两者中点 18。窗口的精确区别另用 UDP 逐批验证。
	rtspMergeWideMin = 18
)

// rtspMergeEvent 是推流端按时间表发送的一个 RTP 包。
type rtspMergeEvent struct {
	at      time.Duration
	video   bool
	seq     uint16
	stamp   uint32
	payload []byte
	marker  bool
}

// rtspMergeSchedule 生成 total 时长的推流时间表：视频每帧两个包（关键帧是 SPS、PPS、IDR 三个包），audio 为真时再加每 20 ms 一个 PCMA 包。
func rtspMergeSchedule(total time.Duration, audio bool) []rtspMergeEvent {
	var events []rtspMergeEvent
	var vseq, aseq uint16
	addVideo := func(at time.Duration, stamp uint32, nal []byte, marker bool) {
		events = append(events, rtspMergeEvent{at: at, video: true, seq: vseq, stamp: stamp, payload: nal, marker: marker})
		vseq++
	}
	for k := 0; time.Duration(k)*rtspMergeTick < total; k++ {
		at := time.Duration(k) * rtspMergeTick
		stamp := uint32(k) * uint32(rtspMergeTick/time.Millisecond) * 90
		if k%rtspMergeGOP == 0 {
			addVideo(at, stamp, w.H264SPS(), false)
			addVideo(at+rtspMergeGap, stamp, w.H264PPS(), false)
			addVideo(at+2*rtspMergeGap, stamp, w.H264IDR(), true)
			continue
		}
		addVideo(at, stamp, w.H264P(), false)
		addVideo(at+rtspMergeGap, stamp, w.H264P(), true)
	}
	for j := 0; audio && time.Duration(j)*rtspMergeAudioTick < total; j++ {
		events = append(events, rtspMergeEvent{at: 5*time.Millisecond + time.Duration(j)*rtspMergeAudioTick, seq: aseq, stamp: uint32(j) * 160, payload: make([]byte, 160), marker: j == 0})
		aseq++
	}
	slices.SortStableFunc(events, func(a, b rtspMergeEvent) int { return int(a.at - b.at) })
	return events
}

// rtspMergePacket 按事件拼出一个 RTP 包（负载类型 96 是 H264，8 是 PCMA）。
func rtspMergePacket(ev rtspMergeEvent) []byte {
	pt := byte(8)
	if ev.video {
		pt = 96
	}
	if ev.marker {
		pt |= 0x80
	}
	head := make([]byte, 12, 12+len(ev.payload))
	head[0], head[1] = 0x80, pt
	binary.BigEndian.PutUint16(head[2:], ev.seq)
	binary.BigEndian.PutUint32(head[4:], ev.stamp)
	binary.BigEndian.PutUint32(head[8:], 0x1234abcd)
	return append(head, ev.payload...)
}

// rtspMergeSDP 声明一路 H264 视频，audio 为真时再声明一路 PCMA 音频，视频带真实的 SPS、PPS。
func rtspMergeSDP(audio bool) string {
	sprop := base64.StdEncoding.EncodeToString(w.H264SPS()) + "," + base64.StdEncoding.EncodeToString(w.H264PPS())
	sdp := "v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=merge\r\nc=IN IP4 0.0.0.0\r\nt=0 0\r\n" +
		"m=video 0 RTP/AVP 96\r\na=rtpmap:96 H264/90000\r\na=fmtp:96 packetization-mode=1;sprop-parameter-sets=" + sprop + "\r\na=control:trackID=0\r\n"
	if audio {
		sdp += "m=audio 0 RTP/AVP 8\r\na=rtpmap:8 PCMA/8000\r\na=control:trackID=1\r\n"
	}
	return sdp
}

// rtspMergePusher 记录视频包的实际发送时刻，供拉流端计算延迟。
type rtspMergePusher struct {
	pub  *rtspwire.Publisher
	mu   sync.Mutex
	sent map[uint16]time.Time
}

// rtspMergeStartPush 完成 ANNOUNCE、SETUP、RECORD，再按标准时间表在后台推流，返回推流起点和结束通知。
func rtspMergeStartPush(ctx context.Context, srv harness.Server, total time.Duration, audio bool) (*rtspMergePusher, time.Time, <-chan error, error) {
	return rtspMergeStartEvents(ctx, srv, rtspMergeSchedule(total, audio), audio)
}

// rtspMergeStartEvents 与 rtspMergeStartPush 相同，但推流的包由调用方给定的时间表决定，用于大码率等特殊场景。
func rtspMergeStartEvents(ctx context.Context, srv harness.Server, events []rtspMergeEvent, audio bool) (*rtspMergePusher, time.Time, <-chan error, error) {
	addr := harness.ServerAddr(srv, srv.Ports().RTSP)
	pub, err := rtspwire.NewPublisher(addr, "rtsp://"+addr+"/live/"+rtspMergeStream)
	if err != nil {
		return nil, time.Time{}, nil, err
	}
	sdp := rtspMergeSDP(audio)
	tracks := 1
	if audio {
		tracks = 2
	}
	if !pub.Announce(sdp) || pub.SetupAll(sdp) != tracks || !pub.Record() {
		_ = pub.Close() // 尽力清理：握手失败
		return nil, time.Time{}, nil, fmt.Errorf("推流握手失败 %+v", pub.Steps)
	}
	p := &rtspMergePusher{pub: pub, sent: map[uint16]time.Time{}}
	begin := time.Now()
	done := make(chan error, 1)
	go func() {
		defer pub.Close() // 尽力清理：推流结束关闭连接
		done <- p.run(ctx, begin, events)
	}()
	return p, begin, done, nil
}

// run 在每个事件的计划时刻发送，上下文结束时停止。
func (p *rtspMergePusher) run(ctx context.Context, begin time.Time, events []rtspMergeEvent) error {
	for _, ev := range events {
		select {
		case <-time.After(time.Until(begin.Add(ev.at))):
		case <-ctx.Done():
			return nil
		}
		ch := rtspMergeAudioCh
		if ev.video {
			ch = rtspMergeVideoCh
			p.mu.Lock()
			p.sent[ev.seq] = time.Now()
			p.mu.Unlock()
		}
		if err := p.pub.SendInterleaved(ch, rtspMergePacket(ev)); err != nil {
			return err
		}
	}
	<-ctx.Done()
	return nil
}

// sentAt 返回视频包的发送时刻。
func (p *rtspMergePusher) sentAt(seq uint16) (time.Time, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	t, ok := p.sent[seq]
	return t, ok
}

// rtspMergeArrival 是拉流端收到的一个媒体包。
type rtspMergeArrival struct {
	at    time.Time
	video bool
	seq   uint16
	stamp uint32
}

// rtspMergeViewer 是一个 TCP 观众，持续记录每个媒体包的到达时刻。
type rtspMergeViewer struct {
	mu       sync.Mutex
	arrivals []rtspMergeArrival
	// done 在观众的读循环结束（连接被关闭或上下文结束）时关闭。
	done chan struct{}
}

// snapshot 返回当前已收到的包副本。
func (v *rtspMergeViewer) snapshot() []rtspMergeArrival {
	v.mu.Lock()
	defer v.mu.Unlock()
	return append([]rtspMergeArrival(nil), v.arrivals...)
}

// rtspMergeControls 从 SDP 里取每个媒体段的 control，保持 SDP 里的顺序和 m 行的媒体类型。
func rtspMergeControls(sdp string) (video, audio string) {
	kind := ""
	for line := range strings.SplitSeq(sdp, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "m=video"):
			kind = "video"
		case strings.HasPrefix(line, "m=audio"):
			kind = "audio"
		case strings.HasPrefix(line, "a=control:") && kind != "":
			c := strings.TrimPrefix(line, "a=control:")
			if kind == "video" && video == "" {
				video = c
			} else if kind == "audio" && audio == "" {
				audio = c
			}
		}
	}
	return video, audio
}

// rtspMergeJoin 把相对的 control 接在 Content-Base 后面。
func rtspMergeJoin(base, control string) string {
	if strings.HasPrefix(control, "rtsp://") {
		return control
	}
	return strings.TrimSuffix(base, "/") + "/" + control
}

// rtspMergePlay 让一个观众用 TCP 交织方式拉流，之后在后台记录所有媒体包的到达时刻。
func rtspMergePlay(ctx context.Context, srv harness.Server) (*rtspMergeViewer, error) {
	addr := harness.ServerAddr(srv, srv.Ports().RTSP)
	player, err := rtspwire.NewPlayer(addr, "rtsp://"+addr+"/live/"+rtspMergeStream)
	if err != nil {
		return nil, err
	}
	sdp, base, err := player.Describe()
	if err != nil {
		_ = player.Close() // 尽力清理：握手失败
		return nil, err
	}
	vc, ac := rtspMergeControls(sdp)
	channels := map[int]bool{}
	for i, c := range []string{vc, ac} {
		if c == "" {
			continue
		}
		ch, err := player.Setup(rtspMergeJoin(base, c), 2*i)
		if err != nil {
			_ = player.Close() // 尽力清理：握手失败
			return nil, err
		}
		channels[ch] = i == 0
	}
	if err := player.Play(base); err != nil {
		_ = player.Close() // 尽力清理：握手失败
		return nil, err
	}
	v := &rtspMergeViewer{done: make(chan struct{})}
	go v.read(ctx, player, channels)
	return v, nil
}

// read 读到上下文结束或连接关闭为止；RTCP 通道（RTP 通道号加一）直接跳过。
func (v *rtspMergeViewer) read(ctx context.Context, player *rtspwire.Player, channels map[int]bool) {
	defer close(v.done)
	defer player.Close() // 尽力清理：观众结束
	for ctx.Err() == nil {
		f, err := player.ReadFrame(time.Second)
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			continue
		}
		if err != nil {
			return
		}
		video, ok := channels[f.Channel]
		if !ok || len(f.Data) < 12 {
			continue
		}
		v.mu.Lock()
		v.arrivals = append(v.arrivals, rtspMergeArrival{at: time.Now(), video: video, seq: binary.BigEndian.Uint16(f.Data[2:]), stamp: binary.BigEndian.Uint32(f.Data[4:])})
		v.mu.Unlock()
	}
}

// rtspMergeDoc 是写进金样的结论，不含任何毫秒数。
type rtspMergeDoc struct {
	// Burst 是分析区间内视频包同时到达数的中位数：single 逐包到达，group 同一帧的包一起到达，batch 多帧一起到达，wide 一整个合并窗口一起到达。
	Burst string `json:"burst"`
	// Held 表示视频包的中位延迟至少 rtspMergeHeld，即包被缓冲留住等下一组触发。
	Held bool `json:"held"`
	// Complete 表示分析区间内音视频的序号连续、时间戳不回退，没有丢包和重复。
	Complete bool `json:"complete"`
}

// rtspMergeAnalyze 只看到达时刻落在 [from, to) 的包。
func rtspMergeAnalyze(p *rtspMergePusher, arrivals []rtspMergeArrival, from, to time.Time) rtspMergeDoc {
	var seg []rtspMergeArrival
	for _, a := range arrivals {
		if !a.at.Before(from) && a.at.Before(to) {
			seg = append(seg, a)
		}
	}
	doc := rtspMergeDoc{Complete: len(seg) > 0}
	var delays []time.Duration
	var video []rtspMergeArrival
	last := map[bool]*rtspMergeArrival{}
	for i, a := range seg {
		if prev := last[a.video]; prev != nil && (a.seq != prev.seq+1 || a.stamp < prev.stamp) {
			doc.Complete = false
		}
		last[a.video] = &seg[i]
		if a.video {
			video = append(video, a)
			if sent, ok := p.sentAt(a.seq); ok {
				delays = append(delays, a.at.Sub(sent))
			}
		}
	}
	doc.Burst = rtspMergeBurst(video)
	slices.Sort(delays)
	doc.Held = len(delays) > 0 && delays[len(delays)/2] >= rtspMergeHeld
	return doc
}

// rtspMergeBurst 把相邻到达间隔不超过窗口的视频包算作一簇，取各簇包数的中位数来归类；
// 用中位数是为了不被偶发的网络抖动带来的个别大簇影响。
func rtspMergeBurst(video []rtspMergeArrival) string {
	var sizes []int
	for i, a := range video {
		if i > 0 && a.at.Sub(video[i-1].at) <= rtspMergeBurstWindow {
			sizes[len(sizes)-1]++
			continue
		}
		sizes = append(sizes, 1)
	}
	slices.Sort(sizes)
	median := 0
	if len(sizes) > 0 {
		median = sizes[len(sizes)/2]
	}
	switch {
	case median >= rtspMergeWideMin:
		return "wide"
	case median >= rtspMergeBatchMin:
		return "batch"
	case median >= 2:
		return "group"
	}
	return "single"
}

// rtspMergeSetConfig 在线修改配置项。
func rtspMergeSetConfig(srv harness.Server, kv map[string]string) error {
	q := url.Values{"secret": {srv.Secret()}}
	for k, v := range kv {
		q.Set(k, v)
	}
	resp, err := (&http.Client{Timeout: rtspMergeDeadline}).Get(srv.HTTPBaseURL() + "/index/api/setServerConfig?" + q.Encode())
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

// rtspMergeWaitOnline 轮询到 RTSP 流在线为止。
func rtspMergeWaitOnline(ctx context.Context, srv harness.Server) error {
	for ctx.Err() == nil {
		r, err := rtspMergeOnline(srv)
		if err == nil && r {
			return nil
		}
		select {
		case <-time.After(100 * time.Millisecond):
		case <-ctx.Done():
		}
	}
	return ctx.Err()
}

// rtspMergeOnline 查询流是否在线。
func rtspMergeOnline(srv harness.Server) (bool, error) {
	q := url.Values{"secret": {srv.Secret()}, "schema": {"rtsp"}, "vhost": {"__defaultVhost__"}, "app": {"live"}, "stream": {rtspMergeStream}}
	resp, err := (&http.Client{Timeout: rtspMergeDeadline}).Get(srv.HTTPBaseURL() + "/index/api/isMediaOnline?" + q.Encode())
	if err != nil {
		return false, err
	}
	defer resp.Body.Close() // 尽力清理：释放响应体
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return false, err
	}
	return strings.Contains(string(body), `"online" : true`), nil
}

// rtspMergeObserve 推流并让 rtspMergeViewers 个观众同时拉流，reload 非空时在拉流 rtspMergeReloadAfter 后改配置。
// 返回每个观众在配置改动前后两个区间的结论；不改配置时只有一个区间。
func rtspMergeObserve(t *testing.T, srv harness.Server, total time.Duration, audio bool, reload map[string]string) (any, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), total+rtspMergeDeadline)
	defer cancel()
	pusher, _, done, err := rtspMergeStartPush(ctx, srv, total, audio)
	if err != nil {
		return nil, err
	}
	if err := rtspMergeWaitOnline(ctx, srv); err != nil {
		return nil, fmt.Errorf("流没有上线 %w", err)
	}
	begin := time.Now()
	viewers := make([]*rtspMergeViewer, rtspMergeViewers)
	for i := range viewers {
		if viewers[i], err = rtspMergePlay(ctx, srv); err != nil {
			return nil, fmt.Errorf("拉流失败 %w", err)
		}
	}
	var reloadAt time.Time
	if reload != nil {
		<-time.After(rtspMergeReloadAfter)
		reloadAt = time.Now()
		if err := rtspMergeSetConfig(srv, reload); err != nil {
			return nil, err
		}
	}
	<-time.After(time.Until(begin.Add(total - 2*rtspMergeTick)))
	end := time.Now()
	cancel()
	if err := <-done; err != nil {
		return nil, fmt.Errorf("推流失败 %w", err)
	}
	return mergeResults(pusher, viewers, begin, reloadAt, end), nil
}

// mergeResults 按同一段推流时间比较两名观众，热切换时剔除配置传播和旧缓存刷出的过渡区间。
func mergeResults(pusher *rtspMergePusher, viewers []*rtspMergeViewer, begin, reloadAt, end time.Time) []map[string]rtspMergeDoc {
	var out []map[string]rtspMergeDoc
	for _, v := range viewers {
		arr := v.snapshot()
		if reloadAt.IsZero() {
			out = append(out, map[string]rtspMergeDoc{"run": rtspMergeAnalyze(pusher, arr, begin.Add(rtspMergeSettle), end)})
			continue
		}
		out = append(out, map[string]rtspMergeDoc{
			"before": rtspMergeAnalyze(pusher, arr, begin.Add(rtspMergeSettle), reloadAt),
			"after":  rtspMergeAnalyze(pusher, arr, reloadAt.Add(rtspMergeReloadSkip), end),
		})
	}
	return out
}

// TestRTSPMergeWrite 对照 general.mergeWriteMS 与 rtsp.lowLatency 对 RTSP 播放出包节奏的影响：
// 默认按同一时间戳成组发出、合并窗口内整批发出、rtsp.lowLatency 打开时逐包发出，运行中修改配置对已在播放的流立即生效。
func TestRTSPMergeWrite(t *testing.T) {
	for _, spec := range []struct {
		name   string
		merge  string
		low    string
		total  time.Duration
		audio  bool
		reload map[string]string
		// cork 表示用例开了合并写窗口，官方版在 Linux 上靠 MSG_MORE 让内核再合并一次，只有 Linux 上的 Go 版能和金样比对。
		cork bool
	}{
		{name: "zero", merge: "0", low: "0", total: 4 * time.Second},
		{name: "negative", merge: "-1", low: "0", total: 4 * time.Second},
		{name: "window", cork: true, merge: fmt.Sprint(rtspMergeWindowMS), low: "0", total: 4 * time.Second},
		{name: "window100", cork: true, merge: "100", low: "0", total: 4 * time.Second},
		{name: "lowLatency", merge: "0", low: "1", total: 4 * time.Second},
		{name: "lowLatencyWindow", cork: true, merge: fmt.Sprint(rtspMergeWindowMS), low: "1", total: 4 * time.Second},
		{name: "reload", cork: true, merge: "0", low: "0", total: 6 * time.Second, reload: map[string]string{"general.mergeWriteMS": fmt.Sprint(rtspMergeWindowMS)}},
		{name: "zeroAudio", merge: "0", low: "0", total: 4 * time.Second, audio: true},
		{name: "windowAudio", cork: true, merge: fmt.Sprint(rtspMergeWindowMS), low: "0", total: 4 * time.Second, audio: true},
		{name: "lowLatencyAudio", merge: "0", low: "1", total: 4 * time.Second, audio: true},
		{name: "reloadLowLatency", cork: true, merge: fmt.Sprint(rtspMergeWindowMS), low: "0", total: 6 * time.Second, reload: map[string]string{"rtsp.lowLatency": "1"}},
	} {
		t.Run(spec.name, func(t *testing.T) {
			t.Parallel()
			if target, err := harness.TargetFromEnv(); spec.cork && err == nil && target == harness.TargetGo && runtime.GOOS != "linux" {
				t.Skipf("金样在 Linux 官方镜像录制，窗口合并依赖 Linux 的 TCP_CORK；%s 上由 internal/rtspserver 的单元测试覆盖套接字选项", runtime.GOOS)
			}
			c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Name: "TestRTSPMergeWrite_" + spec.name, Mutates: "推入 RTSP 流并拉流观察出包节奏", Start: harness.StartOptions{
				ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("general", "mergeWriteMS", spec.merge), hlsOverlay("rtsp", "lowLatency", spec.low)},
			}})
			c.Doc("viewers", func(srv harness.Server) (any, error) {
				return rtspMergeObserve(t, srv, spec.total, spec.audio, spec.reload)
			})
		})
	}
}
