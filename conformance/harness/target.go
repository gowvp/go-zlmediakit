package harness

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
)

// maxParallelGoServers 限制新增并行组的资源开销，每台服务还要单独启动工作线程。
const maxParallelGoServers = 4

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

// ParallelGo 只供每组独占服务、配置和端口的测试调用，必须在分配资源前让出执行权。
// 沿用 go test 的调度器，避免增加一套并发队列或改变其他测试的并行度。
func ParallelGo(t *testing.T) {
	t.Helper()
	limit, err := strconv.Atoi(flag.Lookup("test.parallel").Value.String())
	if err != nil {
		t.Fatal(err)
	}
	if parallelGoAllowed(limit) {
		t.Parallel()
	}
}

// parallelGoAllowed 在串行复现、过高的默认并行度和非本地目标下保留原顺序。
// 配置错误交给原来的启动逻辑报告，不能因为禁止并行就跳过用例。
func parallelGoAllowed(limit int) bool {
	target, err := TargetFromEnv()
	return err == nil && target == TargetGo && os.Getenv("ZLM_RECORD") != "1" &&
		limit > 1 && limit <= maxParallelGoServers
}
