package golden

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeGolden 在临时目录下写入探针金样子目录与文件，便于隔离 readIn/loadIn 用例。
func writeGolden(t *testing.T, root, name, content string) string {
	t.Helper()
	dir := filepath.Join(root, "testdata", "golden", "probes")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name+".json")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestRegenCommand 覆盖金样名含下划线与不含下划线两种 record.sh 参数形式。
func TestRegenCommand(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		want string
	}{
		{"util_string", "tools/probes/record.sh util string"},
		{"util_string_split", "tools/probes/record.sh util string_split"},
		{"example_probe", "tools/probes/record.sh example probe"},
		{"example", "tools/probes/record.sh example"},
		{"single", "tools/probes/record.sh single"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := regenCommand(tc.name); got != tc.want {
				t.Fatalf("regenCommand(%q) = %q, want %q", tc.name, got, tc.want)
			}
		})
	}
}

// TestPathIn 断言 pathIn 返回带 .json 扩展名的绝对路径。
func TestPathIn(t *testing.T) {
	root := t.TempDir()
	got := pathIn(root, "util_string")
	want := filepath.Join(root, "testdata", "golden", "probes", "util_string.json")
	if got != want {
		t.Fatalf("pathIn = %q, want %q", got, want)
	}
	if !strings.HasSuffix(got, ".json") {
		t.Fatalf("路径应含 .json 扩展名: %q", got)
	}
}

// TestReadInMissing 金样不存在时错误须含说明与 RegenCommand。
func TestReadInMissing(t *testing.T) {
	root := t.TempDir()
	_, err := readIn(root, "read_fixture")
	if err == nil {
		t.Fatal("期望错误")
	}
	if !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("错误应说明不存在: %v", err)
	}
	wantCmd := regenCommand("read_fixture")
	if !strings.Contains(err.Error(), wantCmd) {
		t.Fatalf("错误应含重新生成命令 %q: %v", wantCmd, err)
	}
}

// TestReadInEmpty 空金样文件应报错。
func TestReadInEmpty(t *testing.T) {
	root := t.TempDir()
	writeGolden(t, root, "read_empty", "")
	_, err := readIn(root, "read_empty")
	if err == nil {
		t.Fatal("期望错误")
	}
	if !strings.Contains(err.Error(), "为空") {
		t.Fatalf("错误应说明为空: %v", err)
	}
}

// TestReadInNoTrailingNewline 末尾缺换行应报错。
func TestReadInNoTrailingNewline(t *testing.T) {
	root := t.TempDir()
	writeGolden(t, root, "read_nonl", `{"ok":true}`)
	_, err := readIn(root, "read_nonl")
	if err == nil {
		t.Fatal("期望错误")
	}
	if !strings.Contains(err.Error(), "换行") {
		t.Fatalf("错误应提示缺换行: %v", err)
	}
}

// TestReadInOK 正常金样应原样读回。
func TestReadInOK(t *testing.T) {
	root := t.TempDir()
	body := "{\n\t\"x\": 1\n}\n"
	writeGolden(t, root, "read_ok", body)
	data, err := readIn(root, "read_ok")
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != body {
		t.Fatalf("内容不匹配")
	}
}

// loadShape 用于 Load 测试的最小金样字段集合。
type loadShape struct {
	Probe string `json:"probe"`
}

// TestLoadInBadJSON 非法 JSON 的错误消息须含金样路径。
func TestLoadInBadJSON(t *testing.T) {
	root := t.TempDir()
	writeGolden(t, root, "load_badjson", "not json\n")
	var v loadShape
	err := loadIn(root, "load_badjson", &v)
	if err == nil {
		t.Fatal("期望错误")
	}
	if !strings.Contains(err.Error(), ".json") {
		t.Fatalf("错误应含金样路径: %v", err)
	}
}

// TestLoadInUnknownField DisallowUnknownFields 应对多余键报错。
func TestLoadInUnknownField(t *testing.T) {
	root := t.TempDir()
	writeGolden(t, root, "load_unknown", "{\n\t\"probe\": \"a/b\",\n\t\"extra\": 1\n}\n")
	var v loadShape
	if err := loadIn(root, "load_unknown", &v); err == nil {
		t.Fatal("期望 DisallowUnknownFields 报错")
	}
}

// TestLoadInTypeMismatch 字段类型不符应报错。
func TestLoadInTypeMismatch(t *testing.T) {
	root := t.TempDir()
	writeGolden(t, root, "load_type", "{\n\t\"probe\": 42\n}\n")
	var v loadShape
	if err := loadIn(root, "load_type", &v); err == nil {
		t.Fatal("期望类型错误")
	}
}

// TestLoadInTrailingData JSON 值之后的多余内容必须报错，防止探针误打多段 stdout。
func TestLoadInTrailingData(t *testing.T) {
	root := t.TempDir()
	cases := []struct {
		name    string
		content string
	}{
		{"second_object", "{\"probe\":\"a\"}\n{\"probe\":\"b\"}\n"},
		{"trailing_garbage", "{\"probe\":\"a\"}\nxyz\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			writeGolden(t, root, "trail_"+tc.name, tc.content)
			var v loadShape
			err := loadIn(root, "trail_"+tc.name, &v)
			if err == nil {
				t.Fatal("期望 trailing 数据报错")
			}
			msg := err.Error()
			if !strings.Contains(msg, "多余内容") {
				t.Fatalf("错误应说明多余内容: %v", err)
			}
			if !strings.Contains(msg, ".json") {
				t.Fatalf("错误应含金样路径: %v", err)
			}
			if strings.Contains(msg, "%!") {
				t.Fatalf("错误文本不应含格式占位符残留: %v", err)
			}
		})
	}
}

// TestLoadInOK 合法金样应解析成功。
func TestLoadInOK(t *testing.T) {
	root := t.TempDir()
	writeGolden(t, root, "load_ok", "{\n\t\"probe\": \"example/probe\"\n}\n")
	var v loadShape
	if err := loadIn(root, "load_ok", &v); err != nil {
		t.Fatal(err)
	}
	if v.Probe != "example/probe" {
		t.Fatalf("probe = %q", v.Probe)
	}
}

// TestHexEmpty 空串应返回空切片且无错误。
func TestHexEmpty(t *testing.T) {
	got, err := Hex("")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("期望空切片，得到 %v", got)
	}
}

// TestHexOddLength 奇数长度应报错。
func TestHexOddLength(t *testing.T) {
	if _, err := Hex("abc"); err == nil {
		t.Fatal("期望错误")
	}
}

// TestHexUppercase 大写十六进制应拒绝。
func TestHexUppercase(t *testing.T) {
	if _, err := Hex("AB"); err == nil {
		t.Fatal("期望拒绝大写")
	}
}

// TestHexIllegalChar 非十六进制字符应报错。
func TestHexIllegalChar(t *testing.T) {
	if _, err := Hex("gg"); err == nil {
		t.Fatal("期望错误")
	}
}

// TestHexOK 正常小写 hex 应解码为字节。
func TestHexOK(t *testing.T) {
	got, err := Hex("616263")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "abc" {
		t.Fatalf("得到 %q", got)
	}
}

// TestRoot 确认 Root 指向含 go.mod 的仓库根。
func TestRoot(t *testing.T) {
	root := Root()
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("Root=%q 下找不到 go.mod: %v", root, err)
	}
}

// TestRoot_independentOfCwd 切换工作目录后 Root 仍指向仓库根，不依赖进程的 cwd。
func TestRoot_independentOfCwd(t *testing.T) {
	rootBefore := Root()
	t.Chdir(t.TempDir())
	rootAfter := Root()
	if _, err := os.Stat(filepath.Join(rootAfter, "go.mod")); err != nil {
		t.Fatalf("chdir 后 Root=%q 下找不到 go.mod: %v", rootAfter, err)
	}
	if rootAfter != rootBefore {
		t.Fatalf("chdir 后 Root 变化: %q -> %q", rootBefore, rootAfter)
	}
}

// TestPathExport 导出 Path 与 pathIn(Root(), name) 一致且含扩展名。
func TestPathExport(t *testing.T) {
	got := Path("util_string")
	want := pathIn(Root(), "util_string")
	if got != want {
		t.Fatalf("Path = %q, want %q", got, want)
	}
}

// TestReadLoadExport 导出 Read/Load 委托 readIn/loadIn 且行为与内部函数一致。
func TestReadLoadExport(t *testing.T) {
	name := "example"
	data, err := Read(name)
	if err != nil {
		t.Fatalf("Read(example): %v", err)
	}
	dataIn, err := readIn(Root(), name)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != string(dataIn) {
		t.Fatal("Read 与 readIn 结果不一致")
	}

	var v1, v2 struct {
		SplitResult      []string `json:"split_result"`
		StrToLowerResult string   `json:"str_to_lower_result"`
		TrimResult       string   `json:"trim_result"`
	}
	if err := Load(name, &v1); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if err := loadIn(Root(), name, &v2); err != nil {
		t.Fatal(err)
	}
	if len(v1.SplitResult) != len(v2.SplitResult) {
		t.Fatal("Load 与 loadIn 解析不一致")
	}
}
