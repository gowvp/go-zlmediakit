package conformance

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

const (
	// snapLiveDuration 是自引用来源用例里推流的时长，比所有请求加起来都长。
	snapLiveDuration = 2 * time.Minute
	// snapLiveWidth、snapLiveHeight、snapLiveFPS 是推流画面的参数。
	snapLiveWidth  = 640
	snapLiveHeight = 360
	snapLiveFPS    = 25
	// snapNoStreamTimeout 是「流不存在」用例的 timeout_sec：ffmpeg 连上后拿不到流会自己失败，不需要等满。
	snapNoStreamTimeout = "8"
)

// TestAPI_getSnap_rtmpSource 服务自己当来源：往 RTMP 端口推一路流，getSnap 的 url 写成这个服务自己的 RTMP 地址，
// ffmpeg 从服务拉到画面后截图；流不存在时 ffmpeg 失败，回默认截图。
func TestAPI_getSnap_rtmpSource(t *testing.T) {
	snapSelfSource(t, "TestAPI_getSnap_rtmpSource", "rtmp")
}

// TestAPI_getSnap_rtspSource 服务自己当来源：往 RTSP 端口推一路流，getSnap 的 url 写成这个服务自己的 RTSP 地址；
// 流不存在时回默认截图。
func TestAPI_getSnap_rtspSource(t *testing.T) {
	snapSelfSource(t, "TestAPI_getSnap_rtspSource", "rtsp")
}

// snapSelfSource 对 schema（rtmp 或 rtsp）这一种协议做自引用来源用例：推流、等轨道就绪、从服务自己的地址截图、再截一个不存在的流。
func snapSelfSource(t *testing.T, name, schema string) {
	t.Helper()
	r := newSnapRig(t, name)
	srv := r.c.Server()
	ctx, cancel := context.WithTimeout(context.Background(), snapLiveDuration)
	defer cancel()
	spec := harness.StreamSpec{Video: "h264", Audio: "aac", Duration: snapLiveDuration,
		Width: snapLiveWidth, Height: snapLiveHeight, FPS: snapLiveFPS}
	port := srv.Ports().RTMP
	push := harness.PushRTMP
	if schema == "rtsp" {
		port = srv.Ports().RTSP
		push = func(ctx context.Context, url string, spec harness.StreamSpec) (*harness.Pusher, error) {
			return harness.PushRTSP(ctx, url, spec, "tcp")
		}
	}
	base := fmt.Sprintf("%s://127.0.0.1:%d/live/", schema, port)
	pusher, err := push(ctx, base+"snap", spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := pusher.Stop(); err != nil {
			t.Logf("停止推流进程: %v", err)
		}
	})
	if schema == "rtsp" {
		// RTSP 截图只依赖原始 RTSP 源，等待转换出的 RTMP 流会误报超时。
		if found, tracks := waitMediaInfoTracks(srv, "snap"); !found || len(tracks) != 2 {
			t.Fatalf("RTSP 推流没有登记双轨，tracks=%v，日志 %s", tracks, pusher.Logs())
		}
	} else {
		waitTracksReady(t, srv, "snap")
	}
	r.label("live", base+"snap")
	r.label("missing", base+"nostream")
	r.observe("从服务自己的流截图", snapCall{url: base + "snap"})
	r.observe("流不存在回默认截图", snapCall{url: base + "nostream", timeout: snapNoStreamTimeout})
	r.observeTree("目录", snapRemoteRoot)
}
