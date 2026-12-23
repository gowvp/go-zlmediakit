package conformance

import (
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	pion "github.com/pion/webrtc/v4"
)

// whipOrderLead 是先发的那条轨道比另一条早多久。远大于 Go 版区分先后用的 20 毫秒，也远小于等补轨的时限，
// 让「谁先到」在两端都没有歧义。它是输入的一部分，不是在等结果。
const whipOrderLead = 400 * time.Millisecond

// whipOrderCases 是 offer 里的轨道顺序和先发轨道的四种组合，名字形如「offer 顺序_先发的轨道」。
var whipOrderCases = []struct {
	name, kinds string
	first       int // 先发的轨道在 kinds 里的下标
}{{"va_video", "va", 0}, {"av_video", "av", 1}, {"av_audio", "av", 0}, {"va_audio", "va", 1}}

// whipOrderOverlay 关闭直通，让 RTSP 描述由复用器生成。
func whipOrderOverlay() harness.StartOptions {
	return harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{
		hlsOverlay("rtc", "externIP", "127.0.0.1"),
		hlsOverlay("general", "maxStreamWaitMS", "500"),
		hlsOverlay("rtsp", "directProxy", "0"),
	}}
}

// whipOrderRobustFrame 前 10 帧每帧重发 SPS/PPS 参数集，确保先发轨道在首包窗口内立即就绪，消除负载时序抖动。
func whipOrderRobustFrame(n uint32) [][]byte {
	if n < 10 || n%15 == 0 {
		return [][]byte{{0x67, 0x64, 0, 0x0c, 0xac, 0xd9, 0x41, 0x41, 0xfb, 1, 0x10, 0, 0, 3, 0, 0x10, 0, 0, 3, 1, 0xe0, 0xf1, 0x42, 0x99, 0x60}, {0x68, 0xeb, 0xe3, 0xcb, 0x22, 0xc0}, {0x65, 0x80, 0x80}}
	}
	return [][]byte{{0x41, 0x80, 0x80}}
}

// whipOrderRun 让一条轨道先发一段时间，再开始发另一条，等流上线后并发 DESCRIBE。
func whipOrderRun(t *testing.T, srv harness.Server, name, kinds string, first int) (any, error) {
	pc, tracks := whipPionPeer(t, kinds)
	whipPionConnect(t, srv, name, pc)
	one := func(i int) func() {
		return whipPionSend(t, kinds[i:i+1], []*pion.TrackLocalStaticRTP{tracks[i]}, whipOrderRobustFrame)
	}
	defer one(first)()
	time.Sleep(whipOrderLead) // 输入里两条轨道的先后间隔，不是等结果
	defer one(1 - first)()
	whipRTSPOnline(t, srv, name, true)
	same, media := whipPionDescribeAll(t, srv, name)
	return map[string]any{"describeConsistent": same, "media": media}, nil
}

// TestWHIPRTSPRemuxOrder 关闭 rtsp.directProxy 后，RTSP 描述里的负载类型和 trackID 按轨道就绪的先后编号：
// 先到的轨道拿 PT 96、trackID=0，和 offer 里媒体段的顺序无关；视频段始终排在音频段前面。
func TestWHIPRTSPRemuxOrder(t *testing.T) {
	for _, tc := range whipOrderCases {
		t.Run(tc.name, func(t *testing.T) {
			c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Name: "TestWHIPRTSPRemuxOrder_" + tc.name, Mutates: "关闭直通后按不同先后推 WHIP", Start: whipOrderOverlay()})
			c.Doc("DESCRIBE 结果", func(srv harness.Server) (any, error) {
				return whipOrderRun(t, srv, "whip_order_"+tc.name, tc.kinds, tc.first)
			})
		})
	}
}

// TestWHIPRTSPRemuxH265 关闭 rtsp.directProxy 后，WHIP 推入的 H.265 由复用器生成 RTSP 描述，
// 参数集和 fmtp 逐行与官方一致。
func TestWHIPRTSPRemuxH265(t *testing.T) {
	v := rtcCodecCase{"hevcremux", pion.MimeTypeH265, ""}
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Name: "TestWHIPRTSPRemuxH265", Mutates: "关闭直通后 WHIP 推 H.265", Start: whipOrderOverlay()})
	c.Doc("DESCRIBE 结果", func(srv harness.Server) (any, error) {
		stop := v.publish(t, srv)
		defer stop()
		whipRTSPOnline(t, srv, v.name, true)
		same, media := whipPionDescribeAll(t, srv, v.name)
		return map[string]any{"describeConsistent": same, "media": media}, nil
	})
}
