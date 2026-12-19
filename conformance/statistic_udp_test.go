package conformance

import (
	"encoding/json"
	"testing"
)

// validUDPCount 校验原始类型，补充金样路径规则只检查标量文字、无法识别数字字符串的边界。
func validUDPCount(body []byte) bool {
	var v struct{ Data struct{ UdpServer *uint64 } }
	return json.Unmarshal(body, &v) == nil && v.Data.UdpServer != nil
}

// TestStatisticUDPServerRule 确保缺失、空值和非整数都无法被数字形状规则掩盖。
func TestStatisticUDPServerRule(t *testing.T) {
	for _, bad := range []string{`{}`, `{"UdpServer" : null}`, `{"UdpServer" : "13"}`, `{"UdpServer" : -1}`, `{"UdpServer" : 1.5}`} {
		if validUDPCount([]byte(`{"data":` + bad + `}`)) {
			t.Fatalf("接受了非法计数 %s", bad)
		}
	}
	if !validUDPCount([]byte(`{"data":{"UdpServer":13}}`)) {
		t.Fatal("应接受非负整数")
	}
}
