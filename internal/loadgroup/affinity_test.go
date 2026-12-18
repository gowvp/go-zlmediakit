package loadgroup

import (
	"runtime"
	"testing"
)

// TestBindCPU_outOfRange 覆盖：cpu 编号大于等于逻辑 CPU 数时返回 false，任何平台都一样。
func TestBindCPU_outOfRange(t *testing.T) {
	for _, cpu := range []int{runtime.NumCPU(), runtime.NumCPU() + 1, 1 << 20} {
		if BindCPU(cpu) {
			t.Fatalf("BindCPU(%d) 应当失败", cpu)
		}
	}
}

// TestBindCPU_neverPanics 覆盖：合法编号和 -1（全部 CPU）都能安全调用；Linux 上成功与否取决于容器权限，所以只要求不 panic，
// 非 Linux 平台必须返回 false。绑定放在单独的 goroutine 里并让它带着线程锁退出，Go 会销毁这个被绑过的线程，不影响其他测试。
func TestBindCPU_neverPanics(t *testing.T) {
	type result struct {
		cpu int
		ok  bool
	}
	out := make(chan result, 3)
	go func() {
		runtime.LockOSThread() // 故意不解锁：退出时线程随之销毁
		for _, cpu := range []int{0, runtime.NumCPU() - 1, -1} {
			out <- result{cpu, BindCPU(cpu)}
		}
	}()
	for range 3 {
		if r := <-out; runtime.GOOS != "linux" && r.ok {
			t.Fatalf("非 Linux 平台 BindCPU(%d) 应当返回 false", r.cpu)
		}
	}
}
