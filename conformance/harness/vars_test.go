package harness

import "testing"

// TestVarTable_expandErrors 变量名为空、变量未知、{{ 没有闭合都要报出明确的错误。
func TestVarTable_expandErrors(t *testing.T) {
	vars := newVarTable()
	vars.set("a", "1")
	cases := []struct{ in, want string }{
		{in: "x{{}}y", want: `未知变量 ""`},
		{in: "{{nope}}", want: `未知变量 "nope"`},
		{in: "ab{{a", want: "未闭合的 {{（位置 2）"},
	}
	for _, tc := range cases {
		if _, err := vars.expand(tc.in); err == nil || err.Error() != tc.want {
			t.Errorf("展开 %q: 期望错误 %q，实际 %v", tc.in, tc.want, err)
		}
	}
}

// TestVarTable_expandOK 变量出现在开头、中间、结尾和连续出现时都被替换，没有变量的文本原样返回。
func TestVarTable_expandOK(t *testing.T) {
	vars := newVarTable()
	vars.set("a", "1")
	vars.set("b", "22")
	cases := []struct{ in, want string }{
		{in: "plain", want: "plain"},
		{in: "{{a}}", want: "1"},
		{in: "{{a}}{{b}}", want: "122"},
		{in: "x{{a}}y{{b}}z", want: "x1y22z"},
	}
	for _, tc := range cases {
		if got, err := vars.expand(tc.in); err != nil || got != tc.want {
			t.Errorf("展开 %q: 期望 %q，实际 %q（%v）", tc.in, tc.want, got, err)
		}
	}
}

// TestVarTable_expandBytes 字节切片展开成功时返回替换后的内容，出错时把错误交给调用方，不能吞掉。
func TestVarTable_expandBytes(t *testing.T) {
	vars := newVarTable()
	vars.set("a", "1")
	got, err := vars.expandBytes([]byte("k={{a}}"))
	if err != nil || string(got) != "k=1" {
		t.Fatalf("成功路径: %q %v", got, err)
	}
	got, err = vars.expandBytes([]byte("k={{zz}}"))
	if err == nil || err.Error() != `未知变量 "zz"` || got != nil {
		t.Fatalf("失败路径: %q %v", got, err)
	}
}
