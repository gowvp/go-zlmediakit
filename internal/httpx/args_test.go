package httpx

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/tools/probes/golden"
)

// argsGolden 是 http_args 金样的结构，字段和探针输出一一对应。
type argsGolden struct {
	Probe    string `json:"probe"`
	Upstream string `json:"upstream"`
	Cases    []struct {
		Name  string `json:"name"`
		Op    string `json:"op"`
		Input struct {
			StrHex    string `json:"str_hex"`
			PairDelim string `json:"pair_delim"`
			KeyDelim  string `json:"key_delim"`
		} `json:"input"`
		Expect struct {
			OutHex string `json:"out_hex"`
			Pairs  []struct {
				KeyHex string `json:"key_hex"`
				ValHex string `json:"val_hex"`
			} `json:"pairs"`
		} `json:"expect"`
	} `json:"cases"`
}

// hexOf 解开金样里的十六进制串，出错就终止测试。
func hexOf(t *testing.T, s string) string {
	t.Helper()
	b, err := golden.Hex(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestArgsAndURLCodingMatchOfficial 用官方版探针的金样逐条核对参数解析和四种 URL 编码、解码，
// 语料包含重复键、大小写键、空段、空白、坏转义、多字节字符和任意 3 个记号的组合。
func TestArgsAndURLCodingMatchOfficial(t *testing.T) {
	var g argsGolden
	if err := golden.Load("http_args", &g); err != nil {
		t.Fatal(err)
	}
	if len(g.Cases) < 5000 {
		t.Fatalf("金样只有 %d 个用例", len(g.Cases))
	}
	ops := map[string]func(string) string{
		"decode_component": URLDecodeComponent,
		"decode_path":      URLDecodePath,
		"encode_component": URLEncodeComponent,
		"encode_path":      URLEncodePath,
	}
	for _, c := range g.Cases {
		in := hexOf(t, c.Input.StrHex)
		if c.Op == "parse_args" {
			checkParseArgs(t, c.Name, in, c.Input.PairDelim, c.Input.KeyDelim, c.Expect.Pairs)
			continue
		}
		fn, ok := ops[c.Op]
		if !ok {
			t.Fatalf("%s: 未知操作 %q", c.Name, c.Op)
		}
		if got, want := fn(in), hexOf(t, c.Expect.OutHex); got != want {
			t.Errorf("%s: %s(%q) = %q，官方版 %q", c.Name, c.Op, in, got, want)
		}
	}
}

// checkParseArgs 核对一条 ParseArgs 用例：键值对的个数、顺序和内容都要和官方版一致。
func checkParseArgs(t *testing.T, name, in, pair, key string, want []struct {
	KeyHex string `json:"key_hex"`
	ValHex string `json:"val_hex"`
}) {
	t.Helper()
	got := ParseArgs(in, pair, key)
	if len(got) != len(want) {
		t.Errorf("%s: ParseArgs(%q) 得到 %d 对，官方版 %d 对: %v", name, in, len(got), len(want), got)
		return
	}
	for i, w := range want {
		if got[i].Key != hexOf(t, w.KeyHex) || got[i].Value != hexOf(t, w.ValHex) {
			t.Errorf("%s: ParseArgs(%q)[%d] = %q，官方版 %q=%q", name, in, i, got[i], hexOf(t, w.KeyHex), hexOf(t, w.ValHex))
		}
	}
}

// TestArgsGet 查值不区分大小写、同名取最先出现的，缺失时返回 false。
func TestArgsGet(t *testing.T) {
	args := ParseArgs("Secret=a&secret=b&x=", "&", "=")
	if v, ok := args.Get("SECRET"); !ok || v != "a" {
		t.Errorf("Get(SECRET) = %q, %v", v, ok)
	}
	if v, ok := args.Get("x"); !ok || v != "" {
		t.Errorf("Get(x) = %q, %v", v, ok)
	}
	if _, ok := args.Get("y"); ok {
		t.Error("不存在的键应返回 false")
	}
}

// TestParseQuery 查询串只解码值、不解码键，+ 变空格，坏转义原样保留。
func TestParseQuery(t *testing.T) {
	args := ParseQuery("a%41=x+y&b=%E4%B8%AD&c=%zz")
	want := Args{{"a%41", "x y"}, {"b", "中"}, {"c", "%zz"}}
	if len(args) != len(want) {
		t.Fatalf("args = %v", args)
	}
	for i := range want {
		if args[i] != want[i] {
			t.Errorf("args[%d] = %v，期望 %v", i, args[i], want[i])
		}
	}
}
