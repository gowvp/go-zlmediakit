package apidiff

import (
	"os"
	"testing"
)

// testFilePerm 是测试里写临时文件用的权限。
const testFilePerm = 0o644

// writeFile 把文本写进文件，测试里用来造输入。
func writeFile(path, text string) error {
	return os.WriteFile(path, []byte(text), testFilePerm)
}

// casesOf 生成接口的用例，失败就让测试终止。
func casesOf(t *testing.T, a API) []Case {
	t.Helper()
	cs, err := a.Cases()
	if err != nil {
		t.Fatalf("生成用例: %v", err)
	}
	return cs
}

// caseNamed 在用例列表里按名字找一条，找不到就让测试终止。
func caseNamed(t *testing.T, cs []Case, name string) Case {
	t.Helper()
	for _, c := range cs {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("没有用例 %q", name)
	return Case{}
}

// namesOf 返回用例名列表。
func namesOf(cs []Case) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = c.Name
	}
	return out
}
