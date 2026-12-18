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
	// TargetAttach 不自启服务，只对 ZLM_ADDR 给出的已在运行的服务发请求，仍和金样比对。
	TargetAttach
	// TargetDual 不自启服务，把同一批请求发给官方版与 Go 版两个已在运行的服务，互相比对，不读金样。
	TargetDual
)

// String 返回环境变量 ZLM_TARGET 里使用的名字，日志和报错里看得懂。
func (t Target) String() string {
	switch t {
	case TargetGo:
		return "go"
	case TargetOracle:
		return "oracle"
	case TargetAttach:
		return "attach"
	case TargetDual:
		return "dual"
	}
	return fmt.Sprintf("Target(%d)", int(t))
}

// External 表示被测服务是已经在运行的外部服务，测试台不负责启动和关闭它。
func (t Target) External() bool { return t == TargetAttach || t == TargetDual }

// TargetFromEnv 解析 ZLM_TARGET（go、oracle、attach、dual），非法取值直接报错以便尽早发现 CI 配置笔误。
func TargetFromEnv() (Target, error) {
	raw := strings.TrimSpace(os.Getenv("ZLM_TARGET"))
	if raw == "" || raw == "go" {
		return TargetGo, nil
	}
	switch raw {
	case "oracle":
		return TargetOracle, nil
	case "attach":
		return TargetAttach, nil
	case "dual":
		return TargetDual, nil
	}
	return TargetGo, fmt.Errorf("未知的 ZLM_TARGET=%q（允许 go、oracle、attach 或 dual）", raw)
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
