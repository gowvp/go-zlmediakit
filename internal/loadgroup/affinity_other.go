//go:build !linux

package loadgroup

// setAffinity 在非 Linux 平台什么也不做，返回 false，和官方版这些平台不绑核一致。
func setAffinity(int, int) bool { return false }
