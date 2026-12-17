package harness

import (
	"fmt"
	"os"
	"strings"
)

// Target 表示当前对照测试要面向的官方版或 Go 版。
type Target int

const (
	// TargetGo 是默认目标：构建并启动本仓库 MediaServer。
	TargetGo Target = iota
	// TargetOracle 通过 Docker 启动官方 C++ MediaServer。
	TargetOracle
)

// TargetFromEnv 解析 ZLM_TARGET，非法取值直接报错以便尽早发现 CI 配置笔误。
func TargetFromEnv() (Target, error) {
	raw := strings.TrimSpace(os.Getenv("ZLM_TARGET"))
	if raw == "" || raw == "go" {
		return TargetGo, nil
	}
	if raw == "oracle" {
		return TargetOracle, nil
	}
	return TargetGo, fmt.Errorf("未知的 ZLM_TARGET=%q（允许 go 或 oracle）", raw)
}

// RecordingEnabled 判断是否为金样录制模式；录制仅允许 oracle 目标。
func RecordingEnabled(target Target) (bool, error) {
	if os.Getenv("ZLM_RECORD") != "1" {
		return false, nil
	}
	if target != TargetOracle {
		return false, fmt.Errorf("ZLM_RECORD=1 只能与 ZLM_TARGET=oracle 一起使用")
	}
	return true, nil
}

// RequireDocker 表示 ZLM_REQUIRE_DOCKER=1 时 Docker 不可用应视为失败而非跳过。
func RequireDocker() bool {
	return os.Getenv("ZLM_REQUIRE_DOCKER") == "1"
}
