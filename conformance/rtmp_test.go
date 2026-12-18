package conformance

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios"
)

// TestRTMP_handshake 的用例说明见 scenarios 包里 rtmp_handshake.go；官方版录制，Go 版比对同一份金样。
func TestRTMP_handshake(t *testing.T) {
	harness.PendingGo(t, "ZLM-45", "MediaServer 启动 RTMP 服务（接入 internal/rtmp）后删除本行")
	scenarios.RunRTMP(t, "TestRTMP_handshake")
}

// TestRTMP_chunk 的用例说明见 scenarios 包里 rtmp_chunk.go：块头各种格式、块流 ID 长度、扩展时间戳、块大小变化与畸形块。
func TestRTMP_chunk(t *testing.T) {
	harness.PendingGo(t, "ZLM-45", "MediaServer 启动 RTMP 服务（接入 internal/rtmp）后删除本行")
	scenarios.RunRTMP(t, "TestRTMP_chunk")
}

// TestRTMP_control 的用例说明见 scenarios 包里 rtmp_control.go：协议控制消息、用户控制事件、确认窗口与聚合消息。
func TestRTMP_control(t *testing.T) {
	harness.PendingGo(t, "ZLM-45", "MediaServer 启动 RTMP 服务（接入 internal/rtmp）后删除本行")
	scenarios.RunRTMP(t, "TestRTMP_control")
}

// TestRTMP_amf 的用例说明见 scenarios 包里 rtmp_amf.go：AMF 值的解码边界、嵌套深度、命令参数、数据消息与 AMF3。
func TestRTMP_amf(t *testing.T) {
	harness.PendingGo(t, "ZLM-45", "MediaServer 启动 RTMP 服务（接入 internal/rtmp）后删除本行")
	scenarios.RunRTMP(t, "TestRTMP_amf")
}

// TestRTMP_session 的用例说明见 scenarios 包里 rtmp_command.go 与 rtmp_stream.go：命令流程、流名写法、
// 推流与播放配合、重复推流、断线续推。
func TestRTMP_session(t *testing.T) {
	harness.PendingGo(t, "ZLM-45", "MediaServer 启动 RTMP 服务（接入 internal/rtmp）后删除本行")
	scenarios.RunRTMP(t, "TestRTMP_session")
}

// TestRTMP_auth 的用例说明见 scenarios 包里 rtmp_auth.go：推流、播放鉴权 Hook 放行、拒绝、超时与各种非法应答。
func TestRTMP_auth(t *testing.T) {
	harness.PendingGo(t, "ZLM-45", "MediaServer 启动 RTMP 服务（接入 internal/rtmp）后删除本行")
	scenarios.RunRTMP(t, "TestRTMP_auth")
}

// TestRTMP_timeout 的用例说明见 scenarios 包里 rtmp_timeout.go：握手超时、保活超时与断线续推。
func TestRTMP_timeout(t *testing.T) {
	harness.PendingGo(t, "ZLM-45", "MediaServer 启动 RTMP 服务（接入 internal/rtmp）后删除本行")
	scenarios.RunRTMP(t, "TestRTMP_timeout")
}

// TestRTMP_concurrent 的用例说明见 scenarios 包里 rtmp_concurrent.go：大量连接同时握手、推流、播放。
func TestRTMP_concurrent(t *testing.T) {
	harness.PendingGo(t, "ZLM-45", "MediaServer 启动 RTMP 服务（接入 internal/rtmp）后删除本行")
	scenarios.RunRTMP(t, "TestRTMP_concurrent")
}
