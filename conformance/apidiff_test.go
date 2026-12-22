package conformance

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/tools/apidiff"
)

const (
	// apiDiffPackage 是 api-diff 金样所在的子目录（testdata/golden/apidiff/）。
	apiDiffPackage = "apidiff"

	// apiDiffSpecFile 与 apiDiffOwnersFile 是规格表和负责卡登记在仓库里的位置（相对模块根目录）。
	apiDiffSpecFile   = "testdata/apidiff/params.json"
	apiDiffOwnersFile = "testdata/apidiff/owners.json"

	// envOwnersFile 指定另一份负责卡登记文件，只给 api-diff 自检用：自检需要一个「待实现」的接口，
	// 而仓库里的登记会随功能实现不断变化。
	envOwnersFile = "ZLM_APIDIFF_OWNERS"

	// apiDiffRequestTimeout 是单个请求等响应的上限。官方版在流不存在时，webrtc、whep 要等满
	// general.maxStreamWaitMS（默认 15 秒）才回包，所以这里取 45 秒，留出余量。
	apiDiffRequestTimeout = 45 * time.Second

	// apiDiffMaxParallel 是同时自启的服务个数上限：自启目标下每个接口叶子各起一个服务，起太多会拖垮本机。
	apiDiffMaxParallel = 4

	// apiDiffProbeTimeout 是探测 Go 版是否已实现某接口时，单个请求的超时。
	apiDiffProbeTimeout = 10 * time.Second

	// apiDiffProbeMaxBytes 是探测时最多读取的响应字节数；占位响应只有一行，读多了没有意义。
	apiDiffProbeMaxBytes = 1 << 20
)

// apiDiffPlan 是一次对照运行的输入：规格表和负责卡登记。
type apiDiffPlan struct {
	spec   apidiff.Spec
	owners apidiff.Owners
}

// loadAPIDiffPlan 从仓库的 testdata/apidiff 读入并校验规格表和负责卡登记；读不进来就终止测试。
func loadAPIDiffPlan(t *testing.T) apiDiffPlan {
	t.Helper()
	root := harness.ModuleRoot(t)
	spec, err := apidiff.LoadSpec(filepath.Join(root, apiDiffSpecFile))
	if err != nil {
		t.Fatalf("读取规格表: %v", err)
	}
	ownersPath := filepath.Join(root, apiDiffOwnersFile)
	if p := os.Getenv(envOwnersFile); p != "" {
		ownersPath = p
	}
	owners, err := apidiff.LoadOwners(ownersPath, spec)
	if err != nil {
		t.Fatalf("读取负责卡登记: %v", err)
	}
	return apiDiffPlan{spec: spec, owners: owners}
}

// apiDiffRunner 把一次运行的输入、目标和并行限流器放在一起，各个步骤拆成小方法。
type apiDiffRunner struct {
	plan   apiDiffPlan
	target harness.Target
	// slots 限制同时自启的服务个数；外部地址目标不自启服务，用例也不并行，不使用它。
	slots chan struct{}
	// quiet 让对时间敏感的叶子独占本机：普通叶子并行运行时持读锁，对时间敏感的叶子持写锁，
	// 写锁拿到时其他叶子都已跑完，且在它结束前不会有新的叶子启动。
	quiet *sync.RWMutex
}

// newAPIDiffRunner 按当前 ZLM_TARGET 创建运行器。
func newAPIDiffRunner(t *testing.T, plan apiDiffPlan) apiDiffRunner {
	t.Helper()
	target, err := harness.TargetFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	return apiDiffRunner{plan: plan, target: target, slots: make(chan struct{}, apiDiffMaxParallel), quiet: new(sync.RWMutex)}
}

// TestAPIDiff 把规格表生成的全部请求发给被测服务，和官方版金样（或另一台服务）逐字节比对。
// 叶子测试是 TestAPIDiff/<范围>/<接口>：范围 readonly 只含不会改动服务状态的请求，
// 范围 mutating 含会改动状态的请求（外部服务上要 ZLM_ALLOW_MUTATE=1）；每个叶子对应一份金样。
// Go 版还没实现的接口按 testdata/apidiff/owners.json 跳过并写明负责卡，永不做的接口写明原因。
func TestAPIDiff(t *testing.T) {
	newAPIDiffRunner(t, loadAPIDiffPlan(t)).run(t)
}

// run 依次跑只读和会改状态两个范围。
func (r apiDiffRunner) run(t *testing.T) {
	for _, group := range []string{apidiff.GroupReadonly, apidiff.GroupMutating} {
		t.Run(group, func(t *testing.T) { r.runGroup(t, group) })
	}
}

// runGroup 为范围里有用例的每个接口开一个叶子测试。
func (r apiDiffRunner) runGroup(t *testing.T, group string) {
	for _, api := range r.plan.spec.APIs {
		cases, err := api.Cases()
		if err != nil {
			t.Fatalf("生成 %s 的用例: %v", api.Name, err)
		}
		cases = casesInGroup(cases, group)
		if len(cases) == 0 {
			continue
		}
		t.Run(api.Name, func(t *testing.T) { r.runLeaf(t, api, group, cases) })
	}
}

// casesInGroup 取出属于某个范围的用例：会改动服务状态的归 mutating，其余归 readonly。
func casesInGroup(cases []apidiff.Case, group string) []apidiff.Case {
	var out []apidiff.Case
	for _, c := range cases {
		if c.Mutates == (group == apidiff.GroupMutating) {
			out = append(out, c)
		}
	}
	return out
}

// runLeaf 跑一个接口在一个范围里的全部用例：先按登记和探测决定是否跳过，
// 自启目标下并行并占一个限流名额，然后按顺序发请求，由测试台比对金样或另一台服务。
func (r apiDiffRunner) runLeaf(t *testing.T, api apidiff.API, group string, cases []apidiff.Case) {
	r.skipUnlessRunnable(t, api)
	if !r.target.External() {
		t.Parallel()
		defer r.enter(isFFmpegSourceLeaf(api, group))()
	}
	opt := harness.CaseOptions{Package: apiDiffPackage, Mutates: mutatesText(api, group)}
	// 拒绝连接和文件名过长的 FFmpeg 退出值取决于系统 errno，必须和官方金样使用同一套 Linux 环境。
	opt.Start.LinuxFFmpeg = r.target == harness.TargetGo && isFFmpegSourceLeaf(api, group)
	// 第一次执行 ffmpeg 要读入可执行文件和依赖库，冷启动可能超过这个用例的 1 秒时限，所以先预热。
	opt.Start.WarmFFmpeg = isFFmpegSourceLeaf(api, group)
	c := harness.NewCase(t, opt)
	for _, tc := range cases {
		rules, err := apiDiffRules(api, tc)
		if err != nil {
			t.Fatal(err)
		}
		c.Note(tc.Name)
		resp := c.HTTP(apiDiffRequest(tc), rules...)
		if api.Name == "getStatistic" {
			if code, ok := resp.JSONString("code"); ok && code == "0" && !validUDPCount(resp.Body) {
				t.Fatalf("UdpServer 缺失或不是非负整数：%s", resp.Body)
			}
		}
	}
}

// isFFmpegSourceLeaf 判断是不是 addFFmpegSource 会改状态的那个叶子：它只给 FFmpeg 1 秒（timeout_ms=1000），
// 到点才判断进程有没有退出，官方版和 Go 版都一样，所以本机同时有很多服务和容器在启动时，
// 进程来不及在 1 秒内退出就会得到「等待超时」，这是负载造成的，不是实现不一致。
func isFFmpegSourceLeaf(api apidiff.API, group string) bool {
	return api.Name == "addFFmpegSource" && group == apidiff.GroupMutating
}

// enter 占用并行名额并返回释放函数。exclusive 为真时独占本机：等其他叶子都跑完才开始，
// 期间不放新的叶子进来，用来保证 1 秒时限的用例不受并行负载影响，断言和观察时间都不变。
// 先拿 quiet 再拿 slots：独占者拿到写锁时已没有叶子占着名额，不会互相等待。
func (r apiDiffRunner) enter(exclusive bool) func() {
	if exclusive {
		r.quiet.Lock()
	} else {
		r.quiet.RLock()
	}
	r.slots <- struct{}{}
	return func() {
		<-r.slots
		if exclusive {
			r.quiet.Unlock()
		} else {
			r.quiet.RUnlock()
		}
	}
}

// mutatesText 返回 CaseOptions.Mutates 要写的文字：只读范围为空；会改状态的范围用规格表里写的说明，
// 说明为空（补充用例单独标了会改状态）时用一句通用的话，保证外部服务上的开关照常生效。
func mutatesText(api apidiff.API, group string) string {
	switch {
	case group != apidiff.GroupMutating:
		return ""
	case api.Mutates != "":
		return api.Mutates
	}
	return "规格表把这组请求标为会改动服务状态"
}

// apiDiffRequest 把规格表生成的用例转成测试台的请求；每个请求都设了较长的超时，原因见 apiDiffRequestTimeout。
func apiDiffRequest(c apidiff.Case) harness.Request {
	headers := make([]harness.Header, 0, len(c.Headers))
	for _, h := range c.Headers {
		headers = append(headers, harness.Header{Name: h.Name, Value: h.Value})
	}
	return harness.Request{Method: c.Method, Target: c.Target, Headers: headers, Body: []byte(c.Body), Timeout: apiDiffRequestTimeout}
}

// skipUnlessRunnable 按负责卡登记和目标决定这个接口的叶子要不要跳过，要跳过就直接结束叶子测试：
//   - 官方版目标：什么都不跳，官方版实现了全部接口；
//   - 永不做的接口：对 Go 版相关目标跳过并写明原因；
//   - Go 自启目标：登记为待实现的接口跳过并写明负责卡和去掉登记的条件；
//   - 外部地址目标：先探测 Go 版，返回待实现占位响应才算待实现（见 skipIfProbedPending）。
func (r apiDiffRunner) skipUnlessRunnable(t *testing.T, api apidiff.API) {
	t.Helper()
	if r.target == harness.TargetOracle {
		return
	}
	owner := r.plan.owners.APIs[api.Name]
	if owner.State() == apidiff.StateNever {
		t.Skip("Go 版永不实现: " + owner.Never)
	}
	switch {
	case r.target == harness.TargetGo && owner.State() == apidiff.StatePending:
		t.Skip(pendingSkipText(owner))
	case r.target.External():
		r.skipIfProbedPending(t, api, owner)
	}
}

// pendingSkipText 返回待实现跳过时写的文字，格式和测试台的 PendingGo 一致，报告工具靠它识别。
func pendingSkipText(o apidiff.Owner) string {
	return fmt.Sprintf("Go 版待实现 (%s): %s", o.Card, o.Pending)
}

// skipIfProbedPending 对外部的 Go 版发一个不带 secret 的探测请求，再按 probeDecision 的结论跳过或失败。
// 探测连不上直接失败，不能把「连不上」误判成待实现。
func (r apiDiffRunner) skipIfProbedPending(t *testing.T, api apidiff.API, owner apidiff.Owner) {
	t.Helper()
	addr, err := probeAddr(r.target)
	if err != nil {
		t.Fatal(err)
	}
	placeholder, err := probeNotImplemented(context.Background(), addr, api.Path)
	if err != nil {
		t.Fatalf("探测 Go 版 %s 失败: %v", addr, err)
	}
	skip, err := probeDecision(api, owner, addr, placeholder)
	if err != nil {
		t.Fatal(err)
	}
	if skip != "" {
		t.Skip(skip)
	}
}

// probeDecision 根据负责卡登记和探测结果给出处理：Go 版返回待实现占位响应时，登记为待实现就返回跳过原因，
// 登记为已实现就返回错误（登记过期了，不能把真实缺口当成待实现放过）；Go 版返回别的内容就两个都为空，照常往下跑。
func probeDecision(api apidiff.API, owner apidiff.Owner, addr string, placeholder bool) (skip string, err error) {
	switch {
	case !placeholder:
		return "", nil
	case owner.State() == apidiff.StatePending:
		return pendingSkipText(owner), nil
	}
	return "", fmt.Errorf("负责卡登记说 %s 已实现，但 Go 版 %s 对 %s 返回了待实现占位响应；请核对 testdata/apidiff/owners.json", api.Name, addr, api.Path)
}

// probeAddr 返回要探测的 Go 版地址：双地址模式取 Go 一侧，单地址模式取被连接的那一台。
func probeAddr(target harness.Target) (string, error) {
	switch target {
	case harness.TargetDual:
		_, goSide, err := harness.DualAddrsFromEnv()
		return goSide.HostPort, err
	case harness.TargetAttach:
		a, err := harness.AttachAddrFromEnv()
		return a.HostPort, err
	}
	return "", fmt.Errorf("ZLM_TARGET=%v 没有外部的 Go 版地址可探测", target)
}

// probeNotImplemented 对 hostPort 上的 path 发一个不带 secret 的 GET，判断返回的是不是 Go 版的待实现占位响应。
// 不带 secret，检查 secret 的接口就走不到处理体，探测不会改动服务状态；连不上或读失败返回错误。
func probeNotImplemented(ctx context.Context, hostPort, path string) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+hostPort+path, nil)
	if err != nil {
		return false, err
	}
	resp, err := (&http.Client{Timeout: apiDiffProbeTimeout}).Do(req)
	if err != nil {
		return false, err
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, apiDiffProbeMaxBytes))
	if err := errors.Join(readErr, resp.Body.Close()); err != nil {
		return false, err
	}
	return apidiff.IsNotImplemented(body), nil
}

// TestAPIDiffOwners 核对负责卡登记和 Go 版的真实进度一致：登记为待实现的接口，Go 版必须返回待实现占位响应；
// 登记为已实现的接口，Go 版不能返回占位响应。登记过期会让 api-diff 把真实差异当成待实现跳过，或者反过来，所以单独检查。
// 永不做的接口不检查。官方版没有占位响应，单地址模式不知道被连接的服务是不是 Go 版，这两种目标下跳过。
func TestAPIDiffOwners(t *testing.T) {
	plan := loadAPIDiffPlan(t)
	addr := ownersProbeAddr(t)
	var problems []string
	for _, api := range plan.spec.APIs {
		owner := plan.owners.APIs[api.Name]
		if owner.State() == apidiff.StateNever {
			continue
		}
		pending, err := probeNotImplemented(context.Background(), addr, api.Path)
		if err != nil {
			t.Fatalf("探测 %s: %v", api.Path, err)
		}
		if p := ownerProblem(api.Name, owner, pending); p != "" {
			problems = append(problems, p)
		}
	}
	if len(problems) > 0 {
		t.Errorf("负责卡登记和 Go 版的实际进度不一致:\n%s", strings.Join(problems, "\n"))
	}
}

// ownersProbeAddr 按目标取 TestAPIDiffOwners 要探测的 Go 版 host:port：Go 自启目标启动本仓库的 MediaServer，
// 双地址模式用 Go 一侧的地址；官方版和单地址目标不适用，直接跳过。
func ownersProbeAddr(t *testing.T) string {
	t.Helper()
	target, err := harness.TargetFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	switch target {
	case harness.TargetOracle:
		t.Skip("官方版没有待实现占位响应，不适用")
	case harness.TargetAttach:
		t.Skip("单地址模式不知道被连接的服务是不是 Go 版，不适用")
	case harness.TargetDual:
		addr, err := probeAddr(target)
		if err != nil {
			t.Fatal(err)
		}
		return addr
	}
	srv := harness.StartServer(t, harness.StartOptions{})
	return strings.TrimPrefix(srv.HTTPBaseURL(), "http://")
}

// ownerProblem 判断一个接口的登记和探测结果是否一致，不一致返回一行说明，一致返回空串。
func ownerProblem(name string, owner apidiff.Owner, placeholder bool) string {
	switch {
	case owner.State() == apidiff.StatePending && !placeholder:
		return fmt.Sprintf("- %s 登记为待实现（%s），但 Go 版已经不返回占位响应；请删掉 owners.json 里它的 pending", name, owner.Card)
	case owner.State() == apidiff.StateDone && placeholder:
		return fmt.Sprintf("- %s 登记为已实现，但 Go 版返回的还是待实现占位响应；请在 owners.json 里补上负责卡和 pending", name)
	}
	return ""
}
