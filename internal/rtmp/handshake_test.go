package rtmp

import (
	"bytes"
	"errors"
	"testing"

	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
)

// c0c1 把 C1 前面加上表示明文握手的 C0。
func c0c1(c1 []byte) []byte { return append([]byte{handshakePlain}, c1...) }

// TestServerHandshakeSimple C1 的第 5 到 8 字节全为 0 走简单握手：S1 时间和版本字段为 0，S2 回显 C1，没有摘要。
func TestServerHandshakeSimple(t *testing.T) {
	c1 := w.SimpleC1()
	out, err := serverHandshake(c0c1(c1))
	if err != nil || len(out) != 1+2*handshakeBlock {
		t.Fatalf("长度 %d, 错误 %v", len(out), err)
	}
	info := w.InspectHandshake(out, c1)
	want := w.HandshakeInfo{S0: 3, S1TimeHex: "00000000", S1VersionHex: "00000000", S1RandomOK: true, S1Schema: -1, S2EchoesC1: true, S2PrefixInAlpha: false}
	if info != want {
		t.Errorf("简单握手检查结果 = %+v，期望 %+v", info, want)
	}
}

// TestServerHandshakeComplex 带有效摘要的 C1（两种布局、各种摘要偏移）走复杂握手：
// S1 版本字段为 04050001 且带自己的摘要，S2 末尾的摘要由 C1 摘要派生。
func TestServerHandshakeComplex(t *testing.T) {
	for _, schema := range []int{0, 1} {
		for _, offset := range []int{0, 1, 100, 727} {
			c1 := w.ComplexC1(schema, offset)
			out, err := serverHandshake(c0c1(c1))
			if err != nil {
				t.Fatal(err)
			}
			info := w.InspectHandshake(out, c1)
			if info.S0 != 3 || info.S1TimeHex != "00000000" || info.S1VersionHex != "04050001" ||
				info.S1Schema != schema || info.S2EchoesC1 || !info.S2DigestValid {
				t.Errorf("schema=%d offset=%d: %+v", schema, offset, info)
			}
		}
	}
}

// TestServerHandshakeBadDigestFallsBack 版本字段非零但摘要不对时，官方版不拒绝连接，而是退回简单握手。
func TestServerHandshakeBadDigestFallsBack(t *testing.T) {
	c1 := w.BadDigestC1()
	out, err := serverHandshake(c0c1(c1))
	if err != nil {
		t.Fatal(err)
	}
	info := w.InspectHandshake(out, c1)
	if info.S1VersionHex != "00000000" || info.S1Schema != -1 || !info.S2EchoesC1 || info.S2DigestValid {
		t.Errorf("坏摘要应该退回简单握手: %+v", info)
	}
}

// TestServerHandshakeRejectsOtherVersions C0 不是 3（加密握手 6 等）一律报错，会话会直接断开。
func TestServerHandshakeRejectsOtherVersions(t *testing.T) {
	for _, v := range []byte{0, 1, 2, 4, 6, 0x7f, 0xff} {
		in := append([]byte{v}, w.SimpleC1()...)
		if _, err := serverHandshake(in); !errors.Is(err, errHandshakeVersion) {
			t.Errorf("C0=%d 错误 = %v", v, err)
		}
	}
}

// TestHandshakeHelpers 摘要位置永远落在摘要块的可放置范围内；去掉摘要后长度少 32；随机块只含字符表里的字符。
func TestHandshakeHelpers(t *testing.T) {
	for _, first := range [][]byte{{0, 0, 0, 0}, {255, 255, 255, 255}, {1, 2, 3, 4}} {
		block := append(bytes.Clone(first), make([]byte, schemaSize-4)...)
		pos := digestPosition(block)
		if pos < digestOffsetSize || pos+digestSize > schemaSize {
			t.Errorf("块头 %v 算出的摘要位置 %d 越界", first, pos)
		}
	}
	data := bytes.Repeat([]byte{1}, 100)
	if got := withoutDigest(data, 10); len(got) != 100-digestSize {
		t.Errorf("去掉摘要后长度 = %d", len(got))
	}
	for _, c := range randomBlock(4096) {
		if bytes.IndexByte([]byte(handshakeAlphabet[:handshakeAlphabetLen]), c) < 0 {
			t.Fatalf("随机块里出现字符表之外的字节 %q", c)
		}
	}
}
