package media

import (
	"testing"
	"unsafe"

	"github.com/gowvp/go-zlmediakit/internal/ring"
)

// TestFrameRefQueueCapacityAndOwnership 确保小引用队列保留原4096项容量、慢端和共享元数据语义。
func TestFrameRefQueueCapacityAndOwnership(t *testing.T) {
	r := ring.New[FrameRef](32, 1, nil)
	defer r.Close()
	a, b := r.Subscribe(ring.SubOptions{}), r.Subscribe(ring.SubOptions{})
	defer a.Close()
	defer b.Close()
	if cap(a.C()) != ring.DefaultQueueSize || cap(b.C()) != ring.DefaultQueueSize {
		t.Fatal("改变了队列容量")
	}
	f := Frame{Codec: CodecH264, DTS: 42, Data: []byte{0x65, 1, 2}}
	r.Write(FrameRef{frame: &f}, true)
	one, two := <-a.C(), <-b.C()
	if one.Data.frame != two.Data.frame {
		t.Fatal("每个订阅者重复分配帧")
	}
	x := one.Data.Value()
	x.DTS = 99
	x.Data = nil
	y := two.Data.Value()
	if y.DTS != 42 || len(y.Data) != 3 || y.Data[0] != 0x65 {
		t.Fatal("本地元数据修改污染其他读者")
	}
	if unsafe.Sizeof(one) >= unsafe.Sizeof(ring.Item[Frame]{}) {
		t.Fatal("队列索引未缩小")
	}
}

// BenchmarkFrameQueueAllocation 比较相同4096项订阅队列的实际分配量，不缩容量。
func BenchmarkFrameQueueAllocation(b *testing.B) {
	b.Run("value", func(b *testing.B) {
		r := ring.New[Frame](32, 1, nil)
		defer r.Close()
		b.ReportAllocs()
		for b.Loop() {
			r.Subscribe(ring.SubOptions{}).Close()
		}
	})
	b.Run("ref", func(b *testing.B) {
		r := ring.New[FrameRef](32, 1, nil)
		defer r.Close()
		b.ReportAllocs()
		for b.Loop() {
			r.Subscribe(ring.SubOptions{}).Close()
		}
	})
}
