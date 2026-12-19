package webrtc

import (
	"testing"

	"github.com/pion/stun/v3"
)

// 以下用例改写自上游 tests/test_stun_attribute_bounds.cpp，断言与官方 StunPacket 相同。

// TestStunBounds_PadTo4Bytes 核对 4 字节对齐在 65533～65535 不回绕。
func TestStunBounds_PadTo4Bytes(t *testing.T) {
	TestPadTo4Bytes(t)
}

// TestStunBounds_ReportedPoc 复现公开 PoC：USERNAME 长度 0xFFFD 必须整包拒绝。
func TestStunBounds_ReportedPoc(t *testing.T) {
	pkt := makeStunPacket([][]byte{makeStunAttr(0x0006, 0xFFFD, 0)})
	if len(pkt) != 24 {
		t.Fatalf("poc packet len=%d want 24", len(pkt))
	}
	if _, err := ParsePacket(pkt); err == nil {
		t.Fatal("wraparound USERNAME attribute must be rejected")
	}
}

// TestStunBounds_OtherVariableLengthAttrs 其它变长属性上的同一回绕路径也要拒绝。
func TestStunBounds_OtherVariableLengthAttrs(t *testing.T) {
	types := []uint16{0x0008, 0x0013, 0x0014, 0x0015}
	for _, typ := range types {
		pkt := makeStunPacket([][]byte{makeStunAttr(typ, 0xFFFD, 0)})
		if _, err := ParsePacket(pkt); err == nil {
			t.Fatalf("wraparound attribute type %d must be rejected", typ)
		}
	}
}

// TestStunBounds_TruncatedAttributesNoPanic 声明长度超出缓冲区时拒绝且进程不 panic。
func TestStunBounds_TruncatedAttributesNoPanic(t *testing.T) {
	cases := []struct {
		name string
		buf  []byte
	}{
		{
			name: "truncated USERNAME",
			buf:  []byte{0x00, 0x06, 0x00, 0x10, 0x00, 0x00, 0x00, 0x00},
		},
		{
			name: "short IPv6 XOR-PEER-ADDRESS",
			buf:  []byte{0x00, 0x12, 0x00, 0x08, 0x00, 0x02, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00},
		},
		{
			name: "short ERROR-CODE",
			buf:  []byte{0x00, 0x09, 0x00, 0x02, 0x00, 0x00},
		},
		{
			name: "short ICE-CONTROLLING",
			buf:  []byte{0x80, 0x2A, 0x00, 0x04, 0x00, 0x00, 0x00, 0x00},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pkt := makeStunPacket([][]byte{tc.buf})
			_, err := ParsePacket(pkt)
			if err == nil {
				t.Fatal("truncated attribute must be rejected")
			}
		})
	}
}

// TestStunBounds_ValidUsername 合法 USERNAME 应解析出用户名。
func TestStunBounds_ValidUsername(t *testing.T) {
	attr := makeStunAttr(0x0006, 4, 4)
	copy(attr[4:], "1234")
	pkt := makeStunPacket([][]byte{attr})
	p, err := ParsePacket(pkt)
	if err != nil {
		t.Fatal(err)
	}
	if p.Username != "1234" {
		t.Fatalf("username=%q", p.Username)
	}
}

// TestStunBounds_ValidPaddedUsername 带 padding 的 USERNAME 仍应解析正确。
func TestStunBounds_ValidPaddedUsername(t *testing.T) {
	attr := makeStunAttr(0x0006, 5, 8)
	copy(attr[4:], "abcde")
	pkt := makeStunPacket([][]byte{attr})
	p, err := ParsePacket(pkt)
	if err != nil {
		t.Fatal(err)
	}
	if p.Username != "abcde" {
		t.Fatalf("username=%q", p.Username)
	}
}

// TestStunBounds_ValidXORMappedAddress 合法 XOR-MAPPED-ADDRESS 应被识别。
func TestStunBounds_ValidXORMappedAddress(t *testing.T) {
	attr := makeStunAttr(0x0020, 8, 8)
	attr[4] = 0x00
	attr[5] = 0x01
	pkt := makeStunPacket([][]byte{attr})
	p, err := ParsePacket(pkt)
	if err != nil {
		t.Fatal(err)
	}
	if !p.HasXORMappedAddress {
		t.Fatal("expected XOR-MAPPED-ADDRESS")
	}
}

// TestStunBounds_ValidMultipleAttrs 多属性串联时各字段都要解析出来。
func TestStunBounds_ValidMultipleAttrs(t *testing.T) {
	user := makeStunAttr(0x0006, 3, 4)
	copy(user[4:], "abc")
	priority := makeStunAttr(0x0024, 4, 4)
	priority[4] = 0x7E
	priority[5] = 0x00
	priority[6] = 0x00
	priority[7] = 0xFF
	pkt := makeStunPacket([][]byte{user, priority})
	p, err := ParsePacket(pkt)
	if err != nil {
		t.Fatal(err)
	}
	if p.Username != "abc" {
		t.Fatalf("username=%q", p.Username)
	}
	if p.Priority != 0x7E0000FF {
		t.Fatalf("priority=%#x", p.Priority)
	}
}

// TestStunBounds_MaliciousPacketsNoPanic 随机畸形包只要求不崩溃。
func TestStunBounds_MaliciousPacketsNoPanic(t *testing.T) {
	t.Parallel()
	for i := range 200 {
		pkt := makeStunPacket([][]byte{makeStunAttr(uint16(0x0006+i%8), uint16(0xFFF0+i), i%32)})
		if _, err := ParsePacket(pkt); err != nil {
			continue
		}
	}
}

// TestStunBounds_ParseBindingMethod 空 BINDING 请求应识别方法类型。
func TestStunBounds_ParseBindingMethod(t *testing.T) {
	pkt := makeStunPacket(nil)
	p, err := ParsePacket(pkt)
	if err != nil {
		t.Fatal(err)
	}
	if p.Method != stun.MethodBinding {
		t.Fatalf("method=%v", p.Method)
	}
}

var (
	stunMagic = []byte{0x21, 0x12, 0xA4, 0x42}
	stunTxID  = []byte("123456789012")
)

// makeStunPacket 拼出门禁用例同款 STUN Binding Request 二进制。
func makeStunPacket(attrs [][]byte) []byte {
	body := 0
	for _, a := range attrs {
		body += len(a)
	}
	pkt := make([]byte, 0, 20+body)
	pkt = append(pkt, 0x00, 0x01, byte(body>>8), byte(body))
	pkt = append(pkt, stunMagic...)
	pkt = append(pkt, stunTxID...)
	for _, a := range attrs {
		pkt = append(pkt, a...)
	}
	return pkt
}

// makeStunAttr 构造 4 字节头加 bodyBytes 字节的属性载荷。
func makeStunAttr(typ, length uint16, bodyBytes int) []byte {
	attr := make([]byte, 4+bodyBytes)
	attr[0] = byte(typ >> 8)
	attr[1] = byte(typ)
	attr[2] = byte(length >> 8)
	attr[3] = byte(length)
	return attr
}
