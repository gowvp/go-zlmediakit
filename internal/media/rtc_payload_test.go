package media

import (
	"bytes"
	"sync"
	"sync/atomic"
	"testing"
)

// TestRTCPayloadMemoConcurrent 并发回放同一个已发布NAL，只构建一份共享负载；不同MTU、STAP-A和替换数据均不复用。
// 允许超长：并发唯一构建及三种回退条件一起验证。
func TestRTCPayloadMemoConcurrent(t *testing.T) {
	ref := newFrameRef(Frame{Codec: CodecH264, Data: []byte{0x65, 1, 2}})
	var built atomic.Int32
	var wg sync.WaitGroup
	for range 64 {
		wg.Go(func() {
			f := ref.Value()
			f.PTS = 999 // 会话自己的时间信息不影响纯载荷
			parts, ok := f.SharedRTCPayloads(1400, true, func() [][]byte {
				built.Add(1)
				return [][]byte{{1, 2, 3}}
			})
			if !ok || len(parts) != 1 || !bytes.Equal(parts[0], []byte{1, 2, 3}) {
				t.Error("memo mismatch")
			}
		})
	}
	wg.Wait()
	if built.Load() != 1 {
		t.Fatalf("memo built %d times", built.Load())
	}
	noBuild := func() [][]byte { t.Error("mismatched or cached variant must not build"); return nil }
	for _, variant := range []struct {
		mtu   int
		stapA bool
	}{{1000, true}, {1400, false}} {
		if p, ok := ref.Value().SharedRTCPayloads(variant.mtu, variant.stapA, noBuild); ok || p != nil {
			t.Fatal("wrong variant hit")
		}
	}
	altered := ref.Value()
	altered.Data = bytes.Clone(altered.Data)
	if p, ok := altered.SharedRTCPayloads(1400, true, noBuild); ok || p != nil {
		t.Fatal("wrong NAL hit")
	}
	plain := Frame{Codec: CodecH264, Data: []byte{1}}
	if p, ok := plain.SharedRTCPayloads(1400, true, noBuild); ok || p != nil {
		t.Fatal("unpublished NAL hit")
	}
}
