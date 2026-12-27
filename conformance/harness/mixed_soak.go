//go:build zlmsoak

package harness

import (
	"fmt"
	"strconv"
)

// MixedProcess 从实际启动句柄读取容器 ID 或进程 ID 和路径，避免并行测试按名称误选其他实例。
func MixedProcess(srv Server) (string, string) {
	switch s := srv.(type) {
	case *oracleServer:
		return s.cid, OracleImage()
	case *goServer:
		return strconv.Itoa(s.cmd.Process.Pid), s.cmd.Path
	default:
		panic(fmt.Sprintf("混压只允许隔离实例 %T", srv))
	}
}
