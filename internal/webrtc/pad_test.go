package webrtc

import "testing"

// TestPadTo4Bytes 核对 STUN 属性 4 字节对齐，含 65535 边界不回绕。
func TestPadTo4Bytes(t *testing.T) {
	cases := []struct {
		in   uint16
		want uint32
	}{
		{0, 0},
		{4, 4},
		{5, 8},
		{65532, 65532},
		{65533, 65536},
		{65534, 65536},
		{65535, 65536},
	}
	for _, tc := range cases {
		if got := PadTo4Bytes(tc.in); got != tc.want {
			t.Fatalf("PadTo4Bytes(%d)=%d want %d", tc.in, got, tc.want)
		}
	}
}
