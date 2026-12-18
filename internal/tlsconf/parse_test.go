package tlsconf

import (
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/tools/probes/golden"
)

// fixture 读取官方镜像里的 openssl 生成的测试证书。
func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(golden.Root(), "testdata", "tls", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestParse_Fixtures 官方镜像里生成的各种格式都能解析，CN 和证书链长度符合预期。
func TestParse_Fixtures(t *testing.T) {
	cases := []struct {
		file, password, cn string
		chain              int
	}{
		{"single.pem", "", "single.example.com", 1},
		{"keyfirst.pem", "", "keyfirst.example.com", 1},
		{"wild.pem", "", "*.wild.example.com", 2},
		{"nocn.pem", "", "", 1},
		{"p12.p12", "", "p12.example.com", 1},
		{"p12-pass.p12", "secret", "", 1},
	}
	for _, c := range cases {
		l, err := parse(fixture(t, c.file), c.password)
		if err != nil {
			t.Errorf("%s: %v", c.file, err)
			continue
		}
		if c.file != "p12-pass.p12" && l.cn != c.cn {
			t.Errorf("%s: cn %q want %q", c.file, l.cn, c.cn)
		}
		if len(l.cert.Certificate) != c.chain {
			t.Errorf("%s: chain %d want %d", c.file, len(l.cert.Certificate), c.chain)
		}
	}
}

// TestParse_P12WrongPassword p12 口令不对（官方版 main 固定传空口令）时解析失败。
func TestParse_P12WrongPassword(t *testing.T) {
	if _, err := parse(fixture(t, "p12-pass.p12"), ""); err == nil {
		t.Fatal("口令不对应失败")
	}
}

// TestParse_Invalid 各种无效输入都返回错误：空、乱码、截断、没有私钥、没有证书、证书和私钥不匹配、加密私钥。
func TestParse_Invalid(t *testing.T) {
	good := makePEM(t, "a.test", time.Time{})
	certOnly, keyOnly := splitPEM(t, good)
	other := makePEM(t, "b.test", time.Time{})
	_, otherKey := splitPEM(t, other)
	encrypted := pem.EncodeToMemory(&pem.Block{
		Type: "RSA PRIVATE KEY", Headers: map[string]string{"Proc-Type": "4,ENCRYPTED", "DEK-Info": "AES-128-CBC,00"}, Bytes: []byte("x"),
	})
	cases := map[string][]byte{
		"empty":       nil,
		"garbage":     []byte("not a certificate"),
		"truncated":   good[:len(good)/3],
		"no key":      certOnly,
		"no cert":     keyOnly,
		"mismatch":    append(append([]byte{}, certOnly...), otherKey...),
		"encrypted":   append(append([]byte{}, certOnly...), encrypted...),
		"bad key pem": append(append([]byte{}, certOnly...), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("bad")})...),
		"bad cert":    pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("bad")}),
	}
	for name, data := range cases {
		if _, err := parse(data, ""); err == nil {
			t.Errorf("%s: 应返回错误", name)
		}
	}
}

// TestParse_CommonNameLimit CN 超过 255 字节时截断到 255 字节，和官方版的缓冲区一致。
func TestParse_CommonNameLimit(t *testing.T) {
	long := strings.Repeat("a", maxCommonNameLen+10) + ".test"
	l, err := parse(makePEM(t, long, time.Time{}), "")
	if err != nil {
		t.Fatal(err)
	}
	if l.cn != long[:maxCommonNameLen] {
		t.Fatalf("CN 应截断到 %d 字节，got %d", maxCommonNameLen, len(l.cn))
	}
}

// splitPEM 把 makePEM 的产物拆成证书部分和私钥部分。
func splitPEM(t *testing.T, data []byte) (cert, key []byte) {
	t.Helper()
	for len(data) > 0 {
		blk, rest := pem.Decode(data)
		if blk == nil {
			break
		}
		enc := pem.EncodeToMemory(blk)
		if blk.Type == "CERTIFICATE" {
			cert = append(cert, enc...)
		} else {
			key = append(key, enc...)
		}
		data = rest
	}
	return cert, key
}
