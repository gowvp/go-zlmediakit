package harness

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestNewCase_buildsEnvironment 不启动服务的 NewCase 按环境变量和选项搭好环境：
// 目标取自 ZLM_TARGET，金样路径是 testdata/golden/<包>/<用例名>.json（子测试名里的 / 换成 __），
// 没有服务和 Hook 接收器，结束时自动登记 Finish。
func TestNewCase_buildsEnvironment(t *testing.T) {
	t.Setenv("ZLM_TARGET", "go")
	unsetEnvForTest(t, "ZLM_RECORD")
	golden := func(pkg, name string) string {
		return filepath.Join(ModuleRoot(t), "testdata", "golden", filepath.FromSlash(pkg), name+".json")
	}
	t.Run("default", func(t *testing.T) {
		c := NewCase(t, CaseOptions{NoServer: true})
		c.aborted = true // 本用例只看构造结果、没有观测；标成被终止，清理时就不会报“没有任何观测”
		if want := golden(defaultGoldenPackage, "TestNewCase_buildsEnvironment__default"); c.env.golden != want {
			t.Errorf("金样路径 = %q，期望 %q", c.env.golden, want)
		}
		if c.env.target != TargetGo || c.env.recording {
			t.Errorf("目标 = %v，录制 = %v", c.env.target, c.env.recording)
		}
		if c.Server() != nil || c.env.hook != nil {
			t.Errorf("NoServer 不应启动服务和 Hook 接收器: %v %v", c.Server(), c.env.hook)
		}
		if c.env.runCLI == nil || c.env.vars == nil {
			t.Errorf("命令行运行函数和变量表都应当准备好: %v %v", c.env.runCLI == nil, c.env.vars == nil)
		}
	})
	t.Run("custom", func(t *testing.T) {
		c := NewCase(t, CaseOptions{NoServer: true, Name: "custom.name-1", Package: "other/pkg"})
		c.aborted = true // 同上：只看构造结果
		if want := golden("other/pkg", "custom.name-1"); c.env.golden != want {
			t.Errorf("金样路径 = %q，期望 %q", c.env.golden, want)
		}
	})
	t.Run("cleanup", func(t *testing.T) {
		var c *Case
		t.Run("inner", func(t *testing.T) {
			c = NewCase(t, CaseOptions{NoServer: true})
			c.aborted = true // 同上：只看构造结果
		})
		if !c.finished {
			t.Error("子测试结束后 Finish 应当已经被自动调用")
		}
	})
}

// TestNewCase_recordsOnlyForOracle ZLM_RECORD=1 配 ZLM_TARGET=oracle 时用例进入录制模式、命令行走官方版容器；
// 没有 Docker 的机器上 NewCase 会按约定跳过，所以这个用例也会跳过。
func TestNewCase_recordsOnlyForOracle(t *testing.T) {
	t.Setenv("ZLM_TARGET", "oracle")
	t.Setenv("ZLM_RECORD", "1")
	c := NewCase(t, CaseOptions{NoServer: true})
	c.aborted = true // 只看构造结果
	if c.env.target != TargetOracle || !c.env.recording {
		t.Errorf("目标 = %v，录制 = %v", c.env.target, c.env.recording)
	}
}

// TestHelperNewCase 是 NewCase 失败用例的子进程入口：环境里没有 ZLM_HARNESS_HELPER=newcase 时立即返回。
// 输入合法时它安静地通过，输入不合法时 NewCase 用 Fatal 终止这个子进程里的测试。
func TestHelperNewCase(t *testing.T) {
	if os.Getenv("ZLM_HARNESS_HELPER") != "newcase" {
		return
	}
	c := NewCase(t, CaseOptions{NoServer: true, Name: os.Getenv("ZLM_HELPER_CASE_NAME")})
	c.aborted = true // 构造成功时没有观测，标成被终止，免得清理时报“没有任何观测”
}

// TestNewCase_rejectsBadSetup 环境变量或用例名不合法时 NewCase 终止用例并说明原因。
// NewCase 直接终止传进去的 *testing.T，所以放进子进程里跑；第一行是整套输入都合法的对照组，
// 保证子进程这条路本身是通的，后面的失败才是真的来自输入。
func TestNewCase_rejectsBadSetup(t *testing.T) {
	cases := []struct {
		name, target, record, caseName string
		want                           string // 空表示子进程应当成功
	}{
		{"合法的对照组", "go", "", "ok_name", ""},
		{"未知的目标", "docker", "", "", `未知的 ZLM_TARGET="docker"`},
		{"Go 版不能录制", "go", "1", "", "ZLM_RECORD=1 只能与 ZLM_TARGET=oracle 一起使用"},
		{"金样名含斜杠", "go", "", "a/b", `金样名含非法字符: "a/b"`},
		{"金样名含空格", "go", "", "a b", `金样名含非法字符: "a b"`},
		{"金样名含中文", "go", "", "用例", `金样名含非法字符: "用例"`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("ZLM_HARNESS_HELPER", "newcase")
			t.Setenv("ZLM_TARGET", c.target)
			t.Setenv("ZLM_RECORD", c.record)
			t.Setenv("ZLM_HELPER_CASE_NAME", c.caseName)
			t.Setenv("GORACE", "atexit_sleep_ms=0")
			res, err := runCLIProcess(context.Background(), os.Args[0], []string{"-test.run=^TestHelperNewCase$", "-test.v"}, "")
			if err != nil {
				t.Fatal(err)
			}
			out := string(res.Stdout) + string(res.Stderr)
			if c.want == "" {
				if res.ExitCode != 0 {
					t.Fatalf("合法输入应当成功，退出码 %d:\n%s", res.ExitCode, out)
				}
				return
			}
			if res.ExitCode == 0 || !strings.Contains(out, c.want) {
				t.Fatalf("应当失败并说明 %q，退出码 %d:\n%s", c.want, res.ExitCode, out)
			}
		})
	}
}
