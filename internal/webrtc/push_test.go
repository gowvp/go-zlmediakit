package webrtc

import (
	"sync"
	"sync/atomic"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// TestPublishOwnership 模拟两个同时协商成功的同名会话，只有一个能创建输出，退出后允许重推。
func TestPublishOwnership(t *testing.T) {
	m := &Manager{}
	req := PublishRequest{Info: media.MediaInfo{MediaTuple: media.MediaTuple{App: "live", Stream: "race"}}, Registry: media.NewRegistry(func() media.RegistryConfig { return media.RegistryConfig{} })}
	var winners atomic.Int32
	var group sync.WaitGroup
	for range 2 {
		group.Go(func() {
			if m.claim(req) {
				winners.Add(1)
			}
		})
	}
	group.Wait()
	if got := winners.Load(); got != 1 {
		t.Fatal("同名流的写入者数量", got)
	}
	m.releasePush(req)
	if !m.claim(req) {
		t.Fatal("注销后没有释放写入权")
	}
	m.releasePush(req)
}
