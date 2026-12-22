package conformance

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
)

const (
	// mergeStallTotal 是大码率推流的时长：发送队列写满要几秒，再加 mergeStallKeepAlive 秒的发送超时，
	// 慢观众才会被回收，所以要留出两者之和以上的余量。
	mergeStallTotal = 16 * time.Second
	// mergeStallKeepAlive 是 rtsp.keepAliveSecond；官方版用它作为发送超时（Socket 的发送缓冲超过这个时长没写出去就断开）。
	mergeStallKeepAlive = "4"
	// mergeStallPackets、mergeStallPayload 决定每帧的包数和包大小：每帧 24 个 1200 字节的包，
	// 25 帧每秒约 720KB/s，16 秒共约 11MB，远大于接收缓冲加发送缓冲，一定会让发送队列写满。
	mergeStallPackets = 24
	mergeStallPayload = 1200
	// mergeStallRcvBuf 是慢观众的接收缓冲，故意设得很小。
	mergeStallRcvBuf = 4096
	// mergeStallPoll 是观察观众数变化的轮询间隔。
	mergeStallPoll = 250 * time.Millisecond
)

// mergeStallSchedule 生成大码率推流的时间表：关键帧沿用标准的 SPS、PPS、IDR 三个小包，
// 其余帧每帧推 mergeStallPackets 个大包，同一时间戳、最后一个包带 marker。
func mergeStallSchedule(total time.Duration) []rtspMergeEvent {
	var events []rtspMergeEvent
	var seq uint16
	add := func(at time.Duration, stamp uint32, payload []byte, marker bool) {
		events = append(events, rtspMergeEvent{at: at, video: true, seq: seq, stamp: stamp, payload: payload, marker: marker})
		seq++
	}
	big := make([]byte, mergeStallPayload)
	big[0] = 0x41
	for k := 0; time.Duration(k)*rtspMergeTick < total; k++ {
		at := time.Duration(k) * rtspMergeTick
		stamp := uint32(k) * uint32(rtspMergeTick/time.Millisecond) * 90
		if k%rtspMergeGOP == 0 {
			add(at, stamp, w.H264SPS(), false)
			add(at, stamp, w.H264PPS(), false)
			add(at, stamp, w.H264IDR(), true)
			continue
		}
		for i := range mergeStallPackets {
			add(at, stamp, big, i == mergeStallPackets-1)
		}
	}
	return events
}

// mergeStallWatch 每隔 mergeStallPoll 查一次观众数，直到截止时刻；返回慢观众被回收的时刻（没被回收为零值）。
func mergeStallWatch(t *testing.T, srv harness.Server, until time.Time) time.Time {
	t.Helper()
	for time.Now().Before(until) {
		if mergeClientsReaders(t, srv) == float64(mergeClientsHealthy) {
			return time.Now()
		}
		<-time.After(mergeStallPoll)
	}
	return time.Time{}
}

// mergeStallRun 推大码率流，让正常观众和一个小接收缓冲的慢观众同时播放，观察到推流结束。
func mergeStallRun(t *testing.T, srv harness.Server) (any, error) {
	ctx, cancel := context.WithTimeout(t.Context(), mergeStallTotal+rtspMergeDeadline)
	defer cancel()
	pusher, _, done, err := rtspMergeStartEvents(ctx, srv, mergeStallSchedule(mergeStallTotal), false)
	if err != nil {
		return nil, err
	}
	if err := rtspMergeWaitOnline(ctx, srv); err != nil {
		return nil, err
	}
	begin := time.Now()
	healthy := make([]*rtspMergeViewer, mergeClientsHealthy)
	for i := range healthy {
		if healthy[i], err = rtspMergePlay(ctx, srv); err != nil {
			return nil, err
		}
	}
	closeSlow, err := mergeStallJoin(srv, mergeStallRcvBuf)
	if err != nil {
		return nil, err
	}
	defer closeSlow()
	shellWaitFor(t, "四个观众都已登记", func() bool { return mergeClientsReaders(t, srv) == float64(mergeClientsHealthy+1) })
	end := begin.Add(mergeStallTotal - 2*rtspMergeTick)
	evicted := mergeStallWatch(t, srv, end)
	if evicted.IsZero() {
		t.Log("慢观众直到推流结束都没有被回收")
	} else {
		t.Logf("慢观众在拉流后 %v 被回收", evicted.Sub(begin).Round(100*time.Millisecond))
	}
	<-time.After(time.Until(end))
	cancel()
	if err := <-done; err != nil {
		return nil, err
	}
	return mergeStallResult(pusher, healthy, begin, end, !evicted.IsZero()), srv.Alive()
}

// mergeStallResult 汇总结论：正常观众不受慢观众影响，慢观众是否在推流期间被服务端回收。
func mergeStallResult(pusher *rtspMergePusher, healthy []*rtspMergeViewer, begin, end time.Time, evicted bool) map[string]any {
	complete := []bool{}
	for _, v := range healthy {
		complete = append(complete, rtspMergeAnalyze(pusher, v.snapshot(), begin.Add(rtspMergeSettle), end).Complete)
	}
	return map[string]any{"healthy_complete": complete, "slow_evicted": evicted, "bytes_pushed_over_buffers": fmt.Sprint(mergeStallBytes() > 8<<20)}
}

// mergeStallBytes 返回整个时间表里推给服务端的负载字节数，证明堆积量远超两端内核缓冲。
func mergeStallBytes() int {
	total := 0
	for _, ev := range mergeStallSchedule(mergeStallTotal) {
		total += len(ev.payload) + 12
	}
	return total
}

// TestRTSPMergeStall 覆盖背压：一个慢观众的接收缓冲被顶满、服务端到它的发送队列写满之后，
// 其余正常观众的序号仍然连续、不被拖慢，服务进程保持存活，并记录慢观众是否被服务端回收。
func TestRTSPMergeStall(t *testing.T) {
	cfg := []harness.ConfigOverlay{hlsOverlay("general", "mergeWriteMS", "100"), hlsOverlay("rtsp", "keepAliveSecond", mergeStallKeepAlive)}
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "慢观众背压", Start: harness.StartOptions{ExtraOverlays: cfg}})
	c.Doc("背压", func(srv harness.Server) (any, error) {
		return mergeStallRun(t, srv)
	})
}
