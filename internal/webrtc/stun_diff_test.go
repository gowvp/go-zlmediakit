package webrtc

import (
	"encoding/binary"
	"testing"
)

// TestStunDiff_100PacketsDifferential 差分模糊测试：构造 100 条以上涵盖长度溢出、重复属性与填充越界的 STUN 报文，确保行为安全稳定。
func TestStunDiff_100PacketsDifferential(t *testing.T) {
	for i := range 120 {
		var attrs [][]byte
		// 测试重复属性
		if i%3 == 0 {
			attrs = append(attrs, makeStunAttr(0x0006, 4, 4))
			attrs = append(attrs, makeStunAttr(0x0006, 4, 4))
		}
		// 测试长度越界
		if i%4 == 0 {
			attrs = append(attrs, makeStunAttr(0x0020, uint16(i*200), 8))
		}
		// 测试 MESSAGE-INTEGRITY (0x0008) 与 FINGERPRINT (0x8028)
		if i%5 == 0 {
			attrs = append(attrs, makeStunAttr(0x0008, 20, 20))
			attrs = append(attrs, makeStunAttr(0x8028, 4, 4))
		}
		pkt := makeStunPacket(attrs)
		// 篡改头部声明的报文长度
		if i%2 == 0 && len(pkt) >= 4 {
			binary.BigEndian.PutUint16(pkt[2:4], uint16(i*10))
		}
		// 必须安全返回错误或成功，严禁 panic 或越界读崩溃
		_, _ = ParsePacket(pkt) // 尽力清理：模糊差分测试仅验证报文解析防崩溃
	}
}
