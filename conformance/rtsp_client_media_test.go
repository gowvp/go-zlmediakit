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
	"github.com/gowvp/go-zlmediakit/internal/rtsp"
)

// rtspSamples 以固定帧率重复真实样本，让刚接入的客户端也有配置和关键帧可读。
type rtspSamples struct {
	clientFrames
	n      uint32
	ticker *time.Ticker
	stamps map[uint8]uint32
}

// ReadPacket 每轮交替发送视频和音频，使用递增时间戳区分持续播放与重复首帧。
func (f *rtspSamples) ReadPacket(ctx context.Context) (uint8, uint32, []byte, error) {
	if f.sent < 2 {
		return f.clientFrames.ReadPacket(ctx)
	}
	f.n++
	if f.n%2 == 0 {
		return rtmp.TypeAudio, 20 * f.n, w.AACFrame(), nil
	}
	select {
	case <-ctx.Done():
		return 0, 0, nil, ctx.Err()
	case <-f.ticker.C:
		return rtmp.TypeVideo, 20 * (f.n + 1), w.H264Key(), nil
	}
}

// WritePacket 配置和媒体逐字节核对，每条轨道至少接收两个时间递增的样本。
func (f *rtspSamples) WritePacket(typ uint8, stamp uint32, p []byte) error {
	switch {
	case typ == rtmp.TypeVideo && bytes.Equal(p, w.H264Config()):
		f.seen["avcC"] = true
	case typ == rtmp.TypeAudio && bytes.Equal(p, w.AACConfig()):
		f.seen["asc"] = true
	case typ == rtmp.TypeVideo && bytes.Equal(p, w.H264Key()), typ == rtmp.TypeAudio && bytes.Equal(p, w.AACFrame()):
		if last, ok := f.stamps[typ]; ok && stamp > last {
			f.seen[fmt.Sprint(typ)] = true
		}
		f.stamps[typ] = stamp
	default:
		return fmt.Errorf("包内容不一致 typ=%d stamp=%d 数据=%x", typ, stamp, p)
	}
	if len(f.seen) == 5 {
		f.cancel()
	}
	return nil
}

// TestRTSPClientInterop 通过真实 RTSP 服务转发双轨媒体，停止两端时同步验证取消结果。
func TestRTSPClientInterop(t *testing.T) {
	srv := harness.StartServer(t, harness.StartOptions{})
	raw := "rtsp://" + harness.ServerAddr(srv, srv.Ports().RTSP) + "/live/round29"
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	source := &rtspSamples{ticker: time.NewTicker(40 * time.Millisecond)}
	defer source.ticker.Stop()
	sink := &rtspSamples{clientFrames: clientFrames{seen: map[string]bool{}, cancel: cancel}, stamps: map[uint8]uint32{}}
	done := make(chan error, 1)
	go func() { done <- rtsp.NewPusher(raw).Run(ctx, source) }()
	if ok, tracks := waitMediaInfoTracks(srv, "round29"); !ok || len(tracks) != 2 {
		cancel()
		t.Fatalf("双轨未登记 %v，推流结果 %v", tracks, <-done)
	}
	pullErr := rtsp.NewPuller(raw).Run(ctx, sink)
	cancel()
	pushErr := <-done
	t.Logf("收到 %v，时间戳 %v，拉流 %v，推流 %v", sink.seen, sink.stamps, pullErr, pushErr)
	if len(sink.seen) != 5 || !errors.Is(pullErr, context.Canceled) || !errors.Is(pushErr, context.Canceled) {
		t.Fatal("双轨回环未完成")
	}
}

// relayPackets 在客户端之间原样传递统一接口的媒体包，读写任一端退出都会解除阻塞。
type relayPackets struct {
	ctx     context.Context
	packets chan *rtmp.Packet
}

// SetMetaData 只用序列头识别编解码参数，模拟没有额外元数据的摄像头。
func (r *relayPackets) SetMetaData(any) error { return nil }

// MetaData 下游直接使用两条轨道的配置包，不依赖带外元数据。
func (r *relayPackets) MetaData() (any, bool) { return nil, false }

// WritePacket 保持配置与媒体的先后顺序，让推流端按实际包内容建轨。
func (r *relayPackets) WritePacket(typ uint8, stamp uint32, data []byte) error {
	select {
	case <-r.ctx.Done():
		return r.ctx.Err()
	case r.packets <- rtmp.NewForwardedPacket(typ, data, stamp):
		return nil
	}
}

// Close 在拉流结束时通知推流端立即退出。
func (r *relayPackets) Close() error { close(r.packets); return nil }

// ReadPacket 同时处理上游断开和下游被取消，避免跨用例遗留读取协程。
func (r *relayPackets) ReadPacket(ctx context.Context) (uint8, uint32, []byte, error) {
	select {
	case <-ctx.Done():
		return 0, 0, nil, ctx.Err()
	case p, ok := <-r.packets:
		if !ok {
			return 0, 0, nil, errors.New("拉流已关闭")
		}
		return p.Type, p.Timestamp, p.Payload, nil
	}
}

// TestRTSPClientRelay 由 FFmpeg 提供真实分片视频，再由 ffprobe 独立解码代理送出的两条轨道。
func TestRTSPClientRelay(t *testing.T) {
	harness.RequireFFmpeg(t)
	srv := harness.StartServer(t, harness.StartOptions{})
	raw := "rtsp://" + harness.ServerAddr(srv, srv.Ports().RTSP) + "/live/"
	src, err := harness.PushRTSP(t.Context(), raw+"cam29", harness.StreamSpec{Video: "h264", Audio: "aac", FPS: 25}, "tcp")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := src.Stop(); err != nil {
			t.Errorf("停止摄像头 %v", err)
		}
	}()
	if ok, tracks := waitMediaInfoTracks(srv, "cam29"); !ok || len(tracks) != 2 {
		t.Fatalf("摄像头未登记 %s", src.Logs())
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	relay := &relayPackets{ctx: ctx, packets: make(chan *rtmp.Packet)}
	pull, push := make(chan error, 1), make(chan error, 1)
	go func() { pull <- rtsp.NewPuller(raw+"cam29").Run(ctx, relay) }()
	go func() { push <- rtsp.NewPusher(raw+"out29").Run(ctx, relay) }()
	defer func() {
		cancel()
		a, b := <-pull, <-push
		if !errors.Is(a, context.Canceled) || !errors.Is(b, context.Canceled) {
			t.Errorf("拉流 %v，推流 %v", a, b)
		}
	}()
	if ok, tracks := waitMediaInfoTracks(srv, "out29"); !ok || len(tracks) != 2 {
		t.Fatalf("输出流未登记 %v", tracks)
	}
	probeLive(t, raw+"out29", "tcp")
}
