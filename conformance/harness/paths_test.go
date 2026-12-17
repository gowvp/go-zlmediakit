package harness

import (
	"path/filepath"
	"strings"
	"testing"
)

// TestGoldenPathUnder 金样路径是 <根>/testdata/golden/<包>/<名>.json；
// 名字 1 到 200 个字节、包路径不超过 200 个字节都合法，超出一个字节就报错并带上原值。
func TestGoldenPathUnder(t *testing.T) {
	root := filepath.Join("r", "oot")
	cases := []struct {
		name, pkg, caseName string
		want                string // 期望的路径；空表示应当报错
		wantErr             string
	}{
		{"普通", "conformance", "TestA", filepath.Join(root, "testdata", "golden", "conformance", "TestA.json"), ""},
		{"多级包路径", "a/b", "TestA", filepath.Join(root, "testdata", "golden", "a", "b", "TestA.json"), ""},
		{"包路径为空", "", "TestA", filepath.Join(root, "testdata", "golden", "TestA.json"), ""},
		{"名字 1 个字节", "p", "x", filepath.Join(root, "testdata", "golden", "p", "x.json"), ""},
		{"名字 200 个字节", "p", strings.Repeat("n", 200), filepath.Join(root, "testdata", "golden", "p", strings.Repeat("n", 200)+".json"), ""},
		{"名字 201 个字节", "p", strings.Repeat("n", 201), "", "金样名无效"},
		{"名字为空", "p", "", "", "金样名无效"},
		{"包路径 200 个字节", strings.Repeat("p", 200), "x", filepath.Join(root, "testdata", "golden", strings.Repeat("p", 200), "x.json"), ""},
		{"包路径 201 个字节", strings.Repeat("p", 201), "x", "", "金样包路径过长"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := goldenPathUnder(root, c.pkg, c.caseName)
			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("错误 = %v，期望含 %q", err, c.wantErr)
				}
				return
			}
			if err != nil || got != c.want {
				t.Fatalf("got=%q err=%v，期望 %q", got, err, c.want)
			}
		})
	}
}

// TestGoldenPath 对当前模块算出的路径落在仓库根目录的 testdata/golden 下。
func TestGoldenPath(t *testing.T) {
	want := filepath.Join(ModuleRoot(t), "testdata", "golden", "conformance", "TestX.json")
	if got := GoldenPath(t, "conformance", "TestX"); got != want {
		t.Fatalf("got=%q want=%q", got, want)
	}
}
