package conformance

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/tools/apidiff"
)

// 本文件是 api-diff 工具的自检：用两个假的 MediaServer 当官方版和 Go 版，重新运行当前测试二进制里的 TestAPIDiff 叶子，
// 验证工具本身会不会漏报、误报。不需要 Docker，默认 `go test ./...` 就会跑。
// 选 logout 做被测接口：它不检查 secret，请求矩阵只有 6 条，响应固定，假服务很好写。

const (
	// selfLeaf 是自检用的叶子：只读范围下的 logout。
	selfLeaf = "TestAPIDiff/readonly/logout"

	// selfTimeout 是子进程运行自检叶子的总时限；假服务的叶子只发 6 条本机请求，官方版容器的几个只读叶子也远用不到这么久。
	selfTimeout = 2 * time.Minute

	// selfSecret 是假服务和子进程之间约定的 api.secret；假服务不校验它，只是让两侧的变量展开有值。
	selfSecret = "self-secret"

	// selfLogoutMsg 是假服务正常返回的 msg。
	selfLogoutMsg = "You are not logined"

	// selfTamperedMsg 是被篡改的假 Go 版返回的 msg，用来验证工具能把差异报出来。
	selfTamperedMsg = "You are TAMPERED"
)

// fakeMode 说明假服务对 logout 怎么回应。
type fakeMode int

const (
	// fakeHonest 返回官方版风格的正常响应。
	fakeHonest fakeMode = iota
	// fakeTampered 返回 msg 被改过的响应。
	fakeTampered
	// fakePlaceholder 返回 Go 版的待实现占位响应。
	fakePlaceholder
)

// startFakeServer 启动一个假的 MediaServer 并返回它的 host:port：
// /index/api/getServerConfig 返回对照测试台读取端口所需的最小配置（端口取自请求的 Host 头），
// 路径不分大小写的 logout 按 mode 回应，其余路径 404。
func startFakeServer(t *testing.T, mode fakeMode) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch strings.ToLower(r.URL.Path) {
		case "/index/api/getserverconfig":
			_, port, err := net.SplitHostPort(r.Host)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			writeFake(t, w, fmt.Sprintf("{\n\t\"code\" : 0,\n\t\"data\" : [ { \"http.port\" : %q } ]\n}\n", port))
		case "/index/api/logout":
			writeFake(t, w, fakeLogoutBody(mode))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}

// fakeLogoutBody 返回 logout 在各种模式下的响应体，写法和官方版的 jsoncpp 输出一致（制表符缩进）。
func fakeLogoutBody(mode fakeMode) string {
	switch mode {
	case fakeTampered:
		return fmt.Sprintf("{\n\t\"code\" : 0,\n\t\"msg\" : %q\n}\n", selfTamperedMsg)
	case fakePlaceholder:
		return "{\n\t\"code\" : -1,\n\t\"msg\" : \"" + apidiff.NotImplementedMarker + ": /index/api/logout\"\n}\n"
	}
	return fmt.Sprintf("{\n\t\"code\" : 0,\n\t\"msg\" : %q\n}\n", selfLogoutMsg)
}

// writeFake 写假服务的响应：状态 200，JSON 内容类型；写失败让测试失败，不静默吞掉。
func writeFake(t *testing.T, w http.ResponseWriter, body string) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if _, err := w.Write([]byte(body)); err != nil {
		t.Errorf("写假服务响应: %v", err)
	}
}

// selfSide 是自检子进程要连的一侧服务：HTTP 地址和它的 api.secret。
type selfSide struct {
	addr   string
	secret string
}

// leafPattern 把形如 TestAPIDiff/readonly/logout 的叶子名写成 go test -run 逐层匹配用的正则。
func leafPattern(leaf string) string {
	return "^" + strings.ReplaceAll(leaf, "/", "$/^") + "$"
}

// runDualChild 重新运行当前测试二进制，按 pattern 选叶子，目标是双地址模式，官方版一侧和 Go 一侧分别连两个服务；
// 返回合并后的输出和进程的退出错误（退出码为 0 时为 nil）。环境里原有的 ZLM_ 开头的变量都先去掉，免得外面的设置串进来。
func runDualChild(t *testing.T, pattern string, oracleSide, goSide selfSide, extraEnv ...string) (string, error) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), selfTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run", pattern, "-test.v", "-test.count=1")
	cmd.Env = append(envWithoutZLM(os.Environ()),
		"ZLM_TARGET=dual",
		"ZLM_ORACLE_ADDR="+oracleSide.addr, "ZLM_ORACLE_SECRET="+oracleSide.secret,
		"ZLM_GO_ADDR="+goSide.addr, "ZLM_GO_SECRET="+goSide.secret,
	)
	cmd.Env = append(cmd.Env, extraEnv...)
	out, runErr := cmd.CombinedOutput()
	return string(out), runErr
}

// runSelfChild 用假服务自检：只跑 selfLeaf，两侧都用同一个假 secret。
func runSelfChild(t *testing.T, oracleAddr, goAddr string, extraEnv ...string) (string, error) {
	t.Helper()
	return runDualChild(t, leafPattern(selfLeaf), selfSide{oracleAddr, selfSecret}, selfSide{goAddr, selfSecret}, extraEnv...)
}

// pendingLogoutOwners 在临时目录写一份负责卡登记：内容和仓库里的一样，只是把 logout 改成待实现，
// 返回文件路径。logout 在真实登记里早已是已实现，自检「待实现占位响应」时不能再依赖它。
func pendingLogoutOwners(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(harness.ModuleRoot(t), apiDiffOwnersFile))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	apis, ok := doc["apis"].(map[string]any)
	if !ok {
		t.Fatal("owners.json 里没有 apis 对象")
	}
	apis["logout"] = map[string]any{"card": "ZLM-57", "pending": "ZLM-57 自检用的待实现登记"}
	out, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "owners.json")
	if err := os.WriteFile(path, out, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// envWithoutZLM 返回去掉所有 ZLM_ 开头变量的环境副本。
func envWithoutZLM(env []string) []string {
	var out []string
	for _, kv := range env {
		if !strings.HasPrefix(kv, "ZLM_") {
			out = append(out, kv)
		}
	}
	return out
}

// TestAPIDiffSelf_zeroDiffOnIdenticalServers 验证两个行为相同的服务比对出零差异：叶子通过，6 条请求都发到了两边。
func TestAPIDiffSelf_zeroDiffOnIdenticalServers(t *testing.T) {
	out, err := runSelfChild(t, startFakeServer(t, fakeHonest), startFakeServer(t, fakeHonest))
	if err != nil {
		t.Fatalf("两个相同的服务不该有差异: %v\n%s", err, out)
	}
	if !strings.Contains(out, "--- PASS: "+selfLeaf) {
		t.Errorf("叶子没有通过:\n%s", out)
	}
}

// TestAPIDiffSelf_detectsTamperedField 验证改了一个响应字段的 Go 版会被报出来：叶子失败，
// 输出里同时有官方版的原文和被改过的文字，指明这是官方版与 Go 版的不一致。
func TestAPIDiffSelf_detectsTamperedField(t *testing.T) {
	out, err := runSelfChild(t, startFakeServer(t, fakeHonest), startFakeServer(t, fakeTampered))
	if err == nil {
		t.Fatalf("被篡改的 Go 版必须被报出差异，叶子却通过了:\n%s", out)
	}
	for _, want := range []string{"--- FAIL: " + selfLeaf, "官方版", "Go 版", "不一致", selfLogoutMsg, selfTamperedMsg, "style/get"} {
		if !strings.Contains(out, want) {
			t.Errorf("差异报告里缺少 %q:\n%s", want, out)
		}
	}
}

// TestAPIDiffSelf_pendingOnPlaceholder 验证 Go 版返回待实现占位响应的接口被归为待实现：叶子跳过，
// 跳过原因就是负责卡登记里写的卡号和条件，没有报差异。
func TestAPIDiffSelf_pendingOnPlaceholder(t *testing.T) {
	ownersPath := pendingLogoutOwners(t)
	out, err := runSelfChild(t, startFakeServer(t, fakeHonest), startFakeServer(t, fakePlaceholder), envOwnersFile+"="+ownersPath)
	if err != nil {
		t.Fatalf("待实现的接口不该让测试失败: %v\n%s", err, out)
	}
	owners, err := apidiff.LoadOwners(ownersPath, loadAPIDiffPlan(t).spec)
	if err != nil {
		t.Fatal(err)
	}
	owner := owners.APIs["logout"]
	if !strings.Contains(out, "--- SKIP: "+selfLeaf) || !strings.Contains(out, pendingSkipText(owner)) {
		t.Errorf("叶子没有按登记跳过:\n%s", out)
	}
}

// TestAPIDiffSelf_unreachableGoSide 验证 Go 版连不上时给出明确的失败，而不是误判成待实现：叶子失败，输出里指明探测失败。
func TestAPIDiffSelf_unreachableGoSide(t *testing.T) {
	dead := httptest.NewServer(http.NotFoundHandler())
	deadAddr := strings.TrimPrefix(dead.URL, "http://")
	dead.Close()
	out, err := runSelfChild(t, startFakeServer(t, fakeHonest), deadAddr)
	if err == nil {
		t.Fatalf("Go 版连不上必须失败:\n%s", out)
	}
	if !strings.Contains(out, "探测 Go 版 "+deadAddr+" 失败") || strings.Contains(out, "Go 版待实现") {
		t.Errorf("输出没有明确指出探测失败，或者误判成了待实现:\n%s", out)
	}
}

// realOracleLeaves 是「两台官方版零差异」自检挑的只读叶子：大响应体、带规则集的随机值、状态查询、固定文案各有代表。
var realOracleLeaves = []string{"getApiList", "getMediaList", "getServerConfig", "getThreadsLoad", "isMediaOnline", "version"}

// sideOf 把一台自己启动的服务整理成子进程要连的一侧：回环地址加 HTTP 端口，以及它的 api.secret。
func sideOf(srv harness.Server) selfSide {
	return selfSide{addr: net.JoinHostPort("127.0.0.1", strconv.Itoa(srv.Ports().HTTP)), secret: srv.Secret()}
}

// TestAPIDiffSelf_twoOraclesZeroDiff 验证两台全新启动的官方版互相比对是零差异：说明规则集抹掉了随机值，
// 工具自己不会制造差异。需要 Docker，只在 ZLM_TARGET=oracle 时运行；对 Go 版或没有 Docker 时跳过。
func TestAPIDiffSelf_twoOraclesZeroDiff(t *testing.T) {
	target, err := harness.TargetFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if target != harness.TargetOracle {
		t.Skip("需要 ZLM_TARGET=oracle：本用例要启动两台官方版容器互相比对")
	}
	first := harness.StartServer(t, harness.StartOptions{})
	second := harness.StartServer(t, harness.StartOptions{})
	pattern := "^TestAPIDiff$/^readonly$/^(" + strings.Join(realOracleLeaves, "|") + ")$"
	out, runErr := runDualChild(t, pattern, sideOf(first), sideOf(second))
	if runErr != nil {
		t.Fatalf("两台官方版不该有差异: %v\n%s", runErr, out)
	}
	for _, leaf := range realOracleLeaves {
		if !strings.Contains(out, "--- PASS: TestAPIDiff/readonly/"+leaf) {
			t.Errorf("叶子 %s 没有通过:\n%s", leaf, out)
		}
	}
}
