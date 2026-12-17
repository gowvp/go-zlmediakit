package example

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// goldenPath 返回示例探针金样路径；与仓库根相对固定，避免依赖工作目录。
func goldenPath(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("无法解析测试源文件路径")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", ".."))
	return filepath.Join(root, "testdata", "golden", "probes", "example.json")
}

// probeGolden 描述 example 探针输出的 JSON 形状，字段名与探针一致。
type probeGolden struct {
	SplitResult      []string `json:"split_result"`
	StrToLowerResult string   `json:"str_to_lower_result"`
	TrimResult       string   `json:"trim_result"`
}

// TestExampleProbeGolden 读取金样并校验结构与探针约定一致。
func TestExampleProbeGolden(t *testing.T) {
	path := goldenPath(t)
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			t.Fatalf(
				"金样不存在: %s\n请用 Docker 运行探针重新生成（需先 tools/builder/build.sh compile）：\n  tools/probes/run.sh tools/probes/example/native/probe.cpp > %s",
				path,
				path,
			)
		}
		t.Fatalf("读取金样失败: %v", err)
	}
	if len(data) == 0 {
		t.Fatalf("金样为空: %s", path)
	}
	if data[len(data)-1] != '\n' {
		t.Fatalf("金样末尾缺少换行: %s", path)
	}

	var g probeGolden
	if err := json.Unmarshal(data, &g); err != nil {
		t.Fatalf("解析金样 JSON 失败: %v", err)
	}
	if len(g.SplitResult) != 3 {
		t.Fatalf("split_result 长度应为 3，得到 %d", len(g.SplitResult))
	}
	if g.StrToLowerResult != "hello_rtsp" {
		t.Fatalf("str_to_lower_result 不匹配: %q", g.StrToLowerResult)
	}
	if g.TrimResult != "Alpha,Beta,Gamma" {
		t.Fatalf("trim_result 不匹配: %q", g.TrimResult)
	}
}
