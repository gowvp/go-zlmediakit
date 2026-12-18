package apidiff

import "testing"

// TestIsNotImplemented 验证「待实现」占位响应的识别：code 必须是 -1 并且 msg 以约定文字开头；
// 官方版自己的 -1 错误、别的 code、文字只是被引用、不是 JSON、缺字段都不算。
func TestIsNotImplemented(t *testing.T) {
	cases := []struct {
		name string
		body string
		want bool
	}{
		{"紧凑 JSON", `{"code":-1,"msg":"go-zlm: not implemented yet: /index/api/getMediaList"}`, true},
		{"jsoncpp 风格", "{\n\t\"code\" : -1,\n\t\"msg\" : \"go-zlm: not implemented yet: /index/api/x\"\n}\n", true},
		{"只有前缀", `{"code":-1,"msg":"go-zlm: not implemented yet"}`, true},
		{"官方版的 -1 错误", `{"code":-1,"msg":"stream not found"}`, false},
		{"code 不是 -1", `{"code":0,"msg":"go-zlm: not implemented yet: /x"}`, false},
		{"文字被引用在别处", `{"code":-1,"msg":"error: go-zlm: not implemented yet: /x"}`, false},
		{"缺 code", `{"msg":"go-zlm: not implemented yet: /x"}`, false},
		{"code 是字符串", `{"code":"-1","msg":"go-zlm: not implemented yet: /x"}`, false},
		{"不是 JSON", `go-zlm: not implemented yet`, false},
		{"空体", ``, false},
		{"数组", `[{"code":-1}]`, false},
	}
	for _, c := range cases {
		if got := IsNotImplemented([]byte(c.body)); got != c.want {
			t.Errorf("%s: IsNotImplemented = %t，期望 %t", c.name, got, c.want)
		}
	}
}
