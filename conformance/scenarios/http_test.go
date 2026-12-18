package scenarios

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// TestScenarioNamesAreUnique 用例名既是金样文件名也是黑盒测试函数名，必须唯一且符合命名约定。
func TestScenarioNamesAreUnique(t *testing.T) {
	seen := map[string]bool{}
	for _, name := range Names() {
		if seen[name] {
			t.Errorf("用例名重复: %s", name)
		}
		seen[name] = true
		if !strings.HasPrefix(name, "TestHTTP_") && !strings.HasPrefix(name, "TestWS_") {
			t.Errorf("用例名 %q 不是 TestHTTP_ 或 TestWS_ 开头", name)
		}
		if _, ok := Find(name); !ok {
			t.Errorf("Find(%q) 找不到", name)
		}
	}
	if _, ok := Find("TestNope"); ok {
		t.Error("不存在的名字不应找到")
	}
}

// TestEveryScenarioHasBlackBoxEntryAndGolden 每个用例都要有黑盒入口（conformance 里调用 scenarios.Run）和官方版金样。
func TestEveryScenarioHasBlackBoxEntryAndGolden(t *testing.T) {
	root := harness.ModuleRoot(t)
	var src strings.Builder
	for _, f := range []string{"http_test.go", "ws_test.go"} {
		b, err := os.ReadFile(filepath.Join(root, "conformance", f))
		if err != nil {
			t.Fatal(err)
		}
		src.Write(b)
	}
	for _, name := range Names() {
		call := regexp.MustCompile(`func ` + name + `\(t \*testing\.T\) \{\n(?:.*\n)*?\tscenarios\.Run\(t, "` + name + `"\)`)
		if !call.MatchString(src.String()) {
			t.Errorf("conformance 里没有调用 scenarios.Run 的 %s", name)
		}
		if _, err := os.Stat(filepath.Join(root, "testdata", "golden", "conformance", name+".json")); err != nil {
			t.Errorf("%s 缺少官方版金样: %v", name, err)
		}
	}
}
