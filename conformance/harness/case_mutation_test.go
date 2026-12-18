package harness

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
)

// mutation 是一次“金样没变、被测服务或用例变了一点点”的变异：
// 比对必须恰好报出 diff 或 fatal 里写的那一段文字，一个字都不能多，也不能少。
type mutation struct {
	name   string
	mutate func(m *model)
	// diff 是比对时 Finish 报出的完整文本（此时只有这一条 Errorf）。
	diff func(r scenarioRun) string
	// fatal 是用例被 Fatalf 终止时的文本（此时没有 Errorf，也不再比对金样）。
	fatal func(r scenarioRun) string
}

// 各条观测的标题，和 compare_obs.go 里 describeObservation 的写法一致。
const (
	title1  = "观测 #1 http GET /not_exist_path（404 页面是固定文案）"
	title2  = "观测 #2 http GET /index/api/getServerConfig?secret={{secret}}"
	title4  = "观测 #4 hook /index/hook/on_publish"
	title5  = "观测 #5 cli [--help]"
	title6  = "观测 #6 file /opt/media/conf/config.ini"
	title7  = "观测 #7 file /opt/media/conf/data.bin"
	title8  = "观测 #8 file /opt/media/conf/missing.ini"
	title10 = "观测 #10 http GET /conn/2"
	title11 = "观测 #11 http RAW"
)

// 基线里几个路径和文件的名字。
const (
	configAPI  = "/index/api/getServerConfig"
	configFile = "/opt/media/conf/config.ini"
	binFile    = "/opt/media/conf/data.bin"
	missFile   = "/opt/media/conf/missing.ini"
)

// lit 把固定文本包成 mutation 里 diff 或 fatal 需要的函数。
func lit(s string) func(scenarioRun) string {
	return func(scenarioRun) string { return s }
}

// report 拼出一条观测上的差异报告：开头是总处数，接着是标题和缩进的明细行。
func report(title string, lines ...string) string {
	return fmt.Sprintf("与金样不一致（共 %d 处）:\n%s\n  %s", len(lines), title, strings.Join(lines, "\n  "))
}

// clLine 返回响应头 Content-Length 数值不同的差异行。
func clLine(want, got int) string {
	return fmt.Sprintf(`响应头 Content-Length: 期望 "%d", 实际 "%d"`, want, got)
}

// editBody 返回一个修改某个路径应答体的变异函数。
func editBody(path string, fn func(string) string) func(*model) {
	return func(m *model) {
		m.edit(path, func(r *wireResponse) { r.Body = []byte(fn(string(r.Body))) })
	}
}

// editResp 返回一个修改某个路径整条应答的变异函数。
func editResp(path string, fn func(*wireResponse)) func(*model) {
	return func(m *model) { m.edit(path, fn) }
}

// renderConfig 返回基线配置应答在某个端口下的真实内容；cookie 用同长度的占位，edit 可以先改模板。
func renderConfig(port int, edit func(string) string) string {
	tpl := configTemplate
	if edit != nil {
		tpl = edit(tpl)
	}
	return strings.NewReplacer("@COOKIE@", "00000000", "@PORT@", strconv.Itoa(port)).Replace(tpl)
}

// sha256Hex 返回文本的 sha256 十六进制串。
func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// allMutations 汇总全部变异表。
func allMutations() []mutation {
	var all []mutation
	for _, group := range [][]mutation{httpMutations, jsonMutations, hookMutations, cliMutations, fileMutations, connMutations, countMutations} {
		all = append(all, group...)
	}
	return all
}

// TestCase_mutations 先在基线世界里录制金样，再让每一种变异跑一遍比对：
// 报出的文字必须和预期逐字相同，并且只有这一处。
func TestCase_mutations(t *testing.T) {
	for _, mu := range allMutations() {
		t.Run(mu.name, func(t *testing.T) {
			golden := goldenPathIn(t.TempDir())
			if rec := execScenario(t, baselineModel(), golden, true); rec.rt.failed {
				t.Fatalf("基线录制就失败了: errs=%q fatals=%q", rec.rt.errs, rec.rt.fatals)
			}
			m := baselineModel()
			mu.mutate(m)
			run := execScenario(t, m, golden, false)
			checkMutationResult(t, mu, run)
		})
	}
}

// checkMutationResult 核对一次变异运行的结果：diff 型只有一条 Errorf 且文本相同；fatal 型只有一条 Fatalf、没有 Errorf。
func checkMutationResult(t *testing.T, mu mutation, run scenarioRun) {
	t.Helper()
	rt := run.rt
	if (mu.diff == nil) == (mu.fatal == nil) {
		t.Fatalf("变异 %q 必须且只能给出 diff 或 fatal 之一", mu.name)
	}
	if mu.diff != nil {
		if len(rt.fatals) != 0 || len(rt.errs) != 1 || rt.errs[0] != mu.diff(run) {
			t.Fatalf("diff 不符\n期望:\n%s\n实际: errs=%q fatals=%q", mu.diff(run), rt.errs, rt.fatals)
		}
		return
	}
	if len(rt.errs) != 0 || len(rt.fatals) != 1 || rt.fatals[0] != mu.fatal(run) {
		t.Fatalf("fatal 不符\n期望:\n%s\n实际: errs=%q fatals=%q", mu.fatal(run), rt.errs, rt.fatals)
	}
}

// TestCase_mutationsAreEnoughAndUnique 变异至少 40 个，名字不重复，每个都指明了预期。
func TestCase_mutationsAreEnoughAndUnique(t *testing.T) {
	all := allMutations()
	if len(all) < 40 {
		t.Fatalf("变异只有 %d 个，要求至少 40 个", len(all))
	}
	seen := map[string]bool{}
	for _, mu := range all {
		if seen[mu.name] {
			t.Fatalf("变异名重复: %q", mu.name)
		}
		seen[mu.name] = true
	}
}

// TestScenario_baselineRecordsThenMatches 基线用例先录制再比对：录制不报错、写出金样，比对没有任何差异。
func TestScenario_baselineRecordsThenMatches(t *testing.T) {
	golden := goldenPathIn(t.TempDir())
	rec := execScenario(t, baselineModel(), golden, true)
	if rec.rt.failed || len(rec.rt.errs) != 0 || len(rec.rt.fatals) != 0 {
		t.Fatalf("录制失败: errs=%q fatals=%q", rec.rt.errs, rec.rt.fatals)
	}
	cmp := execScenario(t, baselineModel(), golden, false)
	if cmp.rt.failed || len(cmp.rt.errs) != 0 || len(cmp.rt.fatals) != 0 {
		t.Fatalf("比对失败: errs=%q fatals=%q", cmp.rt.errs, cmp.rt.fatals)
	}
}

// TestScenario_recordedGoldenText 基线用例录出的金样和人工审过的文件逐字节相同：
// 随机的 cookie、端口、Hook 地址、Date 都已被规则抹成占位符，所以每次录制都得到同一份文件。
func TestScenario_recordedGoldenText(t *testing.T) {
	want, err := os.ReadFile("testdata/scenario_golden.json")
	if err != nil {
		t.Fatal(err)
	}
	golden := goldenPathIn(t.TempDir())
	if rec := execScenario(t, baselineModel(), golden, true); rec.rt.failed {
		t.Fatalf("录制失败: errs=%q fatals=%q", rec.rt.errs, rec.rt.fatals)
	}
	got, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("金样文本和 testdata/scenario_golden.json 不同:\n%s", got)
	}
}

// TestScenario_threeRecordingsIdentical 连录三次（每次端口、随机串都不同）得到的金样逐字节相同。
func TestScenario_threeRecordingsIdentical(t *testing.T) {
	var texts []string
	for range 3 {
		golden := goldenPathIn(t.TempDir())
		if rec := execScenario(t, baselineModel(), golden, true); rec.rt.failed {
			t.Fatalf("录制失败: errs=%q fatals=%q", rec.rt.errs, rec.rt.fatals)
		}
		data, err := os.ReadFile(golden)
		if err != nil {
			t.Fatal(err)
		}
		texts = append(texts, string(data))
	}
	if texts[0] != texts[1] || texts[1] != texts[2] {
		t.Fatalf("三次录制不一致")
	}
}
