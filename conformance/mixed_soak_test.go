//go:build zlmsoak

package conformance

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// TestMixedSample 验证缺失、停滞、倒退和轨道异常都不能算作真实播放。
func TestMixedSample(t *testing.T) {
	for _, bad := range []string{"", "0,1", "#dimensions 0: 320x180\n0,1", "#dimensions 0: 320x240\n0,1", "#dimensions 0: 320x240\n#sample_rate 1: 8000\n0,1\n1,1"} {
		p := &mixedPlayer{audio: true}
		if err := p.read(strings.NewReader(bad)); err == nil && p.frames().advanced(mixedCount{}, true) {
			t.Fatalf("异常轨道被计为正常 %q", bad)
		}
	}
	p := &mixedPlayer{audio: true}
	if err := p.read(strings.NewReader("#dimensions 0: 320x240\n#sample_rate 1: 44100\n0,1\n1,1\n0,2")); err != nil {
		t.Fatal(err)
	}
	got := p.frames()
	if got != (mixedCount{2, 1}) || got.advanced(got, true) || got.advanced(mixedCount{3, 0}, false) || got.advanced(mixedCount{1, 1}, true) || !got.advanced(mixedCount{}, true) {
		t.Fatalf("帧计数错误 %v", got)
	}
}

// TestMixedSoak 只把所有接收端都已解码的时间计入混压窗口，短测不能替代长稳和竞态验收。
// 允许超长：把创建、计时、录像和关流放在同一个生命周期内，保证所有验证使用同一台服务。
func TestMixedSoak(t *testing.T) {
	duration := map[string]time.Duration{"smoke": 20 * time.Second, "soak": 30 * time.Minute, "race": 10 * time.Minute}[os.Getenv("ZLM_MIXED")]
	if duration == 0 {
		t.Fatal("请显式指定 ZLM_MIXED=smoke、soak 或 race")
	}
	h := harness.StartHookServer(t)
	c := mixedSetup(t, h)
	srv := c.Server()
	mixedResources(t, srv, "idle")
	camera, pusher := proxyCamera(t, srv, "rtmp")
	players := mixedProxies(t, c, camera)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	players = append(players, mixedGB(t, ctx, c)...)
	players = append(players, mixedHLS(t, srv))
	rec := map[string]any{"vhost": "__defaultVhost__", "type": 1, "app": "live", "stream": owlLive}
	owlCheck(t, c, owlPost(t, "startRecord", rec))
	mixedObserve(t, srv, players, duration)
	owlCheck(t, c, owlPost(t, "stopRecord", rec))
	mixedRecording(t, srv, h, duration)
	stop()
	mixedClose(t, c, players)
	if err := pusher.Stop(); err != nil {
		t.Fatal(err)
	}
	mixedResources(t, srv, "released")
	if duration >= time.Minute {
		mixedDrain(t, srv)
	}
	c.Doc("实收轨道", func(harness.Server) (any, error) {
		tracks := map[string]string{}
		for _, p := range players {
			tracks[p.name] = fmt.Sprintf("320x240 audio44100=%t", p.audio)
		}
		return tracks, nil
	})
	owlCheck(t, c, owlPost(t, "restartServer", nil))
	owlWaitConfig(t, srv, false)
	if err := srv.Alive(); err == nil || !strings.Contains(err.Error(), "退出码 0") {
		t.Fatalf("退出异常 %v", err)
	}
	t.Log(srv.Alive())
}
