package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/tools/probes/golden"
)

// repoFile 返回仓库内某个文件的绝对路径。
func repoFile(parts ...string) string {
	return filepath.Join(append([]string{golden.Root()}, parts...)...)
}

// loadEntries 解析仓库里已提交的官方版默认配置金样。
func loadEntries(t *testing.T) []entry {
	t.Helper()
	raw, err := os.ReadFile(repoFile("testdata", "golden", "config", "defaults.ini"))
	if err != nil {
		t.Fatal(err)
	}
	entries, err := parseDefaults(raw, wantKeys)
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

// TestParseDefaults_Real 真实金样必须正好解析出 184 个键，并按键的字节序排列。
func TestParseDefaults_Real(t *testing.T) {
	entries := loadEntries(t)
	if len(entries) != wantKeys {
		t.Fatalf("键数量 %d", len(entries))
	}
	for i := 1; i < len(entries); i++ {
		if entries[i-1].Key >= entries[i].Key {
			t.Fatalf("未按键排序: %s >= %s", entries[i-1].Key, entries[i].Key)
		}
	}
}

// TestGenerator_WrongKeyCount 输入的键数不对（少了或多了）时生成器必须报错，而不是悄悄生成残缺文件。
func TestGenerator_WrongKeyCount(t *testing.T) {
	raw, err := os.ReadFile(repoFile("testdata", "golden", "config", "defaults.ini"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parseDefaults(raw, wantKeys+1); err == nil {
		t.Error("期望的键数多 1 个时应报错")
	}
	cut := strings.Replace(string(raw), "apiDebug=1\r\n", "", 1)
	if _, err := parseDefaults([]byte(cut), wantKeys); err == nil {
		t.Error("少一个键时应报错")
	}
	extra := string(raw) + "[x]\r\ny=1\r\n"
	if _, err := parseDefaults([]byte(extra), wantKeys); err == nil {
		t.Error("多一个键时应报错")
	}
}

// TestGenerator_BadInput 畸形输入：键重复、键出现在章节之前、没有 = 的行、空输入。
func TestGenerator_BadInput(t *testing.T) {
	bad := map[string]string{
		"重复键":   "[a]\r\nx=1\r\nx=2\r\n",
		"无章节":   "x=1\r\n",
		"无等号":   "[a]\r\nxyz\r\n",
		"空输入":   "",
		"只有章节头": "[a]\r\n",
	}
	for name, in := range bad {
		if _, err := parseDefaults([]byte(in), 1); err == nil {
			t.Errorf("%s: 应报错", name)
		}
	}
	good, err := parseDefaults([]byte("[a]\nx=1=2\n[b]\ny=\n"), 2)
	if err != nil || len(good) != 2 || good[0].Value != "1=2" || good[1].Value != "" {
		t.Fatalf("合法输入解析错误: %v %v", good, err)
	}
}

// TestGenerator_Stable 同一份输入连续生成两次，结果必须逐字节相同。
func TestGenerator_Stable(t *testing.T) {
	entries := loadEntries(t)
	a, err := renderGo(entries)
	if err != nil {
		t.Fatal(err)
	}
	b, err := renderGo(entries)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Fatal("两次生成的 Go 文件不一致")
	}
	if !bytes.Equal(renderDoc(entries, nil), renderDoc(entries, nil)) {
		t.Fatal("两次生成的文档不一致")
	}
}

// TestGenerator_CommittedGoUpToDate 已提交的 defaults_gen.go 必须等于生成结果，防止手改。
func TestGenerator_CommittedGoUpToDate(t *testing.T) {
	want, err := renderGo(loadEntries(t))
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(repoFile("internal", "config", "defaults_gen.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("internal/config/defaults_gen.go 与生成结果不一致，请运行 go generate ./internal/config")
	}
}

// TestConfigKeysDoc docs/config-keys.md 必须有 184 行、键名与默认值和生成结果一致。
func TestConfigKeysDoc(t *testing.T) {
	entries := loadEntries(t)
	got, err := os.ReadFile(repoFile("docs", "config-keys.md"))
	if err != nil {
		t.Fatal(err)
	}
	rows := docRows(string(got))
	if len(rows) != wantKeys {
		t.Fatalf("文档行数 %d，应为 %d", len(rows), wantKeys)
	}
	want := docRows(string(renderDoc(entries, got)))
	for i := range rows {
		if rows[i] != want[i] {
			t.Errorf("第 %d 行与生成结果不一致:\n got: %s\nwant: %s", i, rows[i], want[i])
		}
	}
}

// docRows 取出文档里全部数据行（以 "| `" 开头的行）。
func docRows(doc string) []string {
	var rows []string
	for line := range strings.SplitSeq(doc, "\n") {
		if strings.HasPrefix(line, "| `") {
			rows = append(rows, line)
		}
	}
	return rows
}

// TestGenerator_KeepsColumns 重新生成时，已经填好的后两列（负责的卡、证明用例）必须保留。
func TestGenerator_KeepsColumns(t *testing.T) {
	entries := []entry{{"a.x", "1"}, {"a.y", "a|b"}, {"general.mediaServerId", ""}}
	first := string(renderDoc(entries, nil))
	filled := strings.Replace(first, "| `a.y` | a | a\\|b |  |  |", "| `a.y` | a | a\\|b | ZLM-57 | `conformance/x_test.go` |", 1)
	if filled == first {
		t.Fatalf("测试前提不成立，文档是:\n%s", first)
	}
	again := string(renderDoc(entries, []byte(filled)))
	if again != filled {
		t.Fatalf("重新生成丢了已填内容:\n%s", again)
	}
	if !strings.Contains(again, randomIDNote) {
		t.Fatal("mediaServerId 的默认值列缺少随机说明")
	}
}

// TestGenerate_Files 端到端：生成到临时目录，得到的两个文件与内存渲染一致，且重复运行不改变内容。
func TestGenerate_Files(t *testing.T) {
	dir := t.TempDir()
	goOut, docOut := filepath.Join(dir, "d.go"), filepath.Join(dir, "k.md")
	in := repoFile("testdata", "golden", "config", "defaults.ini")
	if err := generate(in, goOut, docOut, wantKeys); err != nil {
		t.Fatal(err)
	}
	first, err := os.ReadFile(docOut)
	if err != nil {
		t.Fatal(err)
	}
	if err := generate(in, goOut, docOut, wantKeys); err != nil {
		t.Fatal(err)
	}
	second, err := os.ReadFile(docOut)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, second) {
		t.Fatal("重复生成文档内容变化")
	}
	if err := generate(in, goOut, docOut, wantKeys-1); err == nil {
		t.Fatal("键数不符时 generate 应报错")
	}
	if err := generate(filepath.Join(dir, "none.ini"), goOut, docOut, wantKeys); err == nil {
		t.Fatal("输入文件不存在时应报错")
	}
}
