package harness

import (
	"testing"
)

// TestApplyTextRules_regexGroupAtOffsetZero 捕获组从文本最开头（下标 0）开始时也算命中，
// 只有“捕获组没有参与匹配”才不算。
func TestApplyTextRules_regexGroupAtOffsetZero(t *testing.T) {
	rules := mustCompile(t, Rule{In: InStdout, Regex: `(abc)def`, Shape: `[a-c]+`, Tag: "head", Reason: "开头的值"})
	got, err := applyTextRules([]byte("abcdef"), rules, whereStdout, testVars())
	if err != nil || string(got) != "<ignored:head>def" {
		t.Fatalf("规范化结果 %q 错误 %v", got, err)
	}
}

// TestApplyTextRules_pathMissInMalformedJSON 体不是合法 JSON（多了一个逗号）但仍能被扫描，路径又没命中时，
// 报“没有命中任何值”，而不是“替换后不是合法 JSON”：没有替换发生，就不该去检查替换后的文本。
func TestApplyTextRules_pathMissInMalformedJSON(t *testing.T) {
	rules := mustCompile(t, Rule{In: InBody, Path: `b`, Equals: "x", Reason: "找不到的键"})
	_, err := applyTextRules([]byte(`{"a":1,}`), rules, whereBody, testVars())
	const want = "规则 #1（InBody）没有命中任何值（规则原因: 找不到的键）"
	if err == nil || err.Error() != want {
		t.Fatalf("错误文本不符\n期望: %s\n实际: %v", want, err)
	}
}
