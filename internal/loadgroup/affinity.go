package loadgroup

import "runtime"

// BindCPU 把调用它的 goroutine 所在的系统线程绑到第 cpu 个 CPU 上（cpu 小于 0 表示绑到全部 CPU），
// 返回是否成功。它是 --affinity 的尽力而为实现：只有 Linux 有效，其他平台、cpu 超出范围、
// 系统调用失败时直接返回 false，不报错也不影响服务运行，和官方版其他平台不绑核的表现一致。
//
// 调用方要自己保证这个 goroutine 一直在同一个系统线程上（先 runtime.LockOSThread），否则绑定会随调度丢失。
func BindCPU(cpu int) bool {
	n := runtime.NumCPU()
	if cpu >= n {
		return false
	}
	return setAffinity(cpu, n)
}
