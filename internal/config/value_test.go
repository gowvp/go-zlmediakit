package config

import (
	"encoding/binary"
	"math"
	"strconv"
	"testing"

	"github.com/gowvp/go-zlmediakit/tools/probes/golden"
)

// variantCase 是 mini_variant.json 里的一条用例：一个原始配置值，以及官方版按各种类型读出的结果。
type variantCase struct {
	Name  string `json:"name"`
	Input struct {
		ValueHex string `json:"value_hex"`
	} `json:"input"`
	Expect struct {
		Bool          string `json:"bool"`
		StringHex     string `json:"string_hex"`
		Uint8         string `json:"uint8"`
		Uint16        string `json:"uint16"`
		Int           string `json:"int"`
		Uint32        string `json:"uint32"`
		Int64         string `json:"int64"`
		Uint64        string `json:"uint64"`
		FloatBitsHex  string `json:"float_bits_hex"`
		DoubleBitsHex string `json:"double_bits_hex"`
	} `json:"expect"`
}

// variantGolden 是 mini_variant.json 的整体结构。
type variantGolden struct {
	Probe    string        `json:"probe"`
	Upstream string        `json:"upstream"`
	Cases    []variantCase `json:"cases"`
}

// floatBitsHex 把 float32 的位模式写成 8 位十六进制，和金样的写法一致。
func floatBitsHex(f float32) string {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], math.Float32bits(f))
	return hexString(b[:])
}

// doubleBitsHex 把 float64 的位模式写成 16 位十六进制，和金样的写法一致。
func doubleBitsHex(f float64) string {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], math.Float64bits(f))
	return hexString(b[:])
}

// hexString 把字节串写成小写十六进制。
func hexString(b []byte) string {
	const digits = "0123456789abcdef"
	out := make([]byte, 0, len(b)*2)
	for _, c := range b {
		out = append(out, digits[c>>4], digits[c&0x0f])
	}
	return string(out)
}

// TestValue_Golden 把官方版对 144 种原始值（正常数字、abc、12abc、1.5、前导空格、yes、
// 超范围、负数、科学计数法、空串、中文……）的真实转换结果逐项对照。
func TestValue_Golden(t *testing.T) {
	var g variantGolden
	if err := golden.Load("mini_variant", &g); err != nil {
		t.Fatal(err)
	}
	if len(g.Cases) < 100 {
		t.Fatalf("金样用例数 %d 过少", len(g.Cases))
	}
	for _, c := range g.Cases {
		raw, err := golden.Hex(c.Input.ValueHex)
		if err != nil {
			t.Fatalf("%s: %v", c.Name, err)
		}
		s := string(raw)
		e := c.Expect
		check := func(typ, got, want string) {
			if got != want {
				t.Errorf("%s %q 转 %s：得到 %s，官方版是 %s", c.Name, s, typ, got, want)
			}
		}
		check("bool", strconv.FormatBool(Bool(s)), e.Bool)
		check("uint8", strconv.FormatUint(uint64(Uint8(s)), 10), e.Uint8)
		check("uint16", strconv.FormatUint(uint64(Uint16(s)), 10), e.Uint16)
		check("int", strconv.Itoa(Int(s)), e.Int)
		check("uint32", strconv.FormatUint(uint64(Uint32(s)), 10), e.Uint32)
		check("int64", strconv.FormatInt(Int64(s), 10), e.Int64)
		check("uint64", strconv.FormatUint(Uint64(s), 10), e.Uint64)
		check("float", floatBitsHex(Float32(s)), e.FloatBitsHex)
		check("double", doubleBitsHex(Float64(s)), e.DoubleBitsHex)
	}
}

// TestValue_Quirks 再用几条一眼能读懂的用例钉住最常被真实配置触达的写法，失败时更容易定位。
func TestValue_Quirks(t *testing.T) {
	tests := []struct {
		in   string
		want bool
		n    int
	}{
		{"1", true, 1},
		{"0", false, 0},
		{"true", true, 0},
		{"TRUE", true, 0},
		{"yes", false, 0},
		{"12abc", false, 12},
		{"abc", false, 0},
		{" 7", false, 7},
		{"", false, 0},
		{"2147483648", false, 0},
	}
	for _, tc := range tests {
		if got := Bool(tc.in); got != tc.want {
			t.Errorf("Bool(%q) = %v，期望 %v", tc.in, got, tc.want)
		}
		if got := Int(tc.in); got != tc.n {
			t.Errorf("Int(%q) = %d，期望 %d", tc.in, got, tc.n)
		}
	}
}

// TestAsciiLower 钉住「只折叠 ASCII 大写」：非 ASCII 字符（比如长 s「ſ」）必须原样保留，
// 和官方版逐字节转小写的行为一致。
func TestAsciiLower(t *testing.T) {
	if got := asciiLower("TrUe-\u017f"); got != "true-\u017f" {
		t.Fatalf("asciiLower = %q", got)
	}
}
