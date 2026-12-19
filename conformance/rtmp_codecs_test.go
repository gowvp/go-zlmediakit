package conformance

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/scenarios"
)

// TestRTMP_codecsDirect 通过真实推拉检查四种扩展编码直通时保留推流包的表现。
func TestRTMP_codecsDirect(t *testing.T) {
	scenarios.RunRTMP(t, t.Name())
}

// TestRTMP_codecs 通过真实推拉检查四种扩展编码增强模式重新封装的表现。
func TestRTMP_codecs(t *testing.T) {
	scenarios.RunRTMP(t, t.Name())
}

// TestRTMP_codecsLegacy 通过真实推拉检查四种扩展编码传统模式重新封装的表现。
func TestRTMP_codecsLegacy(t *testing.T) {
	scenarios.RunRTMP(t, t.Name())
}

// TestRTMP_codecsEdge 通过真实推拉检查四种扩展编码畸形包和缺配置时的恢复或断连的表现。
func TestRTMP_codecsEdge(t *testing.T) {
	scenarios.RunRTMP(t, t.Name())
}
