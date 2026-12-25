//go:build doccheck

package repoguard

import (
	"os"
	"path/filepath"
	"testing"
)

// wantReadmeItems 是功能清单的预期总数，用来发现漏项。
const wantReadmeItems = 333

// TestRepo_readme CHANGELOG 功能清单：格式固定、编号唯一、总数 333、已勾选项的测试路径存在。
func TestRepo_readme(t *testing.T) {
	root := repoRoot(t)
	items, problems := ParseReadme(readRepoFile(t, root, "CHANGELOG.md"))
	report(t, problems)
	exists := func(p string) bool {
		_, err := os.Stat(filepath.Join(root, filepath.FromSlash(p)))
		return err == nil
	}
	report(t, CheckReadmeItems(items, wantReadmeItems, exists))
}

// TestRepo_roadmap docs/roadmap.md：每个清单编号恰好落在 M0–M6、M8 的一个里，M7 是验收行。
func TestRepo_roadmap(t *testing.T) {
	root := repoRoot(t)
	items, problems := ParseReadme(readRepoFile(t, root, "CHANGELOG.md"))
	report(t, problems)
	report(t, CheckRoadmap(items, readRepoFile(t, root, "docs/roadmap.md")))
}

// TestRepo_roadmapProgress docs/roadmap.md 的「当前进度」表和两句统计话必须与 CHANGELOG 实际勾选数一致，
// 勾选一项后忘记改路线图数字会直接变红。
func TestRepo_roadmapProgress(t *testing.T) {
	root := repoRoot(t)
	items, problems := ParseReadme(readRepoFile(t, root, "CHANGELOG.md"))
	report(t, problems)
	report(t, CheckRoadmapProgress(items, readRepoFile(t, root, "docs/roadmap.md")))
}

// TestRepo_readmeWords 检查 README 与 CHANGELOG 的用词，避免文案改动影响代码测试。
func TestRepo_readmeWords(t *testing.T) {
	root := repoRoot(t)
	for _, name := range []string{"README.md", "CHANGELOG.md"} {
		report(t, CheckForbiddenWords(name, readRepoFile(t, root, name)))
	}
}
