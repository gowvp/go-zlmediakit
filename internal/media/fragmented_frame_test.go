package media

import (
	"bytes"
	"sync"
	"testing"
)

// TestFragmentedFrameLazyAndConcurrent 验证类型判断不物化、多个下游并发请求时只生成一份连续字节。
func TestFragmentedFrameLazyAndConcurrent(t *testing.T) {
	a := bytes.Repeat([]byte{0x80}, 1400)
	b := bytes.Repeat([]byte{0x32}, 1100)
	f := NewFragmentedNAL(CodecH264, 42, [2]byte{0x65}, 1, [][]byte{a, b}, 1+len(a)+len(b))
	if !f.IsKey() || !f.Decodable() || f.Size() != 5+len(a)+len(b) || f.fragmented.data != nil {
		t.Fatal("classification and size should not assemble payload")
	}
	want := append([]byte{0, 0, 0, 1, 0x65}, a...)
	want = append(want, b...)
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			if !bytes.Equal(f.AnnexBData(), want) || !bytes.Equal(f.Payload(), want[4:]) || !bytes.Equal(f.AppendAnnexB(nil), want) {
				t.Error("NAL bytes changed")
			}
		})
	}
	wg.Wait()
	if f.fragmented.parts != nil || f.fragmented.data == nil {
		t.Fatal("materialization should drop fragment references")
	}
	if f.withAnnexB().fragmented != nil {
		t.Fatal("canonical frame retained lazy state")
	}
}
