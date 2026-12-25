package rtmpmedia

import (
	"sync/atomic"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// psReplayOrigin 模拟真实PS来源的独立历史资格，允许在来源异常后永久禁止旧GOP回放。
type psReplayOrigin struct {
	fakeOrigin
	allowed  atomic.Bool
	retained atomic.Bool
}

// SupportsPSColdReplay 声明来源是已验证PS链路，而不是TS或其它RTP。
func (o *psReplayOrigin) SupportsPSColdReplay() bool { return true }

// EnablePSColdHistory 记录真实源获准维护历史。
func (o *psReplayOrigin) EnablePSColdHistory() { o.retained.Store(true) }

// CanReplayPSHistory 读取当前已经确认完整的原始历史资格。
func (o *psReplayOrigin) CanReplayPSHistory() bool { return o.allowed.Load() }

// TestGBColdReplayEligibility GB按需只回放可信历史，既有实时订阅不受异常后禁止历史的影响。
func TestGBColdReplayEligibility(t *testing.T) {
	reg, m := newColdReplaySource(t)
	defer m.Close()
	o := &psReplayOrigin{fakeOrigin: fakeOrigin{typ: media.OriginRTPPush}}
	o.allowed.Store(true)
	m.SetOrigin(o)
	for _, dts := range []uint64{0, 1000} {
		feedColdFrame(t, m, dts, true)
		feedColdFrame(t, m, dts+40, false)
		feedColdFrame(t, m, dts+80, false)
	}
	s := reg.lookup(streamKey(testInfo("cold-replay")))
	if s == nil || s.bridgeParent != m || !o.retained.Load() {
		t.Fatal("可信PS未接入按需历史")
	}
	active := subscribeColdRTMP(t, s)
	checkReplayIDR(t, active, 1000)
	o.allowed.Store(false)
	feedColdFrame(t, m, 1120, false)
	checkReplayLive(t, active, 1080)
	active.Close()
	feedColdFrame(t, m, 2000, true)
	feedColdFrame(t, m, 2040, false)
	feedColdFrame(t, m, 2080, false)
	cold := subscribeColdRTMP(t, s)
	defer cold.Close()
	if cold.ReplayLen() != 0 {
		t.Fatal("已发生异常的PS不允许旧历史回放")
	}
}

// TestRTPUnknownColdReplay 保留未知RTP来源的原按需处理路径，不因同一来源类型自动开启历史。
func TestRTPUnknownColdReplay(t *testing.T) {
	reg, m := newColdReplaySource(t)
	defer m.Close()
	m.SetOrigin(fakeOrigin{typ: media.OriginRTPPush})
	feedColdFrame(t, m, 0, true)
	feedColdFrame(t, m, 40, false)
	feedColdFrame(t, m, 80, false)
	s := reg.lookup(streamKey(testInfo("cold-replay")))
	if s == nil || s.bridgeParent != nil {
		t.Fatal("未经验证的RTP来源不得启用冷历史")
	}
}
