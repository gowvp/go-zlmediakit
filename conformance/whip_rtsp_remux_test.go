package conformance

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// TestWHIPRTSPRemuxDescribe 关闭 rtsp.directProxy 后，WHIP 推入的 H.264 加 Opus 流由复用器生成 RTSP 描述：
// 视频在前、负载类型 96 起、带 sprop-parameter-sets，音频只有 rtpmap。按需输出开和关各比一次，
// m= 行起的每一行都要和官方一致（直通时才使用应答里协商的负载类型 106、111）。
func TestWHIPRTSPRemuxDescribe(t *testing.T) {
	requireWHIPMuxer(t)
	for _, demand := range []string{"0", "1"} {
		t.Run("demand"+demand, func(t *testing.T) {
			start := harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{
				hlsOverlay("rtc", "externIP", "127.0.0.1"),
				hlsOverlay("rtsp", "directProxy", "0"),
				hlsOverlay("protocol", "rtsp_demand", demand),
			}}
			c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Name: "TestWHIPRTSPRemuxDescribe_demand" + demand, Mutates: "关闭直通后 WHIP 推流的 RTSP 描述", Start: start})
			c.Doc("媒体段", func(srv harness.Server) (any, error) {
				const name = "whip_remux"
				wait := whipRTSPPush(t, srv, name, true)
				whipRTSPOnline(t, srv, name, true)
				status, media := whipRTSPDescribe(t, srv, name)
				wait()
				whipRTSPOnline(t, srv, name, false)
				return map[string]any{"status": status, "media": media}, nil
			})
		})
	}
}

// TestWHIPRTSPPionRemux 关闭 rtsp.directProxy 后，用真实 Pion offer 按不同的轨道顺序推 WHIP：
// 描述由复用器按轨道加入的逆序生成（视频、音频的先后随 offer 顺序而变），负载类型和 trackID 依次排号，
// 同类型多段时的取舍也要和官方一致。每个场景同时做并发 DESCRIBE，必须逐行一致。
// 不含音频先发的 Pion 顺序（av）：官方在这种输入下音频是 trackID=0、PT 96，视频是 trackID=1、PT 97（三次录制一致），
// Go 版固定视频 0、音频 1，原因和官方的排号规则都没有查明，已在 docs/deviations.md 登记。
func TestWHIPRTSPPionRemux(t *testing.T) {
	for _, kinds := range []string{"va", "vaa"} {
		t.Run(kinds, func(t *testing.T) {
			start := harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{
				hlsOverlay("rtc", "externIP", "127.0.0.1"),
				hlsOverlay("general", "maxStreamWaitMS", "500"),
				hlsOverlay("rtsp", "directProxy", "0"),
			}}
			c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Name: "TestWHIPRTSPPionRemux_" + kinds, Mutates: "关闭直通后 Pion 推 WHIP 的 RTSP 描述", Start: start})
			c.Doc("DESCRIBE 结果", func(srv harness.Server) (any, error) {
				return whipPionRun(t, srv, "whip_pion_remux_"+kinds, kinds)
			})
		})
	}
}
