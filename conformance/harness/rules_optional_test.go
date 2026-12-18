package harness

import (
	"strings"
	"testing"
)

// optionalPortRule 是只在成功响应里才有 port 字段的规则：Optional 为真，所以错误响应里没有它也不算失败。
func optionalPortRule() Rule {
	return Rule{In: InBody, Path: "port", Shape: `[0-9]+`, Tag: "port", Reason: "端口随机分配，只有成功时才返回", Optional: true}
}

// TestOptionalRule_bodyMissThenHit 验证体规则的 Optional：没命中时原文保持不变也不报错，命中时照常替换成占位符。
func TestOptionalRule_bodyMissThenHit(t *testing.T) {
	rules := mustCompile(t, optionalPortRule())
	miss := `{"code":-300,"msg":"exists"}`
	got, err := applyTextRules([]byte(miss), rules, whereBody, testVars())
	if err != nil || string(got) != miss {
		t.Fatalf("没命中: got=%q err=%v", got, err)
	}
	got, err = applyTextRules([]byte(`{"code":0,"port":31284}`), rules, whereBody, testVars())
	if err != nil || string(got) != `{"code":0,"port":"<ignored:port>"}` {
		t.Fatalf("命中: got=%q err=%v", got, err)
	}
}

// TestOptionalRule_stillChecksHitValue 验证 Optional 只放宽「没命中」：命中了但取值不符合 Shape，照样报错。
func TestOptionalRule_stillChecksHitValue(t *testing.T) {
	rules := mustCompile(t, optionalPortRule())
	_, err := applyTextRules([]byte(`{"port":"abc"}`), rules, whereBody, testVars())
	if err == nil || !strings.Contains(err.Error(), "不匹配 Shape") {
		t.Fatalf("取值不符合 Shape 应当报错: %v", err)
	}
}

// TestOptionalRule_header 验证头规则的 Optional：没有这个头时不报错也不改动，有这个头时照常校验替换；
// 不写 Optional 的同一条规则在没有这个头时仍然报错。
func TestOptionalRule_header(t *testing.T) {
	rule := Rule{In: InHeader("Location"), Regex: `id=([^&]*)`, Shape: `[A-Za-z0-9%]*`, Tag: "id", Reason: "随机 id", Optional: true}
	rules := mustCompile(t, rule)
	none := []Header{{Name: "Content-Type", Value: "text/plain"}}
	got, err := applyHeaderRules(none, rules, testVars())
	if err != nil || len(got) != 1 || got[0] != none[0] {
		t.Fatalf("没有这个头: got=%v err=%v", got, err)
	}
	got, err = applyHeaderRules([]Header{{Name: "location", Value: "http://h/x?id=ab%2F1&token=t"}}, rules, testVars())
	if err != nil || got[0].Value != "http://h/x?id=<ignored:id>&token=t" {
		t.Fatalf("有这个头: got=%v err=%v", got, err)
	}
	rule.Optional = false
	if _, err := applyHeaderRules(none, mustCompile(t, rule), testVars()); err == nil || !strings.Contains(err.Error(), "没有命中任何头") {
		t.Fatalf("不写 Optional 时没有这个头应当报错: %v", err)
	}
}
