package conformance

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
)

// mergeVideoSamples 用推流端的原始报文核实每个 RTP 包，不允许载荷、时间戳和边界变化。
func mergeVideoSamples(samples []rtspwire.UDPSample, events []rtspMergeEvent) ([]rtspMergeArrival, error) {
	var out []rtspMergeArrival
	for _, v := range samples {
		seq := binary.BigEndian.Uint16(v.Data[2:])
		if int(seq) >= len(events) || !bytes.Equal(v.Data, rtspMergePacket(events[seq])) {
			return nil, fmt.Errorf("RTP 内容不符 %d %x", seq, v.Data)
		}
		if v.Elapsed < rtspMergeSettle {
			continue
		}
		if len(out) > 0 && out[len(out)-1].seq+1 != seq {
			return nil, fmt.Errorf("RTP 序号不连续 %d", seq)
		}
		out = append(out, rtspMergeArrival{at: time.Time{}.Add(v.Elapsed), seq: seq, video: true, stamp: binary.BigEndian.Uint32(v.Data[4:])})
	}
	if len(out) < 80 {
		return nil, fmt.Errorf("收包不足 %d", len(out))
	}
	return out, nil
}

// TestRTSPMergeUDP 用 UDP 区分 100ms 和 400ms 的窗口，以及所有低延迟组合。
func TestRTSPMergeUDP(t *testing.T) {
	for _, ms := range []string{"-1", "0", "100", "400"} {
		for _, low := range []string{"0", "1"} {
			t.Run(ms+"_"+low, func(t *testing.T) {
				t.Parallel()
				cfg := []harness.ConfigOverlay{hlsOverlay("general", "mergeWriteMS", ms), hlsOverlay("rtsp", "lowLatency", low)}
				c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "核对 UDP 视频的批次和发送间隔", Start: harness.StartOptions{ExtraOverlays: cfg}})
				c.Doc("UDP", func(srv harness.Server) (any, error) {
					return mergeNativeUDP(t, srv, false)
				})
			})
		}
	}
}

// TestRTSPMergeDemand 覆盖无输出和最后一路录像关闭后，原生视频何时切回逐包发送。
func TestRTSPMergeDemand(t *testing.T) {
	for _, name := range []string{"zero", "window", "record", "demand"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ms := "400"
			if name == "zero" {
				ms = "0"
			}
			cfg := []harness.ConfigOverlay{hlsOverlay("general", "mergeWriteMS", ms), hlsOverlay("general", "streamNoneReaderDelayMS", "5000")}
			for _, output := range []string{"hls", "hls_fmp4", "rtmp", "ts", "fmp4", "mp4"} {
				enabled := "0"
				if name == "demand" && output == "rtmp" {
					enabled = "1"
					cfg = append(cfg, hlsOverlay("protocol", "rtmp_demand", "1"))
				}
				cfg = append(cfg, hlsOverlay("protocol", "enable_"+output, enabled))
			}
			c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "关闭协议转换并推流，观察原生播放分组", Start: harness.StartOptions{ExtraOverlays: cfg}})
			c.Doc("UDP", func(srv harness.Server) (any, error) {
				return mergeNativeUDP(t, srv, name == "record")
			})
		})
	}
}

// mergeNativeUDP 在同一连接持续推流，停录后比较复用器的启用缓存失效前后。
func mergeNativeUDP(t *testing.T, srv harness.Server, record bool) (any, error) {
	ctx, cancel := context.WithTimeout(t.Context(), rtspMergeDeadline)
	defer cancel()
	read := harness.UDPViewer(t, srv)
	const total = 16 * time.Second
	_, _, done, err := rtspMergeStartPush(ctx, srv, total, false)
	if err != nil {
		return nil, err
	}
	if err := rtspMergeWaitOnline(ctx, srv); err != nil {
		return nil, err
	}
	observe := func() any {
		samples, err := read("/live/merge", 4*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		arr, err := mergeVideoSamples(samples, rtspMergeSchedule(total, false))
		if err != nil {
			t.Fatal(err)
		}
		return mergeTiming(t, arr)
	}
	if !record {
		return observe(), nil
	}
	var result []any
	for _, op := range []string{"startRecord", "stopRecord"} {
		r := shellAPI(t, srv, op, "type", "1", "vhost", "__defaultVhost__", "app", "live", "stream", "merge")
		if r["code"] != float64(0) || r["result"] != true {
			t.Fatalf("%s %v", op, r)
		}
		result = append(result, observe())
	}
	cancel()
	return result, <-done
}

// mergeTiming 每次观察约 160 个包。应用层窗口严格大于阈值才刷出，25fps 下对应 3 或 11 帧。
// 5ms 是相邻两个输入包最小间隔的一半，批间允许 10ms 抖动，仍远小于 40ms 的帧间隔。
func mergeTiming(t *testing.T, arr []rtspMergeArrival) any {
	var gaps []int
	var sizes []int
	var last time.Time
	for i, a := range arr {
		if i == 0 || a.at.Sub(arr[i-1].at) > rtspMergeBurstWindow {
			if i > 0 {
				gaps = append(gaps, int(a.at.Sub(last).Milliseconds()))
			}
			last = a.at
			sizes = append(sizes, 0)
		}
		sizes[len(sizes)-1]++
	}
	if len(gaps) < 3 {
		t.Fatalf("批次不足 %v", sizes)
	}
	slices.Sort(gaps)
	slices.Sort(sizes)
	median := sizes[len(sizes)/2]
	gap := gaps[len(gaps)/2]
	t.Logf("UDP 包数 %d，每批中位数 %d，批间中位数 %dms", len(arr), median, gap)
	if median == 1 {
		if gap < 5 || gap > 35 {
			t.Fatalf("逐包间隔 %dms", gap)
		}
	} else if want := median / 2 * 40; gap < want-10 || gap > want+10 {
		t.Fatalf("批间隔 %dms 应为 %dms，批量 %v", gap, want, sizes)
	}
	return median
}
