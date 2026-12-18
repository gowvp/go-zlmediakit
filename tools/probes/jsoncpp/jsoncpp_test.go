package jsoncpp

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/tools/probes/golden"
)

/*
input 统一描述（与 native/*.cpp 文件头注释一致，供阶段 I Go 测试重放）：

	{"t":"null"}、{"t":"bool","v":true}
	{"t":"int","i64":"<十进制>"}、{"t":"uint","u64":"<十进制>"}
	{"t":"real","bits_hex":"<16位小写十六进制，IEEE754 双精度大端位型>"}
	{"t":"string","hex":"<字节十六进制>"} 或 repeat 子对象
	{"t":"array","items":[...]}、{"t":"object","members":[{"key_hex":"..","value":{...}}]}
	reader 组另有 doc_hex / nest / doc_repeat 等，见 reader.cpp。
*/

const largeStringLimit = 65536

var (
	writePrefixMins = map[string]int{
		"key_": 12, "array_": 20, "nest_": 12, "real_": 40, "str_": 40, "comment_": 12,
		"int_": 6, "uint_": 6, "i64_": 6, "u64_": 6, "root_": 6,
	}
	readerPrefixMins = map[string]int{
		"err_": 20, "num_": 25, "str_": 25, "lit_": 12, "cmt_": 14, "partial_": 8,
	}
	sha256HexRe = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// probeGolden 描述 jsoncpp 探针金样顶层结构。
type probeGolden struct {
	Cases    []goldenCase `json:"cases"`
	Probe    string       `json:"probe"`
	Upstream string       `json:"upstream"`
}

// goldenCase 单条用例的 name、input、expect。
type goldenCase struct {
	Expect json.RawMessage `json:"expect"`
	Input  json.RawMessage `json:"input"`
	Name   string          `json:"name"`
}

// loadProbeGolden 用 golden.Load 读取金样并做通用校验。
func loadProbeGolden(t *testing.T, goldenName, wantProbe string) probeGolden {
	t.Helper()
	var g probeGolden
	if err := golden.Load(goldenName, &g); err != nil {
		t.Fatal(err)
	}
	if g.Probe != wantProbe {
		t.Fatalf("probe 字段应为 %q，得到 %q", wantProbe, g.Probe)
	}
	if g.Upstream == "" {
		t.Fatal("upstream 字段不能为空")
	}
	validateCaseNamesUnique(t, g.Cases)
	for _, c := range g.Cases {
		if c.Name == "" {
			t.Fatal("用例 name 不能为空")
		}
		validateNoForbiddenPaths(t, c.Name, string(c.Input))
		validateNoForbiddenPaths(t, c.Name, string(c.Expect))
		validateInputFields(t, c.Name, c.Input)
		validateNoLargeStringsInExpect(t, c.Name, c.Expect)
	}
	return g
}

// countByPrefixes 统计用例名命中各前缀的次数。
func countByPrefixes(cases []goldenCase, mins map[string]int) map[string]int {
	out := make(map[string]int, len(mins))
	for p := range mins {
		out[p] = 0
	}
	for _, c := range cases {
		for p := range mins {
			if strings.HasPrefix(c.Name, p) {
				out[p]++
			}
		}
	}
	return out
}

// assertPrefixMins 逐前缀核对用例数量下限。
func assertPrefixMins(t *testing.T, group string, cases []goldenCase, mins map[string]int) {
	t.Helper()
	got := countByPrefixes(cases, mins)
	for p, min := range mins {
		if got[p] < min {
			t.Fatalf("%s 前缀 %s 用例数 %d 少于下限 %d", group, p, got[p], min)
		}
	}
}

// validateCaseNamesUnique 断言同文件内用例名不重复。
func validateCaseNamesUnique(t *testing.T, cases []goldenCase) {
	t.Helper()
	seen := make(map[string]struct{}, len(cases))
	for _, c := range cases {
		if _, ok := seen[c.Name]; ok {
			t.Fatalf("重复的用例名: %s", c.Name)
		}
		seen[c.Name] = struct{}{}
	}
}

// validateNoForbiddenPaths 防止金样混入本机路径片段。
func validateNoForbiddenPaths(t *testing.T, caseName, text string) {
	t.Helper()
	for _, frag := range []string{"/tmp/", "/proc/", "/home/"} {
		if strings.Contains(text, frag) {
			t.Fatalf("用例 %s 含禁止路径片段 %q", caseName, frag)
		}
	}
}

// validateInputFields 递归检查 input JSON 里的 _hex、bits_hex、i64、u64 字段。
func validateInputFields(t *testing.T, caseName string, raw json.RawMessage) {
	t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("用例 %s input 不是合法 JSON: %v", caseName, err)
	}
	walkValue(t, caseName, "", v)
}

// requireStringField 断言 JSON 字段为字符串并返回其值。
func requireStringField(t *testing.T, caseName, label string, child any) string {
	t.Helper()
	s, ok := child.(string)
	if !ok {
		t.Fatalf("用例 %s %s 应为字符串", caseName, label)
	}
	return s
}

// validateHexSuffixKey 校验以 _hex 结尾的字段。
func validateHexSuffixKey(t *testing.T, caseName, path, key string, child any) {
	t.Helper()
	if !strings.HasSuffix(key, "_hex") {
		return
	}
	s := requireStringField(t, caseName, path, child)
	if _, err := golden.Hex(s); err != nil {
		t.Fatalf("用例 %s 字段 %s: %v", caseName, path, err)
	}
}

// validateNamedIntKeys 校验 bits_hex、i64、u64 等特殊字段。
func validateNamedIntKeys(t *testing.T, caseName, key string, child any) {
	t.Helper()
	switch key {
	case "bits_hex":
		s := requireStringField(t, caseName, "bits_hex", child)
		if len(s) != 16 {
			t.Fatalf("用例 %s bits_hex 长度应为 16，得到 %d", caseName, len(s))
		}
		if _, err := golden.Hex(s); err != nil {
			t.Fatalf("用例 %s bits_hex: %v", caseName, err)
		}
	case "i64":
		s := requireStringField(t, caseName, "i64", child)
		if _, err := strconv.ParseInt(s, 10, 64); err != nil {
			t.Fatalf("用例 %s i64 不可解析: %v", caseName, err)
		}
	case "u64":
		s := requireStringField(t, caseName, "u64", child)
		if _, err := strconv.ParseUint(s, 10, 64); err != nil {
			t.Fatalf("用例 %s u64 不可解析: %v", caseName, err)
		}
	}
}

// validateInputKey 检查对象字段名是否符合金样 input 约定。
func validateInputKey(t *testing.T, caseName, path, key string, child any) {
	t.Helper()
	validateHexSuffixKey(t, caseName, path, key, child)
	validateNamedIntKeys(t, caseName, key, child)
}

// walkValue 深度优先遍历 JSON 值并校验字段命名约定。
func walkValue(t *testing.T, caseName, path string, v any) {
	t.Helper()
	switch x := v.(type) {
	case map[string]any:
		for k, child := range x {
			p := path + "." + k
			validateInputKey(t, caseName, p, k, child)
			walkValue(t, caseName, p, child)
		}
	case []any:
		for i, child := range x {
			walkValue(t, caseName, fmt.Sprintf("%s[%d]", path, i), child)
		}
	}
}

// validateNoLargeStringsInExpect 禁止 expect 中出现 ≥64KB 的字符串（应使用 length+sha256_hex）。
func validateNoLargeStringsInExpect(t *testing.T, caseName string, raw json.RawMessage) {
	t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("用例 %s expect 不是合法 JSON: %v", caseName, err)
	}
	walkExpectStrings(t, caseName, "", v)
}

// walkExpectStrings 遍历 expect 并检查字符串长度与摘要对象形状。
func walkExpectStrings(t *testing.T, caseName, path string, v any) {
	t.Helper()
	switch x := v.(type) {
	case string:
		if len(x) >= largeStringLimit {
			t.Fatalf("用例 %s 字段 %s 字符串长度 %d≥64KB，应改用 length+sha256_hex 摘要", caseName, path, len(x))
		}
	case map[string]any:
		if _, hasLen := x["length"]; hasLen {
			if _, hasSha := x["sha256_hex"]; hasSha {
				validateDigestObject(t, caseName, path, x)
				return
			}
		}
		for k, child := range x {
			walkExpectStrings(t, caseName, path+"."+k, child)
		}
	case []any:
		for i, child := range x {
			walkExpectStrings(t, caseName, fmt.Sprintf("%s[%d]", path, i), child)
		}
	}
}

// validateDigestObject 校验摘要对象字段类型与 sha256 形态。
func validateDigestObject(t *testing.T, caseName, path string, obj map[string]any) {
	t.Helper()
	ln, ok := obj["length"].(float64)
	if !ok || ln < 0 {
		t.Fatalf("用例 %s %s.length 应为非负整数", caseName, path)
	}
	sh, ok := obj["sha256_hex"].(string)
	if !ok || !sha256HexRe.MatchString(sh) {
		t.Fatalf("用例 %s %s.sha256_hex 应为 64 位小写十六进制", caseName, path)
	}
	if _, err := hex.DecodeString(sh); err != nil {
		t.Fatalf("用例 %s %s.sha256_hex 不可解码: %v", caseName, path, err)
	}
	_ = sha256.Size
}

// validateDepthCaseExpect 校验 depth_* 用例的 styled 必须为摘要对象。
func validateDepthCaseExpect(t *testing.T, name string, exp readerCaseExpect) {
	t.Helper()
	if !strings.HasPrefix(name, "depth_") {
		return
	}
	var legObj, streamObj map[string]any
	if err := json.Unmarshal(exp.Legacy.Styled, &legObj); err != nil {
		t.Fatalf("用例 %s legacy.styled 应为摘要对象: %v", name, err)
	}
	if err := json.Unmarshal(exp.Stream.Styled, &streamObj); err != nil {
		t.Fatalf("用例 %s stream.styled 应为摘要对象: %v", name, err)
	}
	validateDigestObject(t, name, "legacy.styled", legObj)
	validateDigestObject(t, name, "stream.styled", streamObj)
}

// validateStyledField 允许字符串或摘要对象，字符串时需末尾换行。
func validateStyledField(t *testing.T, caseName, label string, raw json.RawMessage) {
	t.Helper()
	if len(raw) == 0 {
		t.Fatalf("用例 %s %s 为空", caseName, label)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err == nil {
		if _, ok := obj["length"]; ok {
			validateDigestObject(t, caseName, label, obj)
			return
		}
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatalf("用例 %s %s 既不是字符串也不是摘要: %v", caseName, label, err)
	}
	if len(s) == 0 || s[len(s)-1] != '\n' {
		t.Fatalf("用例 %s %s 末尾缺换行", caseName, label)
	}
}

// readerCaseExpect reader 组单条用例的 expect。
type readerCaseExpect struct {
	Legacy struct {
		Errors json.RawMessage `json:"errors"`
		Ok     bool            `json:"ok"`
		Styled json.RawMessage `json:"styled"`
	} `json:"legacy"`
	Stream struct {
		Exception string          `json:"exception"`
		Styled    json.RawMessage `json:"styled"`
	} `json:"stream"`
}

// writeExpect 写出组 expect 形状。
type writeExpect struct {
	Styled json.RawMessage `json:"styled"`
}

// TestGoldenWrite 校验 jsoncpp_write 金样与前缀下限。
func TestGoldenWrite(t *testing.T) {
	g := loadProbeGolden(t, "jsoncpp_write", "jsoncpp/write")
	assertPrefixMins(t, "write", g.Cases, writePrefixMins)
	if len(g.Cases) < 180 {
		t.Fatalf("write 总用例数 %d 少于 180", len(g.Cases))
	}
	for _, c := range g.Cases {
		var exp writeExpect
		if err := json.Unmarshal(c.Expect, &exp); err != nil {
			t.Fatalf("用例 %s expect 解析失败: %v", c.Name, err)
		}
		validateStyledField(t, c.Name, "styled", exp.Styled)
	}
}

// TestGoldenReader 校验 jsoncpp_reader 金样、前缀与 depth 摘要。
func TestGoldenReader(t *testing.T) {
	g := loadProbeGolden(t, "jsoncpp_reader", "jsoncpp/reader")
	assertPrefixMins(t, "reader", g.Cases, readerPrefixMins)
	if len(g.Cases) < 160 {
		t.Fatalf("reader 总用例数 %d 少于 160", len(g.Cases))
	}
	for _, c := range g.Cases {
		var exp readerCaseExpect
		if err := json.Unmarshal(c.Expect, &exp); err != nil {
			t.Fatalf("用例 %s expect 解析失败: %v", c.Name, err)
		}
		validateStyledField(t, c.Name, "legacy.styled", exp.Legacy.Styled)
		validateStyledField(t, c.Name, "stream.styled", exp.Stream.Styled)
		validateDepthCaseExpect(t, c.Name, exp)
	}
}
