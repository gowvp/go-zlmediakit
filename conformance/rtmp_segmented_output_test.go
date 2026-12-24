package conformance

import (
	"sync"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// TestRTSPSegmentedRTMPOutputs 同一RTSP源的RTMP裸TCP、RTMPS及FLV四种传输必须同时正常解码。
// 连续化消费者不会使共享分段消费者收到错误内容。
func TestRTSPSegmentedRTMPOutputs(t *testing.T) {
	harness.RequireFFmpeg(t)
	srv := harness.StartServer(t, harness.StartOptions{EnableRTMPS: true})
	stop := cameraPush(t, srv, "flv41", false)
	defer stop()
	waitTracksReady(t, srv, "flv41")
	var readers sync.WaitGroup
	for _, url := range []string{
		"rtmp://" + harness.ServerAddr(srv, srv.Ports().RTMP) + "/live/flv41",
		"rtmps://" + harness.ServerAddr(srv, srv.Ports().Shell) + "/live/flv41",
	} {
		readers.Go(func() { cameraDecode(t, url) })
	}
	for _, scheme := range []string{"http", "https", "ws", "wss"} {
		readers.Go(func() {
			sample, err := liveSample(t.Context(), srv, scheme, "flv", flvClip)
			if err != nil {
				t.Errorf("%s 派生FLV拉流失败：%v", scheme, err)
				return
			}
			if _, err = flvProbe(t, sample); err != nil {
				t.Errorf("%s 派生FLV解码失败：%v", scheme, err)
			}
		})
	}
	readers.Wait()
}
