package harness

import (
	"cmp"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// maxPendingRemoveWhenChars 是 PendingGo 的「去掉标记的条件」最多允许的字符数（按字符算，不是按字节）。
const maxPendingRemoveWhenChars = 200

// pendingCallName 是静态扫描时认的函数名；只认 `包名.PendingGo(...)` 这种从别的包调用的写法，
// harness 包自己的测试直接调用 PendingGo 来测试它本身，不算真正的待实现标记。
const pendingCallName = "PendingGo"

// pendingCardRe 是卡片编号的格式：ZLM- 后面跟不以 0 开头的正整数。
var pendingCardRe = regexp.MustCompile(`^ZLM-[1-9][0-9]*$`)

// PendingCall 是静态扫描到的一个 PendingGo 调用点：文件（相对模块根目录，用 / 分隔）、行号、卡片编号、去掉标记的条件。
type PendingCall struct {
	File       string
	Line       int
	Card       string
	RemoveWhen string
}

// validatePending 检查 PendingGo 的两个参数：卡片编号必须形如 ZLM-12；
// 去掉标记的条件不能是空白，最多 maxPendingRemoveWhenChars 个字符。
// 运行时的 PendingGo 和静态扫描共用它，保证两边的规则不会不一致。
func validatePending(card, removeWhen string) error {
	if !pendingCardRe.MatchString(card) {
		return fmt.Errorf("卡片编号 %q 不合法，必须形如 ZLM-12", card)
	}
	if strings.TrimSpace(removeWhen) == "" {
		return errors.New("去掉标记的条件不能为空")
	}
	if n := utf8.RuneCountInString(removeWhen); n > maxPendingRemoveWhenChars {
		return fmt.Errorf("去掉标记的条件有 %d 个字符，超过 %d 个字符的上限", n, maxPendingRemoveWhenChars)
	}
	return nil
}

// PendingGo 在 ZLM_TARGET=go 时跳过用例并写明负责的卡片和去掉标记的条件；对官方版（oracle）什么都不做。
// 参数不合法时直接让用例失败，避免带着残缺标记合入。
func PendingGo(t TB, card, removeWhen string) {
	t.Helper()
	if err := validatePending(card, removeWhen); err != nil {
		t.Fatalf("PendingGo 参数不合法: %v", err)
	}
	target, err := TargetFromEnv()
	if err != nil {
		t.Fatalf("%v", err)
	}
	if target == TargetGo {
		t.Skip(fmt.Sprintf("Go 版待实现 (%s): %s", card, removeWhen))
	}
}

// ListPendingGoCalls 扫描 conformance 目录下所有测试文件里的 PendingGo 调用，
// 按卡片编号（数字大小）、文件、行号排序返回；写法不合规的调用（参数个数不对、不是字符串字面量、
// 卡片编号或条件不合法）记入 bad，每条带文件和行号。
func ListPendingGoCalls(moduleRoot string) (calls []PendingCall, bad []string, err error) {
	if moduleRoot == "" {
		return nil, nil, errors.New("模块根目录不能为空")
	}
	files, err := listConformanceTestFiles(moduleRoot)
	if err != nil {
		return nil, nil, err
	}
	fset := token.NewFileSet()
	for _, file := range files {
		rel, err := filepath.Rel(moduleRoot, file)
		if err != nil {
			return nil, nil, err
		}
		c, b, err := scanPendingGoInFile(fset, file, filepath.ToSlash(rel))
		if err != nil {
			return nil, nil, err
		}
		calls = append(calls, c...)
		bad = append(bad, b...)
	}
	slices.SortFunc(calls, func(a, b PendingCall) int {
		return cmp.Or(compareCard(a.Card, b.Card), strings.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line))
	})
	return calls, bad, nil
}

// listConformanceTestFiles 列出模块根目录下 conformance 目录里所有 _test.go 文件的路径。
func listConformanceTestFiles(moduleRoot string) ([]string, error) {
	var files []string
	err := filepath.WalkDir(filepath.Join(moduleRoot, "conformance"), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(d.Name(), "_test.go") {
			files = append(files, path)
		}
		return nil
	})
	return files, err
}

// compareCard 按数字大小比较两个已通过格式校验的 ZLM-N 卡片编号：编号没有前导零，位数多的更大，位数相同再按字典序比较，
// 这样不用把数字解析成整数，也就没有解析失败的情况。
func compareCard(a, b string) int {
	a, b = strings.TrimPrefix(a, "ZLM-"), strings.TrimPrefix(b, "ZLM-")
	return cmp.Or(cmp.Compare(len(a), len(b)), strings.Compare(a, b))
}

// scanPendingGoInFile 解析单个测试文件里的 `包名.PendingGo(t, 卡片, 条件)` 调用；
// path 是解析用的真实路径，rel 是记入结果的相对路径。
func scanPendingGoInFile(fset *token.FileSet, path, rel string) (calls []PendingCall, bad []string, err error) {
	f, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		return nil, nil, err
	}
	ast.Inspect(f, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok && isPendingGoCall(call) {
			line := fset.Position(call.Pos()).Line
			if pc, problem := parsePendingCall(call); problem != "" {
				bad = append(bad, fmt.Sprintf("%s:%d: %s", rel, line, problem))
			} else {
				pc.File, pc.Line = rel, line
				calls = append(calls, pc)
			}
		}
		return true
	})
	return calls, bad, nil
}

// isPendingGoCall 判断调用表达式是不是 `包名.PendingGo(...)`。
func isPendingGoCall(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == pendingCallName
}

// parsePendingCall 从调用的参数里取出卡片编号和条件并校验；写法不合规时返回问题描述。
func parsePendingCall(call *ast.CallExpr) (PendingCall, string) {
	if len(call.Args) != 3 {
		return PendingCall{}, fmt.Sprintf("PendingGo 需要 3 个参数（t、卡片编号、条件），实际 %d 个", len(call.Args))
	}
	card, cardOK := stringLit(call.Args[1])
	removeWhen, whenOK := stringLit(call.Args[2])
	if !cardOK || !whenOK {
		return PendingCall{}, "卡片编号和条件必须是字符串字面量"
	}
	if err := validatePending(card, removeWhen); err != nil {
		return PendingCall{}, err.Error()
	}
	return PendingCall{Card: card, RemoveWhen: removeWhen}, ""
}

// stringLit 读取 AST 字符串字面量的解码值；不是字符串字面量或解码失败时返回 false。
func stringLit(e ast.Expr) (string, bool) {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(lit.Value)
	return s, err == nil
}
