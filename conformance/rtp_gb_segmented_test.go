package conformance

import (
	"context"
	"sync"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// TestRTP_GBSegmentedHEVC 用真实 PS H265/AAC 推流，让裸TCP、TLS和FLV消费者共享缓存并同时解码。
func TestRTP_GBSegmentedHEVC(t *testing.T) {
	harness.RequireFFmpeg(t)
	srv := harness.StartServer(t, harness.StartOptions{EnableRTMPS: true})
	res := shellAPI(t, srv, "openRtpServer", "stream_id", gbPlayStream, "port", "0", "tcp_mode", "1")
	port, ok := res["port"].(float64)
	if !ok || port == 0 {
		t.Fatalf("打开国标TCP端口失败 %v", res)
	}
	stop := gbPush(t, "tcp", int(port), gbPSPacketsCodec(t, "h265"))
	defer stop()
	ctx, cancel := context.WithTimeout(t.Context(), gbPlayWait)
	defer cancel()
	var readers sync.WaitGroup
	for name, url := range gbPlaybackURLs(srv) {
		if name != "rtmp" && name != "rtmps" && name != "http-flv" && name != "ws-flv" {
			continue
		}
		readers.Go(func() {
			out, err := gbProbe(ctx, name, url)
			if err != nil {
				t.Errorf("%s H265/AAC解码失败 %v", name, err)
				return
			}
			gbCheckFramesCodec(t, name, out, "hevc")
		})
	}
	readers.Wait()
}
