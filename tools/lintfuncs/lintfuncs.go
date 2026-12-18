// Package lintfuncs 检查 Go 源码是否遵守 AGENTS.md 里能用机器判断的写作规矩：
//  1. 每个函数和方法（含 _test.go 里的）都要有注释，且注释里含中文；
//  2. 函数体不超过 40 行，注释里写了「允许超长：<原因>」时放行；
//  3. 不能把调用结果的最后一个返回值赋给 _，行尾写了「// 尽力清理：<原因>」时放行。
//
// 它用 go/parser 解析语法树来判断，不靠正则猜测；既能当库用（repoguard 测试），
// 也有命令行入口 tools/lintfuncs/cmd/lintfuncs。
package lintfuncs

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
)

const (
	// RuleMissingComment 表示函数没有注释，或注释里没有中文。
	RuleMissingComment = "missing-comment"
	// RuleFuncTooLong 表示函数体超过 maxFuncLines 行且没有写明超长原因。
	RuleFuncTooLong = "func-too-long"
	// RuleDiscardError 表示把调用结果的最后一个返回值赋给了 _，且没有写明原因。
	RuleDiscardError = "discard-error"

	// maxFuncLines 是单个函数允许的最大行数，含签名行和右花括号行。
	maxFuncLines = 40
	// longFuncMarker 写在函数注释里，冒号后面必须跟超长的原因。
	longFuncMarker = "允许超长："
	// bestEffortMarker 写在语句行尾的 // 注释里，冒号后面必须跟原因。
	bestEffortMarker = "尽力清理："
)

// skipDirs 是遍历目录时跳过的目录名：夹具、临时文件和 git 内部文件不属于被检查的代码。
// 只在遍历途中遇到时才跳过；把它们直接当作根传入时仍会检查（夹具测试需要）。
var skipDirs = []string{"testdata", "tmp", ".git"}

// nonErrorCalls 是最后一个返回值不是 error 的常见标准库函数（返回的是 bool 或位置），
// 丢弃它们的最后一个返回值不算丢弃错误。
var nonErrorCalls = []string{
	"strings.Cut", "strings.CutPrefix", "strings.CutSuffix",
	"bytes.Cut", "bytes.CutPrefix", "bytes.CutSuffix",
	"slices.BinarySearch", "slices.BinarySearchFunc", "sort.Find",
}

// Finding 是一条违规记录。
type Finding struct {
	File    string
	Line    int
	Rule    string
	Message string
}

// String 输出「文件:行 规则 说明」，命令行和测试都用这个格式，方便直接跳转到出问题的位置。
func (f Finding) String() string {
	return fmt.Sprintf("%s:%d %s %s", f.File, f.Line, f.Rule, f.Message)
}

// CheckPaths 检查若干个文件或目录。目录会递归遍历其中的 .go 文件（跳过 skipDirs）；
// 路径不存在、文件解析失败都作为错误返回，避免拼错路径时被当成「没有问题」。
func CheckPaths(paths ...string) ([]Finding, error) {
	var all []Finding
	for _, root := range paths {
		info, err := os.Stat(root)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			one, err := checkFile(root)
			if err != nil {
				return nil, err
			}
			all = append(all, one...)
			continue
		}
		found, err := checkDir(root)
		if err != nil {
			return nil, err
		}
		all = append(all, found...)
	}
	return all, nil
}

// checkDir 遍历一个目录下的全部 .go 文件并汇总问题。
func checkDir(root string) ([]Finding, error) {
	var all []Finding
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && slices.Contains(skipDirs, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		found, err := checkFile(path)
		all = append(all, found...)
		return err
	})
	return all, err
}

// checkFile 读取并检查一个文件。
func checkFile(path string) ([]Finding, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return CheckSource(path, src)
}

// CheckSource 检查一段源码，filename 只用来写进问题记录。结果按行号排序。
func CheckSource(filename string, src []byte) ([]Finding, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, filename, src, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	var out []Finding
	for _, decl := range f.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok {
			out = append(out, checkFunc(fset, fn)...)
		}
	}
	out = append(out, checkDiscardErrors(fset, f, strings.Split(string(src), "\n"))...)
	slices.SortStableFunc(out, func(a, b Finding) int { return a.Line - b.Line })
	return out, nil
}

// checkFunc 检查单个函数声明：注释是否含中文，函数体是否超长。
func checkFunc(fset *token.FileSet, fn *ast.FuncDecl) []Finding {
	var out []Finding
	start := fset.Position(fn.Pos())
	doc := ""
	if fn.Doc != nil {
		doc = fn.Doc.Text()
	}
	if !hasHan(doc) {
		out = append(out, Finding{
			start.Filename, start.Line, RuleMissingComment,
			fmt.Sprintf("函数 %s 没有注释，或注释里没有中文", fn.Name.Name),
		})
	}
	if fn.Body != nil {
		n := fset.Position(fn.End()).Line - start.Line + 1
		if n > maxFuncLines && !hasReason(doc, longFuncMarker) {
			out = append(out, Finding{
				start.Filename, start.Line, RuleFuncTooLong,
				fmt.Sprintf("函数 %s 共 %d 行，超过 %d 行；确需超长请在注释里写「%s<原因>」", fn.Name.Name, n, maxFuncLines, longFuncMarker),
			})
		}
	}
	return out
}

// checkDiscardErrors 找出把调用结果最后一个返回值赋给 _ 的语句。
// 语句最后一行的行尾带「// 尽力清理：<原因>」时放行；多行语句看右括号所在行。
func checkDiscardErrors(fset *token.FileSet, f *ast.File, lines []string) []Finding {
	var out []Finding
	ast.Inspect(f, func(n ast.Node) bool {
		as, ok := n.(*ast.AssignStmt)
		if !ok || !lastIsBlank(as) || !hasErrorCall(as) {
			return true
		}
		start := fset.Position(as.Pos())
		endLine := fset.Position(as.End()).Line
		if endLine-1 < len(lines) && trailingReason(lines[endLine-1]) {
			return true
		}
		out = append(out, Finding{
			start.Filename, start.Line, RuleDiscardError,
			fmt.Sprintf("用 _ 丢弃了调用结果；请处理错误，或在行尾写「// %s<原因>」", bestEffortMarker),
		})
		return true
	})
	return out
}

// lastIsBlank 判断赋值左侧最后一个值是不是 _（Go 习惯把 error 放在最后一个返回值）。
func lastIsBlank(as *ast.AssignStmt) bool {
	if len(as.Lhs) == 0 {
		return false
	}
	id, ok := as.Lhs[len(as.Lhs)-1].(*ast.Ident)
	return ok && id.Name == "_"
}

// hasErrorCall 判断赋值右侧是否含可能返回错误的函数调用；已知最后返回值不是 error 的标准库函数不算。
func hasErrorCall(as *ast.AssignStmt) bool {
	for _, rhs := range as.Rhs {
		call, ok := rhs.(*ast.CallExpr)
		if !ok {
			continue
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
			if pkg, ok := sel.X.(*ast.Ident); ok && slices.Contains(nonErrorCalls, pkg.Name+"."+sel.Sel.Name) {
				continue
			}
		}
		return true
	}
	return false
}

// trailingReason 判断一行代码的 // 注释里是否写了「尽力清理：<非空原因>」。
func trailingReason(line string) bool {
	i := strings.Index(line, "//")
	return i >= 0 && hasReason(line[i:], bestEffortMarker)
}

// hasReason 判断文本里是否有「标记」且标记同一行的冒号后面有非空白的原因。
func hasReason(text, marker string) bool {
	_, rest, found := strings.Cut(text, marker)
	if !found {
		return false
	}
	rest, _, _ = strings.Cut(rest, "\n")
	return strings.TrimSpace(rest) != ""
}

// hasHan 判断文本里是否含汉字；用它判断注释是不是中文注释。
func hasHan(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return unicode.Is(unicode.Han, r) })
}
