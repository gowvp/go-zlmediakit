package rtpsender

import "testing"

// TestParseSSRC 解析十进制 SSRC 字符串。
func TestParseSSRC(t *testing.T) {
	v, err := parseSSRC("42")
	if err != nil || v != 42 {
		t.Fatalf("v=%d err=%v", v, err)
	}
	if _, err := parseSSRC("not-num"); err == nil {
		t.Fatal("非法应报错")
	}
}
