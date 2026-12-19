package conformance

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// clientFrames 用实测可解码的双轨样本，分别核对两种配置帧和两种媒体帧。
type clientFrames struct {
	sent   int
	ready  chan struct{}
	seen   map[string]bool
	cancel context.CancelFunc
}

// MetaData 随源发布宽高和编码，便于接收端确认拉到了本次推送的流。
func (f *clientFrames) MetaData() (any, bool) {
	return rtmp.Object{"width": 64, "height": 48, "videocodecid": 7, "audiocodecid": 10}, true
}

// ReadPacket 送完一组带关键帧的 GOP 后保持连接，让拉流端读缓存，无需固定等待。
func (f *clientFrames) ReadPacket(ctx context.Context) (uint8, uint32, []byte, error) {
	f.sent++
	switch f.sent {
	case 1:
		return rtmp.TypeVideo, 0, w.H264Config(), nil
	case 2:
		return rtmp.TypeAudio, 0, w.AACConfig(), nil
	case 3:
		return rtmp.TypeVideo, 0, w.H264Key(), nil
	case 4:
		return rtmp.TypeAudio, 20, w.AACFrame(), nil
	default:
		close(f.ready)
		<-ctx.Done()
		return 0, 0, nil, ctx.Err()
	}
}

// SetMetaData 只校验稳定字段，避免服务器版本等信息进入比对结果。
func (f *clientFrames) SetMetaData(v any) error {
	if a, ok := v.(rtmp.ECMAArray); ok {
		v = rtmp.Object(a)
	}
	obj, ok := v.(rtmp.Object)
	if !ok || obj["width"] != float64(64) || obj["height"] != float64(48) {
		return fmt.Errorf("媒体宽高错误 %v", v)
	}
	f.seen["metadata"] = true
	return nil
}

// WritePacket 逐字节核对真实返回的包，忽略网络延迟和服务端修正的起始时间。
func (f *clientFrames) WritePacket(typ uint8, _ uint32, p []byte) error {
	switch {
	case typ == rtmp.TypeVideo && bytes.Equal(p, w.H264Config()):
		f.seen["avcC"] = true
	case typ == rtmp.TypeAudio && bytes.Equal(p, w.AACConfig()):
		f.seen["asc"] = true
	case typ == rtmp.TypeVideo && bytes.Equal(p, w.H264Key()):
		f.seen["h264"] = true
	case typ == rtmp.TypeAudio && bytes.Equal(p, w.AACFrame()):
		f.seen["aac"] = true
	}
	if len(f.seen) == 5 {
		f.cancel()
	}
	return nil
}

// Close 满足接收端接口，测试帧保留到断言结束。
func (f *clientFrames) Close() error { return nil }

// checkClientMedia 通过完整推拉链路比对元数据和音视频，任一端提前断开都要报错。
func checkClientMedia(t *testing.T, url string) (any, error) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	f := &clientFrames{ready: make(chan struct{}), seen: make(map[string]bool), cancel: cancel}
	done := make(chan error, 1)
	go func() { done <- rtmp.NewPusher(url).Run(ctx, f) }()
	select {
	case err := <-done:
		return nil, fmt.Errorf("发布失败 %w", err)
	case <-f.ready:
	}
	pullErr := rtmp.NewPuller(url).Run(ctx, f)
	cancel()
	pushErr := <-done
	if len(f.seen) != 5 || !errors.Is(pullErr, context.Canceled) || !errors.Is(pushErr, context.Canceled) {
		return nil, fmt.Errorf("收到 %v，拉流 %v，推流 %v", f.seen, pullErr, pushErr)
	}
	t.Logf("媒体往返 %v", f.seen)
	return f.seen, nil
}

// TestRTMPClientInterop 让同一对客户端对官方版和 Go 版分别跑明文和 TLS，避免只验证协议夹具。
func TestRTMPClientInterop(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "推拉两路双轨媒体", Start: harness.StartOptions{EnableRTMPS: true}})
	for _, scheme := range []string{"rtmp", "rtmps"} {
		c.Doc(scheme, func(srv harness.Server) (any, error) {
			port := srv.Ports().RTMP
			if scheme == "rtmps" {
				port = srv.Ports().Shell
			}
			return checkClientMedia(t, scheme+"://"+harness.ServerAddr(srv, port)+"/live/client-"+scheme+"?token=a%2Bb")
		})
	}
}
