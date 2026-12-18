//go:build windows

package app

// daemonize 在 Windows 上不支持守护模式（-d 选项在 Windows 上不存在，和官方版一致），
// 这里只为让代码在各平台都能编译：当前进程直接当工作进程。
func daemonize([]string) (child, first bool, code int) {
	return true, false, 0
}

// killParent 在 Windows 上没有守护进程，什么也不做。
func killParent() {}
