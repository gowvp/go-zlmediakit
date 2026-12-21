package conformance

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

const (
	// 15 秒的单个 GOP 有 749 个媒体包，超过逐包容量，但远小于 512 个合并批次。
	longGOPDuration = 15 * time.Second
	// 两次入场分别在第 512 个媒体包之前和之后，时间戳由推流端控制。
	beforeLimit = 10 * time.Second
	afterLimit  = 12 * time.Second
)

// TestRTMPLongGOP 对照合并模式与即时模式，核实晚加入者是否还能从首个关键帧开始解码。
func TestRTMPLongGOP(t *testing.T) {
	for _, window := range []int{0, mergeWindowMS} {
		t.Run(fmt.Sprint(window), func(t *testing.T) {
			c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Name: fmt.Sprintf("TestRTMPLongGOP_%d", window), Mutates: "推入一个长 GOP，分时加入四名观众", Start: harness.StartOptions{
				ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("general", "mergeWriteMS", fmt.Sprint(window)), hlsOverlay("protocol", "continue_push_ms", "500")},
			}})
			c.Doc("viewers", func(srv harness.Server) (any, error) {
				return observeLongGOP(t, srv, window)
			})
		})
	}
}

// observeLongGOP 在指定媒体时间戳后等到配置帧再继续推流，避免把建连耗时误算成漏包。
// 允许超长：四个观众共用一条真实推流，按入场顺序检查连接结束和逐帧解码结果。
func observeLongGOP(t *testing.T, srv harness.Server, window int) (any, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), longGOPDuration+mergeDeadline)
	defer cancel()
	src := newMergeSource(t, longGOPDuration)
	url := "rtmp://" + harness.ServerAddr(srv, srv.Ports().RTMP) + "/live/" + mergeStream
	var sinks []*mergeSink
	var plays []<-chan error
	join := func() *mergeSink {
		s, done := mergePlay(ctx, url)
		sinks, plays = append(sinks, s), append(plays, done)
		return s
	}
	src.before = func(ev mergeEvent) error {
		// 关键帧发出后安排两名早到观众，所有订阅都由推流协程依次创建。
		if ev.at == mergeTick {
			for range mergeViewers {
				join()
			}
		}
		if ev.at != beforeLimit+mergeTick/2 && ev.at != afterLimit+mergeTick/2 {
			return nil
		}
		select {
		case <-join().configured:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if err := rtmp.NewPusher(url).Run(ctx, src); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("推流失败: %w", err)
	}
	if len(sinks) != mergeViewers+2 {
		return nil, fmt.Errorf("只加入 %d 人", len(sinks))
	}
	var out []map[string]int
	for i, done := range plays {
		if err := <-done; !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("观众 %d 断开: %w", i, err)
		}
		events := src.events
		if window == 0 && i == len(sinks)-1 {
			// 第 12 秒逐包缓存已清空，只能收到配置帧和 12020ms 开始的实时包。
			for j, e := range events {
				if e.at > afterLimit {
					events = append(events[:2:2], events[j:]...)
					break
				}
			}
		}
		doc, err := checkLongGOP(t, i, sinks[i].arrivals, events)
		if err != nil {
			return nil, err
		}
		out = append(out, doc)
	}
	return out, nil
}

// checkLongGOP 先逐帧验证 ffprobe 的输出，再保存包数与解码数，避免只对比总数漏掉错序或重复帧。
func checkLongGOP(t *testing.T, i int, arr []mergeArrival, events []mergeEvent) (map[string]int, error) {
	t.Helper()
	if len(arr) < 3 {
		return nil, fmt.Errorf("观众 %d 只收到 %d 包", i, len(arr))
	}
	t.Logf("观众 %d 收到 %d 包，首戳 %d，末戳 %d", i, len(arr), arr[2].stamp, arr[len(arr)-1].stamp)
	if err := mergeCheckFrames(t, arr, events); err != nil {
		return nil, fmt.Errorf("观众 %d: %w", i, err)
	}
	doc := map[string]int{"packets": len(arr), "first": int(arr[2].stamp), "audio": 0, "video": 0}
	for _, a := range arr[2:] {
		if a.typ == rtmp.TypeAudio {
			doc["audio"]++
		} else if arr[2].stamp == 0 {
			doc["video"]++
		}
	}
	t.Logf("观众 %d 实际解码视频 %d 帧，音频 %d 帧", i, doc["video"], doc["audio"])
	return doc, nil
}
