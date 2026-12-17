package harness

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// runFlow 在新搭的基线世界里执行 flow，然后和真实测试一样执行 Finish，返回世界供断言。
func runFlow(t *testing.T, golden string, recording bool, flow func(c *Case)) *world {
	t.Helper()
	w := newWorld(t, baselineModel(), golden, recording)
	w.rt.runGuarded(func() { flow(w.c) })
	w.rt.runGuarded(w.c.Finish)
	return w
}

// oneHTTP 是最简单的用例流程：发一个请求。
func oneHTTP(c *Case) { c.HTTP(Request{Method: "GET", Target: "/conn/1"}) }

// requireOnlyFatal 断言用例恰好被 Fatalf 终止一次，文本相同，且没有别的 Errorf。
func requireOnlyFatal(t *testing.T, w *world, want string) {
	t.Helper()
	if len(w.rt.errs) != 0 || len(w.rt.fatals) != 1 || w.rt.fatals[0] != want {
		t.Fatalf("期望只有一条 Fatalf:\n%s\n实际: errs=%q fatals=%q", want, w.rt.errs, w.rt.fatals)
	}
}

// requireOnlyErr 断言恰好有一条 Errorf，且没有 Fatalf；返回那条文本。
func requireOnlyErr(t *testing.T, w *world) string {
	t.Helper()
	if len(w.rt.errs) != 1 || len(w.rt.fatals) != 0 {
		t.Fatalf("期望只有一条 Errorf: errs=%q fatals=%q", w.rt.errs, w.rt.fatals)
	}
	return w.rt.errs[0]
}

// loadRecorded 读出录制得到的金样观测。
func loadRecorded(t *testing.T, golden string) []observation {
	t.Helper()
	obs, err := loadGoldenV2(golden)
	if err != nil {
		t.Fatal(err)
	}
	return obs
}

// TestCase_missingGoldenTellsHowToRecord 比对时没有金样，报错写明路径、原因和录制命令。
func TestCase_missingGoldenTellsHowToRecord(t *testing.T) {
	golden := goldenPathIn(t.TempDir())
	w := runFlow(t, golden, false, oneHTTP)
	text := requireOnlyErr(t, w)
	if !strings.HasPrefix(text, "读取金样 "+golden+": ") {
		t.Fatalf("开头不对: %s", text)
	}
	if !strings.HasSuffix(text, "\n提示: 录制请运行 ZLM_TARGET=oracle ZLM_RECORD=1 go test ./... -run '^TestScenario$'") {
		t.Fatalf("结尾不对: %s", text)
	}
	if _, err := loadGoldenV2(golden); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("读不存在的金样应得到 ErrNotExist，实际 %v", err)
	}
}

// TestCase_corruptGolden 金样不是合法 JSON 时报解析错误，不当作“没有差异”。
func TestCase_corruptGolden(t *testing.T) {
	golden := goldenPathIn(t.TempDir())
	if err := os.WriteFile(golden, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	w := runFlow(t, golden, false, oneHTTP)
	if text := requireOnlyErr(t, w); !strings.HasPrefix(text, "读取金样 "+golden+": 解析金样: ") {
		t.Fatalf("报错不对: %s", text)
	}
}

// TestCase_noObservationsFails 一条观测都没有的用例失败：比对和录制都是，录制时不写金样。
func TestCase_noObservationsFails(t *testing.T) {
	for _, recording := range []bool{false, true} {
		golden := goldenPathIn(t.TempDir())
		w := runFlow(t, golden, recording, func(*Case) {})
		if text := requireOnlyErr(t, w); text != "用例没有任何观测" {
			t.Fatalf("recording=%t 报错不对: %s", recording, text)
		}
		if _, err := os.Stat(golden); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("recording=%t 不该写出金样: %v", recording, err)
		}
	}
}

// TestCase_abortedCaseWritesNothing 被 Fatalf 终止的用例，录制时不写金样也不动已有的金样，比对时不报“缺少观测”。
func TestCase_abortedCaseWritesNothing(t *testing.T) {
	golden := goldenPathIn(t.TempDir())
	if err := os.WriteFile(golden, []byte("OLD"), 0o644); err != nil {
		t.Fatal(err)
	}
	abort := func(c *Case) { oneHTTP(c); c.File("conf/relative", FileOptions{}) }
	for _, recording := range []bool{true, false} {
		w := runFlow(t, golden, recording, abort)
		requireOnlyFatal(t, w, `File 的远端路径必须是绝对路径，实际是 "conf/relative"`)
		if len(w.rt.logs) != 1 || w.rt.logs[0] != "用例已被终止，不比对也不写金样 "+golden {
			t.Fatalf("recording=%t 日志不对: %q", recording, w.rt.logs)
		}
	}
	if data, err := os.ReadFile(golden); err != nil || string(data) != "OLD" {
		t.Fatalf("已有的金样被动了: %q %v", data, err)
	}
}

// TestCase_userFailureStopsRecording 用例里用户自己的断言失败了（不是被 Case 终止），录制时同样不写金样。
func TestCase_userFailureStopsRecording(t *testing.T) {
	golden := goldenPathIn(t.TempDir())
	w := newWorld(t, baselineModel(), golden, true)
	w.rt.runGuarded(func() { oneHTTP(w.c); w.rt.Errorf("用户自己的断言失败") })
	w.rt.runGuarded(w.c.Finish)
	if len(w.rt.errs) != 1 || len(w.rt.logs) != 1 || w.rt.logs[0] != "用例已经失败，不写金样 "+golden {
		t.Fatalf("errs=%q logs=%q", w.rt.errs, w.rt.logs)
	}
	if _, err := os.Stat(golden); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("不该写出金样: %v", err)
	}
}

// TestCase_recordRuleFailureWritesNoGolden 录制时规则不满足（官方版真的返回了意料之外的值）：
// 用例当场被终止并写明规则失败的原因，不写金样，已有的金样也不被覆盖。
func TestCase_recordRuleFailureWritesNoGolden(t *testing.T) {
	golden := goldenPathIn(t.TempDir())
	if err := os.WriteFile(golden, []byte("OLD"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := baselineModel()
	editBody(configAPI, func(s string) string { return strings.Replace(s, "@PORT@", "99999", 1) })(m)
	run := execScenario(t, m, golden, true)
	want := `规范化 HTTP 观测 GET /index/api/getServerConfig?secret={{secret}}: 规则 #1（InBody）: 路径 data[0]["http.port"]: 期望 "` +
		strconv.Itoa(run.port) + `", 实际 "99999"（规则原因: 端口由测试台分配）`
	if len(run.rt.errs) != 0 || len(run.rt.fatals) != 1 || run.rt.fatals[0] != want {
		t.Fatalf("期望只有一条 Fatalf:\n%s\n实际: errs=%q fatals=%q", want, run.rt.errs, run.rt.fatals)
	}
	if len(run.rt.logs) != 1 || run.rt.logs[0] != "用例已被终止，不比对也不写金样 "+golden {
		t.Fatalf("日志不对: %q", run.rt.logs)
	}
	if data, err := os.ReadFile(golden); err != nil || string(data) != "OLD" {
		t.Fatalf("已有的金样被动了: %q %v", data, err)
	}
}

// TestCase_userFailureStillCompares 用户自己的断言失败了、但用例没被终止时，比对照常进行，两种失败都报出来。
func TestCase_userFailureStillCompares(t *testing.T) {
	golden := goldenPathIn(t.TempDir())
	runFlow(t, golden, true, oneHTTP)
	w := newWorld(t, baselineModel(), golden, false)
	w.rt.runGuarded(func() {
		w.c.HTTP(Request{Method: "GET", Target: "/conn/2"})
		w.rt.Errorf("用户自己的断言失败")
	})
	w.rt.runGuarded(w.c.Finish)
	if len(w.rt.errs) != 2 || w.rt.errs[0] != "用户自己的断言失败" || !strings.Contains(w.rt.errs[1], "观测 #1 http GET /conn/1") {
		t.Fatalf("errs=%q", w.rt.errs)
	}
}

// TestCase_recordWriteFailure 金样写不进去时报“写入金样”，并带上路径。
func TestCase_recordWriteFailure(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	golden := filepath.Join(blocker, "TestScenario.json")
	w := runFlow(t, golden, true, oneHTTP)
	if text := requireOnlyErr(t, w); !strings.HasPrefix(text, "写入金样 "+golden+": ") {
		t.Fatalf("报错不对: %s", text)
	}
}

// TestCase_finishTwiceReportsOnce Finish 重复调用只生效一次，不会把同一处差异报两遍。
func TestCase_finishTwiceReportsOnce(t *testing.T) {
	golden := goldenPathIn(t.TempDir())
	runFlow(t, golden, true, oneHTTP)
	w := newWorld(t, baselineModel(), golden, false)
	w.rt.runGuarded(func() { w.c.HTTP(Request{Method: "GET", Target: "/conn/2"}) })
	w.rt.runGuarded(w.c.Finish)
	w.rt.runGuarded(w.c.Finish)
	if len(w.rt.errs) != 1 {
		t.Fatalf("errs=%q", w.rt.errs)
	}
}

// TestCase_noteGoesToTheNextHTTPOrFileOnly Note 只写进下一条 http 或 file 观测，用过就清空。
func TestCase_noteGoesToTheNextHTTPOrFileOnly(t *testing.T) {
	golden := goldenPathIn(t.TempDir())
	w := runFlow(t, golden, true, func(c *Case) {
		c.Note("甲")
		c.File(binFile, FileOptions{})
		c.File(binFile, FileOptions{})
		c.Note("乙")
		oneHTTP(c)
		oneHTTP(c)
	})
	if w.rt.failed {
		t.Fatalf("errs=%q fatals=%q", w.rt.errs, w.rt.fatals)
	}
	obs := loadRecorded(t, golden)
	got := []string{obs[0].(fileObs).note, obs[1].(fileObs).note, obs[2].(httpObs).note, obs[3].(httpObs).note}
	if strings.Join(got, "|") != "甲||乙|" {
		t.Fatalf("note 分布不对: %q", got)
	}
}

// TestCase_setVarExpandsInRequestOnly SetVar 的变量在发请求时展开，金样里的请求仍然保留 {{变量}}。
func TestCase_setVarExpandsInRequestOnly(t *testing.T) {
	golden := goldenPathIn(t.TempDir())
	w := runFlow(t, golden, true, func(c *Case) {
		c.SetVar("id", "1")
		resp := c.HTTP(Request{Method: "GET", Target: "/conn/{{id}}"})
		if string(resp.Body) != "one" {
			c.t.Fatalf("变量没有在发请求时展开，应答是 %q", resp.Body)
		}
	})
	if w.rt.failed {
		t.Fatalf("errs=%q fatals=%q", w.rt.errs, w.rt.fatals)
	}
	if got := loadRecorded(t, golden)[0].(httpObs).req.target; got != "/conn/{{id}}" {
		t.Fatalf("金样里的目标是 %q", got)
	}
}

// TestCase_hookWaitRecordsEachCallOnce HookWait 重复调用同一个路径，已经记过的不会再记一遍。
func TestCase_hookWaitRecordsEachCallOnce(t *testing.T) {
	golden := goldenPathIn(t.TempDir())
	const path = "/index/hook/on_publish"
	w := runFlow(t, golden, true, func(c *Case) {
		c.HTTP(Request{Method: "GET", Target: "/index/api/trigger"})
		c.HTTP(Request{Method: "GET", Target: "/index/api/trigger"})
		if calls := c.HookWait(path, 1, scenarioHookTimeout); len(calls) != 1 {
			c.t.Fatalf("第一次返回 %d 条", len(calls))
		}
		c.HookWait(path, 1, scenarioHookTimeout)
		if calls := c.HookWait(path, 2, scenarioHookTimeout); len(calls) != 2 {
			c.t.Fatalf("第二次返回 %d 条", len(calls))
		}
	})
	if w.rt.failed {
		t.Fatalf("errs=%q fatals=%q", w.rt.errs, w.rt.fatals)
	}
	obs := loadRecorded(t, golden)
	if len(obs) != 4 || obs[2].(hookObs).index != 1 || obs[3].(hookObs).index != 2 {
		t.Fatalf("观测不对: %+v", obs)
	}
}

// TestCase_dialHTTPNumbersConnections 长连接从 1 起编号，连接内的请求序号各自从 1 起。
func TestCase_dialHTTPNumbersConnections(t *testing.T) {
	golden := goldenPathIn(t.TempDir())
	w := runFlow(t, golden, true, func(c *Case) {
		a, b := c.DialHTTP(), c.DialHTTP()
		for _, conn := range []*HTTPConn{a, b, a} {
			c.HTTPOn(conn, Request{Method: "GET", Target: "/conn/1"})
		}
	})
	if w.rt.failed {
		t.Fatalf("errs=%q fatals=%q", w.rt.errs, w.rt.fatals)
	}
	var got []string
	for _, o := range loadRecorded(t, golden) {
		h := o.(httpObs)
		got = append(got, strconv.Itoa(h.conn)+":"+strconv.Itoa(h.connSeq))
	}
	if strings.Join(got, " ") != "1:1 2:1 1:2" {
		t.Fatalf("连接编号和序号: %q", got)
	}
}
