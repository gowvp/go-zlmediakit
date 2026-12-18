package config

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/gowvp/go-zlmediakit/tools/probes/golden"
)

// hexKV 是金样里一个「键/值」对（都是十六进制字节串）。
type hexKV struct {
	KeyHex   string `json:"key_hex"`
	ValueHex string `json:"value_hex"`
}

// iniCase 是 mini_ini.json 里的一条用例：输入文本与合并前已有的键，以及官方版的真实输出。
type iniCase struct {
	Name  string `json:"name"`
	Input struct {
		TextHex string  `json:"text_hex"`
		Seed    []hexKV `json:"seed"`
	} `json:"input"`
	Expect struct {
		Exception     bool     `json:"exception"`
		Values        []hexKV  `json:"values"`
		DumpHex       string   `json:"dump_hex"`
		Unknown       []string `json:"unknown"`
		MergedDumpHex string   `json:"merged_dump_hex"`
	} `json:"expect"`
}

// iniGolden 是 mini_ini.json 的整体结构。
type iniGolden struct {
	Probe    string    `json:"probe"`
	Upstream string    `json:"upstream"`
	Cases    []iniCase `json:"cases"`
}

// mustHex 解码金样里的十六进制串，失败直接终止用例。
func mustHex(t *testing.T, s string) string {
	t.Helper()
	b, err := golden.Hex(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// loadIniGolden 读取 mini_ini.json。
func loadIniGolden(t *testing.T) []iniCase {
	t.Helper()
	var g iniGolden
	if err := golden.Load("mini_ini", &g); err != nil {
		t.Fatal(err)
	}
	if len(g.Cases) < 80 {
		t.Fatalf("金样用例数 %d 过少", len(g.Cases))
	}
	return g.Cases
}

// seedEntries 把金样里的 seed 转成配置默认值，模拟各功能模块已经登记好的键。
func seedEntries(t *testing.T, seed []hexKV) []entry {
	t.Helper()
	var out []entry
	for _, kv := range seed {
		out = append(out, entry{key: mustHex(t, kv.KeyHex), value: mustHex(t, kv.ValueHex)})
	}
	return out
}

// TestParse_Golden 逐条对照官方版：解析是否抛异常、解析出的键值、只解析不合并时的导出文本。
// 官方版在字节 0xFF 上抛异常，这里必须返回 errInvalidByte；其余用例解析结果和导出文本逐字节相同。
func TestParse_Golden(t *testing.T) {
	for _, c := range loadIniGolden(t) {
		doc, err := parseINI(mustHex(t, c.Input.TextHex))
		if c.Expect.Exception {
			if !errors.Is(err, errInvalidByte) {
				t.Errorf("%s: 官方版抛异常，这里 err=%v", c.Name, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: 官方版不抛异常，这里 err=%v", c.Name, err)
			continue
		}
		want := map[string]string{}
		for _, kv := range c.Expect.Values {
			want[mustHex(t, kv.KeyHex)] = mustHex(t, kv.ValueHex)
		}
		if !maps.Equal(doc.values, want) {
			t.Errorf("%s: 解析出的键值不一致\n got: %q\nwant: %q", c.Name, doc.values, want)
		}
		if got, wantDump := doc.dump(), mustHex(t, c.Expect.DumpHex); got != wantDump {
			t.Errorf("%s: 导出文本不一致\n got: %q\nwant: %q", c.Name, got, wantDump)
		}
	}
}

// TestMerge_Golden 对照 loadIniConfig 的合并：新增键列表、合并后的导出文本。
func TestMerge_Golden(t *testing.T) {
	for _, c := range loadIniGolden(t) {
		if c.Expect.Exception {
			continue
		}
		file, err := parseINI(mustHex(t, c.Input.TextHex))
		if err != nil {
			t.Fatalf("%s: %v", c.Name, err)
		}
		cfg := newConfig(seedEntries(t, c.Input.Seed))
		unknown := cfg.ref.mergeFrom(file)
		var want []string
		for _, k := range c.Expect.Unknown {
			want = append(want, mustHex(t, k))
		}
		if !slices.Equal(unknown, want) {
			t.Errorf("%s: 新增键 got %q want %q", c.Name, unknown, want)
		}
		if got, wantDump := cfg.Dump(), mustHex(t, c.Expect.MergedDumpHex); got != wantDump {
			t.Errorf("%s: 合并后导出不一致\n got: %q\nwant: %q", c.Name, got, wantDump)
		}
	}
}

// TestLoad_Golden 走完整的 Load 路径（读文件、合并、异常时把默认配置写回文件），
// 文件最终内容必须和官方版一致：正常文件不被改动，异常文件被换成默认配置的导出。
func TestLoad_Golden(t *testing.T) {
	dir := t.TempDir()
	for _, c := range loadIniGolden(t) {
		text := mustHex(t, c.Input.TextHex)
		path := filepath.Join(dir, "c.ini")
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg := newConfig(seedEntries(t, c.Input.Seed))
		seedDump := cfg.Dump()
		loaded, err := cfg.Load(path)
		if err != nil {
			t.Fatalf("%s: %v", c.Name, err)
		}
		if loaded == c.Expect.Exception {
			t.Errorf("%s: Load 返回 %v，官方版异常=%v", c.Name, loaded, c.Expect.Exception)
		}
		after, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if c.Expect.Exception {
			if string(after) != seedDump {
				t.Errorf("%s: 异常时应把默认配置写回文件\n got: %q\nwant: %q", c.Name, after, seedDump)
			}
			continue
		}
		if string(after) != text {
			t.Errorf("%s: 正常加载不应改动文件", c.Name)
		}
		if got, want := cfg.Dump(), mustHex(t, c.Expect.MergedDumpHex); got != want {
			t.Errorf("%s: Load 后导出不一致\n got: %q\nwant: %q", c.Name, got, want)
		}
	}
}

// TestParse_DuplicateKeys 重复键：后面的值覆盖前面的；第一次的注释保留、后面的丢弃；
// 导出时书写顺序里重复出现的键第二次输出空值（官方版的真实行为，金样里也有）。
func TestParse_DuplicateKeys(t *testing.T) {
	doc, err := parseINI("[a]\n# c1\nx=1\n# c2\nx=2\n")
	if err != nil {
		t.Fatal(err)
	}
	if doc.values["a.x"] != "2" {
		t.Fatalf("后值应覆盖前值: %q", doc.values["a.x"])
	}
	if doc.comments["a.x"] != "# c1\r\n" {
		t.Fatalf("应保留第一次的注释: %q", doc.comments["a.x"])
	}
	want := "\r\n[a]\r\n# c1\r\nx=2\r\n# c1\r\nx=\r\n\r\n"
	if got := doc.dump(); got != want {
		t.Fatalf("dump = %q，期望 %q", got, want)
	}
}

// TestDump_RoundTrip 导出的文本再解析、再导出，结果必须稳定（幂等）。
func TestDump_RoundTrip(t *testing.T) {
	doc, err := parseINI("[a]\n# 注释\nx=1\n[b]\ny=2\n.z=3\n")
	if err != nil {
		t.Fatal(err)
	}
	once := doc.dump()
	again, err := parseINI(once)
	if err != nil {
		t.Fatal(err)
	}
	if got := again.dump(); got != once {
		t.Fatalf("导出不幂等:\n%q\n%q", once, got)
	}
}

// TestTrimINI 钉住去空白的几个边界：中间的 0xFF 没事，首尾（去空白后）是 0xFF 才算非法。
func TestTrimINI(t *testing.T) {
	ok := map[string]string{"": "", "  a b \r\n": "a b", "a\xffb": "a\xffb", "\t\n ": ""}
	for in, want := range ok {
		if got, err := trimINI(in); err != nil || got != want {
			t.Errorf("trimINI(%q) = %q, %v", in, got, err)
		}
	}
	for _, in := range []string{"a\xff", "\xffa", " a\xff ", " \xffa", "\xff"} {
		if _, err := trimINI(in); !errors.Is(err, errInvalidByte) {
			t.Errorf("trimINI(%q) 应返回 errInvalidByte，得到 %v", in, err)
		}
	}
}
