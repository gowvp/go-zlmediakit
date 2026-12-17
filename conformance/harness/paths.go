package harness

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

const (
	// maxGoldenNameLen 是金样名（用例名）的最大字节数，防止超长文件名在某些文件系统上建不出来。
	maxGoldenNameLen = 200

	// maxGoldenPackageLen 是金样所在子目录（包相对路径）的最大字节数。
	maxGoldenPackageLen = 200
)

// ModuleRoot 向上查找包含 go.mod 的目录，作为仓库根路径；测试与 harness 都从这里定位 conf/、testdata/。
func ModuleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("获取工作目录失败: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("未找到 go.mod，请从模块内运行测试")
		}
		dir = parent
	}
}

// GoldenPath 返回某个用例金样 JSON 的绝对路径，目录规则为 testdata/golden/<包相对路径>/<name>.json。
func GoldenPath(t *testing.T, packageRel, name string) string {
	t.Helper()
	path, err := goldenPathUnder(ModuleRoot(t), packageRel, name)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

// goldenPathUnder 返回 root 下某个用例金样 JSON 的路径；用例名为空或超过 maxGoldenNameLen、
// 包路径超过 maxGoldenPackageLen 时返回错误。拆成不依赖 *testing.T 的函数，是为了能直接测试这两条边界。
func goldenPathUnder(root, packageRel, name string) (string, error) {
	if len(name) == 0 || len(name) > maxGoldenNameLen {
		return "", fmt.Errorf("金样名无效: %q", name)
	}
	if len(packageRel) > maxGoldenPackageLen {
		return "", fmt.Errorf("金样包路径过长: %q", packageRel)
	}
	return filepath.Join(root, "testdata", "golden", packageRel, name+".json"), nil
}
