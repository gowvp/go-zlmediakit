package loadgroup

import (
	"syscall"
	"unsafe"
)

// bitsPerWord 是 CPU 位图里一个字的位数。
const bitsPerWord = 64

// setAffinity 用 sched_setaffinity 给当前线程设置 CPU 位图：cpu 大于等于 0 只置第 cpu 位，否则置前 n 位。
// 直接用标准库的 syscall，不为这一个调用引入 golang.org/x/sys。
func setAffinity(cpu, n int) bool {
	mask := make([]uint64, (n+bitsPerWord-1)/bitsPerWord)
	if cpu >= 0 {
		mask[cpu/bitsPerWord] |= 1 << (cpu % bitsPerWord)
	} else {
		for i := range n {
			mask[i/bitsPerWord] |= 1 << (i % bitsPerWord)
		}
	}
	_, _, errno := syscall.RawSyscall(syscall.SYS_SCHED_SETAFFINITY, 0, uintptr(len(mask)*8), uintptr(unsafe.Pointer(&mask[0])))
	return errno == 0
}
