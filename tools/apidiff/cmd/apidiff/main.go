// 命令 apidiff 是官方版与 Go 版 /index/api/* 接口的差分工具，有五个子命令（在仓库根目录运行）：
//
//	apidiff extract [-src WebApi.cpp] [-baseline 金样] [-out 草稿文件]
//	    读上游 server/WebApi.cpp，抽取接口路径、传参风格、必填参数，产出规格表草稿；草稿里缺的样例取值要人工补。
//	apidiff check [-src WebApi.cpp] [-baseline 金样] [-spec params.json] [-owners owners.json]
//	    核对已入库的规格表和负责卡表：接口集合必须正好是官方版 getApiList 的 74 个路径，
//	    必填参数和 secret 要和源码一致，并试生成每个接口的用例矩阵。
//	apidiff gen [-spec params.json] [-api 接口名] [-json]
//	    打印用例矩阵，审查生成了哪些请求。
//	apidiff fmt [-spec params.json] [-owners owners.json] [-check]
//	    校验规格表和负责卡表，并按固定格式写回；-check 只检查格式，不是固定格式就退出码 1。
//	apidiff report [-in go test -json 输出] [-out 报告文件] [-fail-on-diff]
//	    把对照测试（conformance 的 TestAPIDiff）的 go test -json 输出整理成「已实现接口的差异」和「未实现接口的待办」。
//
// 真正发请求、录金样、比对由 conformance 目录里的 TestAPIDiff 借对照测试台完成，用法见 docs/testing.md 的 api-diff 一节。
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/gowvp/go-zlmediakit/tools/apidiff"
)

const (
	// defaultSpecPath、defaultOwnersPath、defaultBaselinePath 是规格表、负责卡表和官方版 getApiList 金样的默认位置。
	defaultSpecPath     = "testdata/apidiff/params.json"
	defaultOwnersPath   = "testdata/apidiff/owners.json"
	defaultBaselinePath = "testdata/golden/conformance/TestEnv_getApiList.json"

	// refDirEnv 与 defaultRefDir 是上游源码参考副本的位置，和 AGENTS.md 第 3 节一致。
	refDirEnv     = "ZLM_REF_DIR"
	defaultRefDir = "../go-zlmediakit-ref"

	// webAPISourceRel 是 WebApi.cpp 在参考副本里的相对路径。
	webAPISourceRel = "ZLMediaKit/server/WebApi.cpp"

	// exitDiff 表示核对发现了问题或对照有差异；exitUsage 表示命令用法或读取出错。
	exitDiff  = 1
	exitUsage = 2

	// reportFilePerm 是报告和草稿文件的权限。
	reportFilePerm = 0o644
)

// streams 是子命令用到的标准输入输出，测试时换成缓冲区。
type streams struct {
	in  io.Reader
	out io.Writer
	err io.Writer
}

// main 调用 run 并按返回值退出。
func main() {
	os.Exit(run(os.Args[1:], streams{in: os.Stdin, out: os.Stdout, err: os.Stderr}))
}

// run 分发子命令，返回进程退出码：0 正常，1 有问题或有差异，2 用法或读取错误。
func run(args []string, std streams) int {
	if len(args) == 0 {
		fmt.Fprintln(std.err, "用法: apidiff extract|check|gen|fmt|report [参数]（-h 看各自的参数）")
		return exitUsage
	}
	cmds := map[string]func([]string, streams) int{
		"extract": runExtract, "check": runCheck, "gen": runGen, "fmt": runFmt, "report": runReport,
	}
	cmd, ok := cmds[args[0]]
	if !ok {
		fmt.Fprintf(std.err, "apidiff: 未知子命令 %q，可用 extract、check、gen、fmt、report\n", args[0])
		return exitUsage
	}
	return cmd(args[1:], std)
}

// defaultSource 返回 WebApi.cpp 的默认位置：ZLM_REF_DIR 指定的参考副本，没设置就用仓库上一级的 go-zlmediakit-ref。
func defaultSource() string {
	dir := os.Getenv(refDirEnv)
	if dir == "" {
		dir = defaultRefDir
	}
	return filepath.Join(dir, webAPISourceRel)
}

// newFlags 创建子命令的参数集：解析出错时只往 stderr 写一次，不让 flag 包自己退出进程。
func newFlags(name string, std streams) *flag.FlagSet {
	fs := flag.NewFlagSet("apidiff "+name, flag.ContinueOnError)
	fs.SetOutput(std.err)
	return fs
}

// fail 把错误写到 stderr 并返回用法错误的退出码。
func fail(std streams, err error) int {
	fmt.Fprintf(std.err, "apidiff: %v\n", err)
	return exitUsage
}

// runExtract 实现 extract 子命令：抽取源码并产出规格表草稿。
func runExtract(args []string, std streams) int {
	fs := newFlags("extract", std)
	src := fs.String("src", defaultSource(), "上游 server/WebApi.cpp 的路径")
	baseline := fs.String("baseline", "", "官方版 getApiList 的金样路径；给了就只收里面列出的接口")
	out := fs.String("out", "", "草稿写到这个文件；不给就写到标准输出")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	ex, err := extractFile(*src)
	if err != nil {
		return fail(std, err)
	}
	var paths []string
	if *baseline != "" {
		if paths, err = baselineFile(*baseline); err != nil {
			return fail(std, err)
		}
	}
	draft, notes := apidiff.DraftSpec(ex, paths)
	for _, n := range notes {
		fmt.Fprintln(std.err, "说明:", n)
	}
	data, err := apidiff.MarshalSpec(draft)
	if err != nil {
		return fail(std, err)
	}
	if *out == "" {
		_, err = std.out.Write(data)
	} else {
		err = os.WriteFile(*out, data, reportFilePerm)
	}
	if err != nil {
		return fail(std, err)
	}
	return 0
}

// extractFile 读源码文件并抽取接口。
func extractFile(path string) ([]apidiff.Extracted, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取源码 %s: %w（用 -src 指定，或设置 %s）", path, err, refDirEnv)
	}
	return apidiff.ExtractAPIs(string(src))
}

// baselineFile 读官方版 getApiList 金样，取出接口路径列表。
func baselineFile(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取金样 %s: %w", path, err)
	}
	return apidiff.BaselinePaths(data)
}

// runCheck 实现 check 子命令：核对规格表、负责卡表、源码和官方版接口列表。
func runCheck(args []string, std streams) int {
	fs := newFlags("check", std)
	src := fs.String("src", defaultSource(), "上游 server/WebApi.cpp 的路径")
	baseline := fs.String("baseline", defaultBaselinePath, "官方版 getApiList 的金样路径")
	specPath := fs.String("spec", defaultSpecPath, "规格表路径")
	ownersPath := fs.String("owners", defaultOwnersPath, "负责卡表路径")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	spec, err := apidiff.LoadSpec(*specPath)
	if err != nil {
		return fail(std, err)
	}
	if _, err := apidiff.LoadOwners(*ownersPath, spec); err != nil {
		return fail(std, err)
	}
	res, total, err := checkAgainstSource(spec, *src, *baseline)
	if err != nil {
		return fail(std, err)
	}
	for _, n := range res.Notes {
		fmt.Fprintln(std.out, "提醒:", n)
	}
	for _, e := range res.Errors {
		fmt.Fprintln(std.out, "错误:", e)
	}
	fmt.Fprintf(std.out, "接口 %d 个，用例 %d 条，错误 %d 处，提醒 %d 处\n", len(spec.APIs), total, len(res.Errors), len(res.Notes))
	if len(res.Errors) > 0 {
		return exitDiff
	}
	return 0
}

// checkAgainstSource 对照源码与官方版接口列表核对规格表，并试生成每个接口的用例，返回核对结果和用例总数。
func checkAgainstSource(spec apidiff.Spec, src, baseline string) (apidiff.CheckResult, int, error) {
	ex, err := extractFile(src)
	if err != nil {
		return apidiff.CheckResult{}, 0, err
	}
	paths, err := baselineFile(baseline)
	if err != nil {
		return apidiff.CheckResult{}, 0, err
	}
	res := apidiff.CheckSpec(spec, ex, paths)
	total := 0
	for _, a := range spec.APIs {
		cases, err := a.Cases()
		if err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: 生成用例失败: %v", a.Name, err))
			continue
		}
		total += len(cases)
	}
	return res, total, nil
}

// runGen 实现 gen 子命令：打印用例矩阵。
func runGen(args []string, std streams) int {
	fs := newFlags("gen", std)
	specPath := fs.String("spec", defaultSpecPath, "规格表路径")
	only := fs.String("api", "", "只打印这个接口；不给就打印全部")
	asJSON := fs.Bool("json", false, "用 JSON 输出")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	spec, err := apidiff.LoadSpec(*specPath)
	if err != nil {
		return fail(std, err)
	}
	matrix, err := buildMatrix(spec, *only)
	if err != nil {
		return fail(std, err)
	}
	if *asJSON {
		enc := json.NewEncoder(std.out)
		enc.SetIndent("", "\t")
		enc.SetEscapeHTML(false)
		err = enc.Encode(matrix)
	} else {
		err = printMatrix(std.out, matrix)
	}
	if err != nil {
		return fail(std, err)
	}
	return 0
}

// apiCases 是一个接口和它的用例。
type apiCases struct {
	API   string         `json:"api"`
	Cases []apidiff.Case `json:"cases"`
}

// buildMatrix 生成全部（或指定一个）接口的用例矩阵。
func buildMatrix(spec apidiff.Spec, only string) ([]apiCases, error) {
	var out []apiCases
	for _, a := range spec.APIs {
		if only != "" && a.Name != only {
			continue
		}
		cases, err := a.Cases()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", a.Name, err)
		}
		out = append(out, apiCases{API: a.Name, Cases: cases})
	}
	if only != "" && len(out) == 0 {
		return nil, errors.New("规格表里没有接口 " + only)
	}
	return out, nil
}

// printMatrix 把用例矩阵打印成制表符分隔的文本，一条用例一行。
func printMatrix(w io.Writer, matrix []apiCases) error {
	for _, m := range matrix {
		for _, c := range m.Cases {
			if _, err := fmt.Fprintf(w, "%s\t%s\t%s %s\t执行=%t\t改状态=%t\n", m.API, c.Name, c.Method, c.Target, c.Executes, c.Mutates); err != nil {
				return err
			}
		}
	}
	return nil
}

// runFmt 实现 fmt 子命令：校验规格表和负责卡表，再按固定格式写回，手改之后跑一遍就不会留下格式差异。
func runFmt(args []string, std streams) int {
	fs := newFlags("fmt", std)
	specPath := fs.String("spec", defaultSpecPath, "规格表路径")
	ownersPath := fs.String("owners", defaultOwnersPath, "负责卡表路径")
	check := fs.Bool("check", false, "只检查格式，不改文件；有文件不是固定格式就以退出码 1 结束")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	files, err := canonicalFiles(*specPath, *ownersPath)
	if err != nil {
		return fail(std, err)
	}
	dirty := false
	for _, f := range files {
		changed, err := fmtFile(f.path, f.data, *check)
		if err != nil {
			return fail(std, err)
		}
		if changed {
			dirty = true
			fmt.Fprintln(std.out, "格式不是固定格式:", f.path)
		}
	}
	if dirty && *check {
		return exitDiff
	}
	return 0
}

// canonicalFile 是一个文件的路径和它应有的固定格式内容。
type canonicalFile struct {
	path string
	data []byte
}

// canonicalFiles 读入并校验规格表和负责卡表，返回两个文件各自的固定格式内容。
func canonicalFiles(specPath, ownersPath string) ([]canonicalFile, error) {
	spec, err := apidiff.LoadSpec(specPath)
	if err != nil {
		return nil, err
	}
	owners, err := apidiff.LoadOwners(ownersPath, spec)
	if err != nil {
		return nil, err
	}
	specData, err := apidiff.MarshalSpec(spec)
	if err != nil {
		return nil, err
	}
	ownersData, err := apidiff.MarshalOwners(owners)
	if err != nil {
		return nil, err
	}
	return []canonicalFile{{specPath, specData}, {ownersPath, ownersData}}, nil
}

// fmtFile 比较文件内容和固定格式的内容；不同时（且不是只检查）就把固定格式写回文件，返回是否不同。
func fmtFile(path string, want []byte, checkOnly bool) (bool, error) {
	have, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	if string(have) == string(want) {
		return false, nil
	}
	if checkOnly {
		return true, nil
	}
	return true, os.WriteFile(path, want, reportFilePerm)
}

// runReport 实现 report 子命令：把 go test -json 的输出整理成差异与待办报告。
func runReport(args []string, std streams) int {
	fs := newFlags("report", std)
	in := fs.String("in", "-", "go test -json 的输出文件；- 表示标准输入")
	out := fs.String("out", "", "报告写到这个文件；不给就写到标准输出")
	failOnDiff := fs.Bool("fail-on-diff", false, "有差异时以退出码 1 结束")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	rep, err := readReport(*in, std.in)
	if err != nil {
		return fail(std, err)
	}
	text := rep.Render()
	if *out == "" {
		_, err = fmt.Fprint(std.out, text)
	} else {
		err = os.WriteFile(*out, []byte(text), reportFilePerm)
	}
	if err != nil {
		return fail(std, err)
	}
	if *failOnDiff && rep.Failed() {
		return exitDiff
	}
	return 0
}

// readReport 从文件或标准输入读 go test -json 输出并汇总。
func readReport(path string, stdin io.Reader) (rep apidiff.Report, err error) {
	if path == "-" {
		return apidiff.ParseTestJSON(stdin)
	}
	f, err := os.Open(path)
	if err != nil {
		return apidiff.Report{}, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	return apidiff.ParseTestJSON(f)
}
