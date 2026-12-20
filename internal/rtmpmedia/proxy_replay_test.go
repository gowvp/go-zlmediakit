package rtmpmedia

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/ring"
)

// TestProxyReplayDirect 直代理必须注销，转换输出保留。收到配置包后断线不能唤醒代理，也不能清掉旧观众。
// 允许超长：用一份连续的发布权验证两次重试，确保恢复前后对照的是同一条转换输出。
func TestProxyReplayDirect(t *testing.T) {
	reg, mr := newMediaRegistry(ConfigFrom(config.New().Snapshot()))
	tuple := media.MediaTuple{Vhost: testVhost, App: "live", Stream: "direct"}
	opt := media.ProtocolOption{EnableRTMP: true, EnableRTSP: true, EnableAudio: true, MaxTrack: 2}
	p, err := reg.PublishProxy(tuple, "rtmp://example.test/live/camera", opt, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Stop(0)
	if p.DetachProxy(media.SchemaRTMP) {
		t.Fatal("首包之前不能保留空发布权")
	}
	feed(t, p)
	native := p.stream.proxyRing
	converted := mr.Find(media.SchemaRTSP, testVhost, "live", "direct")
	if converted == nil || native == nil {
		t.Fatal("两种输出未登记")
	}
	sub := native.Subscribe(ring.SubOptions{})
	defer sub.Close()
	if !p.DetachProxy(media.SchemaRTMP) || sub.Err() == nil || mr.Find(media.SchemaRTMP, testVhost, "live", "direct") != nil {
		t.Fatal("直代理未注销")
	}
	if mr.Find(media.SchemaRTSP, testVhost, "live", "direct") != converted {
		t.Fatal("错误注销转换输出")
	}
	if err := p.WriteProxyPacket(testPackets()[0]); err != nil {
		t.Fatal(err)
	}
	if p.Source() != nil || !p.DetachProxy(media.SchemaRTMP) {
		t.Fatal("配置包不应触发接入成功或释放输出")
	}
	if err := p.SetMetaData(wireMeta()); err != nil {
		t.Fatal(err)
	}
	for _, pkt := range testPackets() {
		if err := p.WriteProxyPacket(pkt); err != nil {
			t.Fatal(err)
		}
	}
	if p.Source() == nil || native == p.stream.proxyRing || mr.Find(media.SchemaRTSP, testVhost, "live", "direct") != converted {
		t.Fatal("直代理没有重建或转换输出被替换")
	}
}

// TestProxyReplayTracks 仅帧率变化时沿用原轨道，采样率和轨道变化必须使旧配置失效。
func TestProxyReplayTracks(t *testing.T) {
	reg, mr := newMediaRegistry(ConfigFrom(config.New().Snapshot()))
	tuple := media.MediaTuple{Vhost: testVhost, App: "live", Stream: "tracks"}
	p, err := reg.PublishProxy(tuple, "rtsp://example.test/live/camera", media.ProtocolOption{EnableRTMP: true, EnableAudio: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Stop(0)
	feed(t, p)
	if mr.Find(media.SchemaRTMP, testVhost, "live", "tracks") == nil {
		t.Fatal("原轨道没有登记")
	}
	meta := wireMeta()
	meta["framerate"] = 15.0
	r := &proxyReplay{meta: meta, configs: testPackets()[:2]}
	if !p.stream.compatibleProxy(r) {
		t.Fatal("只有帧率变化不应丢弃轨道")
	}
	meta["audiosamplerate"] = 48000.0
	if p.stream.compatibleProxy(r) {
		t.Fatal("采样率变化不能复用旧轨道")
	}
	meta["audiosamplerate"] = 44100.0
	delete(meta, "audiocodecid")
	if p.stream.compatibleProxy(r) {
		t.Fatal("少一条轨道不能复用旧配置")
	}
}
