package repoguard

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/tools/lintfuncs"
)

const (
	// wantReadmeItems 是 README 功能清单的总项数；清单增减时必须同步改这里。
	wantReadmeItems = 333
	// wantLicenseSHA256 是 LICENSE 的 sha256；许可证不允许改动。
	wantLicenseSHA256 = "bd9ede5e8ccf443026935ef8a2042c06cb7aa8d4e03722be53eb8dffd730bbd5"
)

// skipWalkDirs 是扫描全仓文件时跳过的目录：临时文件、git 内部文件和夹具不属于被检查的内容。
var skipWalkDirs = []string{".git", "tmp", "testdata"}

// readRepoFile 读取仓库根下的文件，读不到直接让测试失败。
func readRepoFile(t *testing.T, root, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, rel))
	if err != nil {
		t.Fatalf("读取 %s 失败: %v", rel, err)
	}
	return string(data)
}

// repoRoot 返回仓库根目录，找不到直接让测试失败。
func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := RepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// report 把问题列表逐条报告出来，有问题就让测试失败。
func report(t *testing.T, problems []string) {
	t.Helper()
	for _, p := range problems {
		t.Error(p)
	}
}

// walkFiles 遍历仓库里满足 match 的文件（跳过 skipWalkDirs），对每个文件调用 fn。
func walkFiles(t *testing.T, root string, match func(rel string) bool, fn func(rel string)) {
	t.Helper()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && slices.Contains(skipWalkDirs, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if rel = filepath.ToSlash(rel); match(rel) {
			fn(rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestRepo_lintfuncs 全仓 Go 代码（含测试文件）都要满足 lintfuncs 的规则。
func TestRepo_lintfuncs(t *testing.T) {
	findings, err := lintfuncs.CheckPaths(repoRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range findings {
		t.Error(f)
	}
}

// TestRepo_readme README 功能清单：格式固定、编号唯一、总数 333、已勾选项的测试路径存在。
func TestRepo_readme(t *testing.T) {
	root := repoRoot(t)
	items, problems := ParseReadme(readRepoFile(t, root, "README.md"))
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
	items, problems := ParseReadme(readRepoFile(t, root, "README.md"))
	report(t, problems)
	report(t, CheckRoadmap(items, readRepoFile(t, root, "docs/roadmap.md")))
}

// TestRepo_roadmapProgress docs/roadmap.md 的「当前进度」表和两句统计话必须与 README 实际勾选数一致，
// 勾选一项后忘记改路线图数字会直接变红。
func TestRepo_roadmapProgress(t *testing.T) {
	root := repoRoot(t)
	items, problems := ParseReadme(readRepoFile(t, root, "README.md"))
	report(t, problems)
	report(t, CheckRoadmapProgress(items, readRepoFile(t, root, "docs/roadmap.md")))
}

// TestRepo_forbiddenWords README、docs/ 下的文档和全仓 Go 注释里不得出现禁用口径。
func TestRepo_forbiddenWords(t *testing.T) {
	root := repoRoot(t)
	isDoc := func(rel string) bool {
		return rel == "README.md" || (strings.HasPrefix(rel, "docs/") && strings.HasSuffix(rel, ".md"))
	}
	walkFiles(t, root, isDoc, func(rel string) {
		report(t, CheckForbiddenWords(rel, readRepoFile(t, root, rel)))
	})
	walkFiles(t, root, func(rel string) bool { return strings.HasSuffix(rel, ".go") }, func(rel string) {
		problems, err := CheckGoComments(rel, []byte(readRepoFile(t, root, rel)))
		if err != nil {
			t.Errorf("%s 解析失败: %v", rel, err)
		}
		report(t, problems)
	})
}

// TestRepo_noNoticeAndLicense 仓库里不能有 NOTICE 文件，LICENSE 不能被改。
func TestRepo_noNoticeAndLicense(t *testing.T) {
	root := repoRoot(t)
	found, err := FindNotice(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range found {
		t.Errorf("不允许出现 NOTICE 文件: %s", f)
	}
	report(t, CheckLicense([]byte(readRepoFile(t, root, "LICENSE")), wantLicenseSHA256))
}

// TestRepo_crossBuild 全仓 Go 包必须能为每个交付平台构建通过（AGENTS.md 第 7 节）。
// 「本机能编译、Linux 编不过」这类问题只有交叉编译才暴露，所以放进每次 go test ./... 里自动检查，
// 不靠人记得手工跑。各平台并行构建；同包的 TestRepo_lintfuncs 会读全仓 .go 文件，所以改任何 .go 文件
// 都会让这个包的测试缓存失效，不会拿到过期的通过结果。
func TestRepo_crossBuild(t *testing.T) {
	root := repoRoot(t)
	patterns, err := PackagePatterns(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range DeliveryTargets {
		t.Run(strings.ReplaceAll(target.String(), "/", "_"), func(t *testing.T) {
			t.Parallel()
			problems, err := CrossBuild(root, target, patterns...)
			if err != nil {
				t.Fatal(err)
			}
			report(t, problems)
		})
	}
}
