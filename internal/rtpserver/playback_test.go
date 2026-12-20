package rtpserver

import (
	"sync/atomic"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtmpmedia"
)

// TestGBOutputConflict 模拟两路推流同时使用同一个流名，确认失败方能退出且不会注销原来的 RTMP 源。
func TestGBOutputConflict(t *testing.T) {
	env := newTestEnv(t, &fakeHooks{}, nil)
	reg := rtmpmedia.NewServiceRegistry(func() rtmpmedia.Config {
		return rtmpmedia.ConfigFrom(env.Config.Snapshot())
	}, rtmpmedia.Services{Media: env.Registry})
	env.Outputs = map[media.OutputKind]media.OutputFactory{media.OutputRTMP: reg.RTCOutput}
	find := func() *media.Source { return env.Registry.Find(media.SchemaRTMP, media.DefaultVhost, "rtp", "live") }
	pkts := psPackets(t, 118, 30)
	first := newProcess(env, testTuple, TrackAll)
	defer first.Close()
	if err := feed(first, true, pkts); err != nil {
		t.Fatal(err)
	}
	eventually(t, "首路包环登记", func() bool { return find() != nil })
	src := find()
	if src.Attachment() == nil {
		t.Fatal("RTMP 缺少可播放的包环")
	}
	other := newProcess(env, testTuple, TrackAll)
	defer other.Close()
	var detached atomic.Bool
	other.SetOnDetach(func(error) { detached.Store(true) })
	if err := feed(other, true, pkts); err != nil {
		t.Fatal(err)
	}
	eventually(t, "同名流退出", detached.Load)
	other.Close()
	if find() != src {
		t.Fatal("冲突流清理时移除了首路包环")
	}
	first.Close()
	if find() != nil {
		t.Fatal("停流后包环没有注销")
	}
}
