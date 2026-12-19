package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestConfigKeyEvidence 检查矩阵后两列。允许缺少效果证据，避免用无关测试填空。
// 每个非空引用只读一个测试文件，最多处理 184 行。
func TestConfigKeyEvidence(t *testing.T) {
	doc, err := os.ReadFile(repoFile("docs", "config-keys.md"))
	if err != nil {
		t.Fatal(err)
	}
	refs := keepColumns(doc)
	count := 0
	for key, cells := range refs {
		if strings.TrimSpace(cells[0]) == "" {
			t.Errorf("%s 缺少负责卡或范围说明", key)
		}
		if cells[1] == "" {
			continue
		}
		count++
		if err := checkEvidence(key, cells[1]); err != nil {
			t.Errorf("%s 的引用 %q 无效：%v", key, cells[1], err)
		}
	}
	t.Logf("配置键 %d 个，效果引用 %d 个，空白 %d 个", len(refs), count, len(refs)-count)
}

// checkEvidence 只接受仓库内测试文件中的顶层测试函数，防止把注释和同名方法当作用例。
func checkEvidence(key, ref string) error {
	path, name, ok := strings.Cut(strings.Trim(ref, "`"), ":")
	if !ok || !filepath.IsLocal(path) || !strings.HasSuffix(path, "_test.go") || !strings.HasPrefix(name, "Test") {
		return fmt.Errorf("应填写相对路径和测试名，格式为 文件_test.go:Test名称")
	}
	file, err := parser.ParseFile(token.NewFileSet(), repoFile(path), nil, parser.SkipObjectResolution)
	if err != nil {
		return err
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Name.Name != name || fn.Body == nil {
			continue
		}
		if !mentionsKey(fn.Body, key) {
			return fmt.Errorf("函数内没有对应的配置键，请核对引用")
		}
		return nil
	}
	return fmt.Errorf("找不到顶层函数 %s", name)
}

// mentionsKey 识别完整键、INI 赋值和分开设置的章节与键名，实际效果仍需人工核对断言。
func mentionsKey(body *ast.BlockStmt, key string) bool {
	section, field, ok := strings.Cut(key, ".")
	if !ok || section == "" || field == "" {
		return false
	}
	var hasSection, hasField bool
	for node := range ast.Preorder(body) {
		lit, ok := node.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			continue
		}
		value, err := strconv.Unquote(lit.Value)
		if err != nil {
			return false
		}
		if value == key {
			return true
		}
		hasSection = hasSection || value == section || strings.Contains(value, "["+section+"]")
		hasField = hasField || value == field || strings.HasPrefix(value, field+"=") || strings.Contains(value, "\n"+field+"=")
	}
	return hasSection && hasField
}

// TestInvalidConfigEvidence 防止不存在的路径、函数或张冠李戴的配置键重新进入矩阵。
func TestInvalidConfigEvidence(t *testing.T) {
	for _, ref := range []string{
		"../outside_test.go:TestServerStarted",
		"tools/genconfig/absent_test.go:TestMissing",
		"tools/genconfig/main_test.go:TestMissing",
		"tools/genconfig/main_test.go:TestConfigKeysDoc",
	} {
		if checkEvidence("hook.on_server_started", ref) == nil {
			t.Errorf("错误引用通过了检查：%s", ref)
		}
	}
}
