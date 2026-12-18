package harness

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// dualWorld 是双地址比对的测试世界：两台假服务（左边当官方版，右边当 Go 版）和一个 Case。
type dualWorld struct {
	c      *Case
	rt     *recordingT
	left   *fakeMedia
	right  *fakeMedia
	leftQ  *queryLog
	rightQ *queryLog
}

// queryLog 记下假服务收到的全部请求目标，供断言“每边用的是自己的 secret 和端口”。
type queryLog struct {
	mu      sync.Mutex
	targets []string
}

// add 追加一条收到的请求目标。
func (q *queryLog) add(target string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.targets = append(q.targets, target)
}

// all 返回目前收到的请求目标副本。
func (q *queryLog) all() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return append([]string(nil), q.targets...)
}

// recordingModel 包装 model 的处理函数，先把请求目标记进 log 再按原样回答。
func recordingModel(m *model, log *queryLog) func(f *fakeMedia, req Request) wireResponse {
	return func(f *fakeMedia, req Request) wireResponse {
		log.add(req.Target)
		return m.handle(f, req)
	}
}

// connectExternal 用外部服务的方式连上一台假服务。
func connectExternal(t *testing.T, target Target, f *fakeMedia, secret string) *externalServer {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s, err := newExternalServer(ctx, target, ExternalAddr{HostPort: fmt.Sprintf("127.0.0.1:%d", f.ports.HTTP), Secret: secret})
	if err != nil {
		t.Fatalf("连接假服务: %v", err)
	}
	return s
}

// newDualWorld 搭好两台假服务，用 left、right 两个世界分别回答，并创建双地址 Case。
func newDualWorld(t *testing.T, left, right *model) *dualWorld {
	t.Helper()
	w := &dualWorld{rt: newRecordingT(t, "TestDual"), leftQ: &queryLog{}, rightQ: &queryLog{}}
	w.left = startFakeMedia(t, fakeOptions{handler: recordingModel(left, w.leftQ)})
	w.right = startFakeMedia(t, fakeOptions{handler: recordingModel(right, w.rightQ)})
	oracle := connectExternal(t, TargetOracle, w.left, "secret-left")
	goSide := connectExternal(t, TargetGo, w.right, "secret-right")
	w.c = newCase(w.rt, newDualEnv(oracle, goSide))
	return w
}

// run 运行 flow 后执行 Finish，和真实测试一样，被 Fatalf 终止的用例也会走 Finish。
func (w *dualWorld) run(flow func(c *Case)) {
	w.rt.runGuarded(func() { flow(w.c) })
	w.rt.runGuarded(w.c.Finish)
}

// dualFlow 是双地址用例：404 页（无规则）加 getServerConfig（端口按各自地址、cookie 按形状规范化）。
func dualFlow(c *Case) {
	c.HTTP(Request{Method: "GET", Target: "/not_exist_path"})
	c.HTTP(API("getServerConfig"),
		Rule{In: InBody, Path: `data[0]["http.port"]`, Equals: "{{http.port}}", Reason: "端口各边不同"},
		Rule{In: InBody, Path: "data[0].cookie", Shape: "[0-9a-f]{8}", Tag: "cookie", Reason: "每次响应随机生成"})
}

// TestDual_identicalNoDiff 两边行为相同就零差异，而且不读金样（没有给金样路径）。
func TestDual_identicalNoDiff(t *testing.T) {
	w := newDualWorld(t, baselineModel(), baselineModel())
	w.run(dualFlow)
	if len(w.rt.errs) != 0 || len(w.rt.fatals) != 0 {
		t.Fatalf("不应有任何报错: errs=%q fatals=%q", w.rt.errs, w.rt.fatals)
	}
	if len(w.c.obs) != 2 || len(w.c.peerObs) != 2 {
		t.Fatalf("两边各应有 2 条观测，实际 %d / %d", len(w.c.obs), len(w.c.peerObs))
	}
}

// TestDual_perSideVars 每边用自己的变量表：secret、端口各自展开，请求里的 secret 不会串到对边；
// 端口规则按各自地址规范化，所以仍然零差异。
func TestDual_perSideVars(t *testing.T) {
	w := newDualWorld(t, baselineModel(), baselineModel())
	w.run(dualFlow)
	if len(w.rt.errs) != 0 {
		t.Fatalf("不应有差异: %q", w.rt.errs)
	}
	if got := w.leftQ.all(); len(got) < 2 || !strings.Contains(got[len(got)-1], "secret=secret-left") {
		t.Fatalf("官方版一侧收到 %q", got)
	}
	if got := w.rightQ.all(); len(got) < 2 || !strings.Contains(got[len(got)-1], "secret=secret-right") {
		t.Fatalf("Go 版一侧收到 %q", got)
	}
	if w.left.ports.HTTP == w.right.ports.HTTP {
		t.Fatal("测试前提：两台假服务端口不同")
	}
}

// TestDual_mutatedField 故意改一个字段（Go 版一侧 404 页的文字），必须只报这一处差异，
// （体变了，Content-Length 也跟着变，所以是 2 处）头部写明哪边是官方版、哪边是 Go 版，并带上两边的原文和位置。
func TestDual_mutatedField(t *testing.T) {
	right := baselineModel()
	right.edit("/not_exist_path", func(r *wireResponse) {
		r.Body = []byte(strings.Replace(string(r.Body), "missing", "gone", 1))
	})
	w := newDualWorld(t, baselineModel(), right)
	w.run(dualFlow)
	if len(w.rt.fatals) != 0 || len(w.rt.errs) != 1 {
		t.Fatalf("应只有一条 Errorf: errs=%q fatals=%q", w.rt.errs, w.rt.fatals)
	}
	text := w.rt.errs[0]
	wantHead := fmt.Sprintf("官方版 127.0.0.1:%d 与 Go 版 127.0.0.1:%d 不一致（共 2 处；下文“期望”是官方版，“实际”是 Go 版）:\n", w.left.ports.HTTP, w.right.ports.HTTP)
	if !strings.HasPrefix(text, wantHead) {
		t.Fatalf("头部不对:\n%s", text)
	}
	for _, must := range []string{"观测 #1 http GET /not_exist_path", "响应体 第 3 行第 7 列起不同", "Content-Length", "missing", "gone"} {
		if !strings.Contains(text, must) {
			t.Errorf("差异文字缺少 %q:\n%s", must, text)
		}
	}
	if strings.Contains(text, "观测 #2") {
		t.Errorf("第 2 条观测没有差异，不应出现:\n%s", text)
	}
}

// TestDual_headerAndStatusDiffs 状态码、响应头差异也能报出（各自成条）。
func TestDual_headerAndStatusDiffs(t *testing.T) {
	right := baselineModel()
	right.edit("/not_exist_path", func(r *wireResponse) {
		r.Status, r.Reason = 403, "Forbidden"
		r.Headers = append(r.Headers, Header{Name: "X-Extra", Value: "1"})
	})
	w := newDualWorld(t, baselineModel(), right)
	w.run(dualFlow)
	if len(w.rt.errs) != 1 {
		t.Fatalf("应有一条 Errorf: %q", w.rt.errs)
	}
	for _, must := range []string{"状态行", "404 Not Found", "403 Forbidden", "X-Extra"} {
		if !strings.Contains(w.rt.errs[0], must) {
			t.Errorf("差异文字缺少 %q:\n%s", must, w.rt.errs[0])
		}
	}
}

// TestDual_twoRequests 同一个用例连发多次请求，每次都两边各发一遍，观测条数一致且按顺序比对。
func TestDual_twoRequests(t *testing.T) {
	right := baselineModel()
	right.edit("/conn/2", func(r *wireResponse) { r.Body = []byte("TWO") })
	w := newDualWorld(t, baselineModel(), right)
	w.run(func(c *Case) {
		c.HTTP(Request{Method: "GET", Target: "/conn/1"})
		c.HTTP(Request{Method: "GET", Target: "/conn/2"})
	})
	if len(w.rt.errs) != 1 || !strings.Contains(w.rt.errs[0], "观测 #2 http GET /conn/2") || strings.Contains(w.rt.errs[0], "观测 #1") {
		t.Fatalf("只应在第 2 条上有差异: %q", w.rt.errs)
	}
}

// TestDual_keepAlive 长连接：DialHTTP 同时拨两边，HTTPOn 在两条连接上各发一遍，
// 观测里的连接编号和连接内序号两边一致；Go 版一侧第 2 个应答不同会被报出。
func TestDual_keepAlive(t *testing.T) {
	right := baselineModel()
	right.edit("/conn/2", func(r *wireResponse) { r.Body = []byte("TWO") })
	w := newDualWorld(t, baselineModel(), right)
	w.run(func(c *Case) {
		conn := c.DialHTTP()
		c.HTTPOn(conn, Request{Method: "GET", Target: "/conn/1"})
		c.HTTPOn(conn, Request{Method: "GET", Target: "/conn/2"})
	})
	if len(w.rt.errs) != 1 || !strings.Contains(w.rt.errs[0], "观测 #2 http GET /conn/2") {
		t.Fatalf("差异应落在第 2 条: errs=%q fatals=%q", w.rt.errs, w.rt.fatals)
	}
	for i := range 2 {
		l, r := w.c.obs[i].(httpObs), w.c.peerObs[i].(httpObs)
		if l.conn != 1 || r.conn != 1 || l.connSeq != i+1 || r.connSeq != i+1 {
			t.Fatalf("第 %d 条的连接编号或序号不对: 左 %d/%d 右 %d/%d", i+1, l.conn, l.connSeq, r.conn, r.connSeq)
		}
	}
}

// TestDual_oneSideDown 一边在用例中途不可用，用例被终止并指明是哪一边，不拿残缺观测去比。
func TestDual_oneSideDown(t *testing.T) {
	w := newDualWorld(t, baselineModel(), baselineModel())
	w.rt.runGuarded(func() { w.c.HTTP(Request{Method: "GET", Target: "/conn/1"}) })
	if err := w.right.ln.Close(); err != nil {
		t.Fatal(err)
	}
	w.right.mu.Lock()
	for _, conn := range w.right.conns {
		_ = conn.Close() // 尽力清理：测试里模拟对端断开
	}
	w.right.mu.Unlock()
	w.rt.runGuarded(func() { w.c.HTTP(Request{Method: "GET", Target: "/conn/2"}) })
	w.rt.runGuarded(w.c.Finish)
	if len(w.rt.fatals) != 1 || !strings.Contains(w.rt.fatals[0], "Go 版") || len(w.rt.errs) != 0 {
		t.Fatalf("应只有一条指明 Go 版的 Fatalf: fatals=%q errs=%q", w.rt.fatals, w.rt.errs)
	}
}

// TestDual_observationCountMismatch 一边观测比另一边多（用例里只有一边发了请求的情况不会出现，
// 这里直接构造）时，条数差异照常报出。
func TestDual_observationCountMismatch(t *testing.T) {
	w := newDualWorld(t, baselineModel(), baselineModel())
	w.run(func(c *Case) {
		c.HTTP(Request{Method: "GET", Target: "/conn/1"})
		c.peerObs = c.peerObs[:0]
	})
	if len(w.rt.errs) != 1 || !strings.Contains(w.rt.errs[0], "观测条数: 期望 1, 实际 0") {
		t.Fatalf("errs=%q", w.rt.errs)
	}
}

// TestDual_unsupportedOperations 双地址模式下取文件、命令行、等 Hook 要明确失败，而不是悄悄只测一边。
func TestDual_unsupportedOperations(t *testing.T) {
	w := newDualWorld(t, baselineModel(), baselineModel())
	w.rt.runGuarded(func() { w.c.File("/opt/media/conf/config.ini", FileOptions{}) })
	w.rt.runGuarded(func() { w.c.CLI([]string{"--help"}) })
	w.rt.runGuarded(func() { w.c.HookWait("/index/hook/on_publish", 1, time.Second) })
	if len(w.rt.fatals) != 3 {
		t.Fatalf("三种操作都应 Fatalf: %q", w.rt.fatals)
	}
	if !strings.Contains(w.rt.fatals[0], "不支持") {
		t.Fatalf("取文件的报错应说明不支持: %q", w.rt.fatals[0])
	}
}

// TestAttach_comparesGoldenAgainstExternalServer attach 模式沿用金样比对：
// 先在假服务上录制金样，再用 attach 方式连上同一台假服务比对，零差异；改动一个字段则报出差异。
func TestAttach_comparesGoldenAgainstExternalServer(t *testing.T) {
	golden := goldenPathIn(t.TempDir())
	rec := newWorld(t, baselineModel(), golden, true)
	rec.rt.runGuarded(func() { dualFlow(rec.c) })
	rec.rt.runGuarded(rec.c.Finish)
	if len(rec.rt.errs) != 0 || len(rec.rt.fatals) != 0 {
		t.Fatalf("录制失败: %q %q", rec.rt.errs, rec.rt.fatals)
	}
	for _, mutate := range []bool{false, true} {
		m := baselineModel()
		if mutate {
			m.edit("/not_exist_path", func(r *wireResponse) { r.Reason = "Gone" })
		}
		fake := startFakeMedia(t, fakeOptions{handler: m.handle})
		srv := connectExternal(t, TargetAttach, fake, "any-secret")
		rt := newRecordingT(t, "TestScenario")
		env := caseEnv{target: TargetAttach, golden: golden, srv: srv, vars: newVarTable()}
		env.vars.fillFromServer(srv, TargetAttach, 0)
		c := newCase(rt, env)
		rt.runGuarded(func() { dualFlow(c) })
		rt.runGuarded(c.Finish)
		if !mutate && (len(rt.errs) != 0 || len(rt.fatals) != 0) {
			t.Fatalf("attach 不应有差异: %q %q", rt.errs, rt.fatals)
		}
		if mutate && (len(rt.errs) != 1 || !strings.Contains(rt.errs[0], "Gone")) {
			t.Fatalf("attach 应报出状态行差异: %q", rt.errs)
		}
	}
}

// reorderHeaders 把 404 页的头换成另一种写法：除 Content-Length 外头名全小写，Server 和 Content-Type 互换位置，其余头原样，值不变；
// 两条 Set-Cookie 的相对次序不变，所以只有头名写法与先后顺序不同。
func reorderHeaders(m *model) {
	m.edit("/not_exist_path", func(r *wireResponse) {
		hs := slices.Clone(r.Headers)
		hs[0], hs[1] = hs[1], hs[0]
		for i := range hs {
			if hs[i].Name != "Content-Length" { // 假服务靠这个名字把 auto 换成真实长度
				hs[i].Name = strings.ToLower(hs[i].Name)
			}
		}
		r.Headers = hs
	})
}

// TestDual_headerSpellingAndOrderIgnoredByDefault 默认口径：Go 版一侧头名写法、头的先后顺序不同不算差异。
func TestDual_headerSpellingAndOrderIgnoredByDefault(t *testing.T) {
	right := baselineModel()
	reorderHeaders(right)
	w := newDualWorld(t, baselineModel(), right)
	w.run(dualFlow)
	if len(w.rt.errs) != 0 || len(w.rt.fatals) != 0 {
		t.Fatalf("头名大小写、顺序不同不应报差异: errs=%q fatals=%q", w.rt.errs, w.rt.fatals)
	}
}

// TestDual_strictHeadersReportsSpellingAndOrder 严格开关传到并排比对：同一组差异此时被报出来。
func TestDual_strictHeadersReportsSpellingAndOrder(t *testing.T) {
	right := baselineModel()
	reorderHeaders(right)
	w := newDualWorld(t, baselineModel(), right)
	w.c.env.strictHeaders = true
	w.run(dualFlow)
	if len(w.rt.errs) != 1 {
		t.Fatalf("应有一条差异报告: errs=%q fatals=%q", w.rt.errs, w.rt.fatals)
	}
	for _, must := range []string{"响应头 名称大小写不同", "响应头 顺序不同"} {
		if !strings.Contains(w.rt.errs[0], must) {
			t.Errorf("严格口径缺少 %q:\n%s", must, w.rt.errs[0])
		}
	}
}
