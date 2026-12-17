package harness

import (
	"os"
	"time"
)

// 对照测试台使用的固定阈值与镜像标识；集中定义便于金样说明与启动参数保持一致。
const (
	// ConformanceSecret 是注入 config.ini 的 api.secret，避开上游默认 UUID（启动时会被随机改写）。
	ConformanceSecret = "OYQhY34ja0RP5aN9vYycZZ7RjZpXvk3H"

	// ConformanceMediaServerID 写入 general.mediaServerId，便于在 Hook 负载里识别测试实例。
	ConformanceMediaServerID = "conformance-test"

	// ConformanceThreadCount 是 MediaServer -t 固定线程数，getThreadsLoad 项数与此一致。
	ConformanceThreadCount = 4

	// PortRangeStart 是端口块半开区间 [PortRangeStart, PortRangeEnd) 的下界，避开系统临时端口段。
	PortRangeStart = 20000

	// PortRangeEnd 是端口块半开区间的上界；整块区间低于 Linux 32768、macOS/Windows 49152 起的临时端口段。
	PortRangeEnd = 32000

	// PortBlockSize 是单个测试实例占用的连续端口跨度（布局与历史一致）。
	PortBlockSize = 112

	// portBlockCount 是可分配的端口块个数，偏移在该范围内环形复用。
	portBlockCount = (PortRangeEnd - PortRangeStart) / PortBlockSize

	// PortReserveMaxTries 是单次 ReservePorts 最多尝试的块数，避免无限循环。
	PortReserveMaxTries = 30

	// PortLockStaleAfter 超过该时长的 allocator.lock 视为遗留锁，可被新进程删除。
	PortLockStaleAfter = 5 * time.Minute

	// PortLockWaitTimeout 是等待 allocator.lock 的最长时间。
	PortLockWaitTimeout = 3 * time.Minute

	// RtpProxyPortSpan 与 config 注释一致：rtp_proxy.port_range 至少 36 个端口。
	RtpProxyPortSpan = 36

	// RTCPortSpan 是 rtc.port_range 需要连续占用的 UDP 端口数量（与上游默认范围宽度一致）。
	RTCPortSpan = 36

	// ServerReadyTimeout 是等待 getApiList 成功的最长时间。
	ServerReadyTimeout = 90 * time.Second

	// GoServerCloseWait 是 Close 在 Kill 后等待子进程退出的最长时间。
	GoServerCloseWait = 5 * time.Second

	// StaleContainerMaxAge 是带 conformance 标签的残留容器超过该时长即可被自动清理。
	StaleContainerMaxAge = time.Hour

	// DockerLabelKey 是打在测试容器上的标签键，用于异常退出后的清扫。
	DockerLabelKey = "go-zlm-conformance"

	// DockerLabelValue 标记由对照测试台创建的容器。
	DockerLabelValue = "1"

	// DockerLabelCreated 记录容器创建时刻（Unix 秒），供过期清扫解析。
	DockerLabelCreated = "go-zlm-conformance-created"

	// GoldenSpecVersion 是金样 JSON 文件顶层的 spec_version 字段取值（v2 为当前格式）。
	GoldenSpecVersion = 2
)

// oracleImageARM 是多架构索引镜像（本机 arm64 常用）。
const oracleImageARM = "zlmediakit/zlmediakit@sha256:40559c9d9c6c46407dab6dca40f5a7bd17a125e3a59e2eef9b991e64a45f47fb"

// oracleImageAMD64 是 linux/amd64 单架构变体摘要（与多架构索引的 amd64 层一致）。
const oracleImageAMD64 = "zlmediakit/zlmediakit@sha256:cc867b9458a4aec8e2d33ea0cbea74bdfc5ed68b96edf9d502fdd5fc6c902828"

// OracleImage 根据 ZLM_ORACLE_PLATFORM 返回当前要拉取的官方镜像引用。
func OracleImage() string {
	if OraclePlatform() == "linux/amd64" {
		return oracleImageAMD64
	}
	return oracleImageARM
}

// OraclePlatform 读取 ZLM_ORACLE_PLATFORM；未设置时固定 linux/amd64，金样在该平台录制。
func OraclePlatform() string {
	if v := os.Getenv("ZLM_ORACLE_PLATFORM"); v != "" {
		return v
	}
	return "linux/amd64"
}
