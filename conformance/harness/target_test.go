package harness

import (
	"os"
	"strings"
	"testing"
)

// TestTargetFromEnv ZLM_TARGET 没设或写 go 是 Go 版，写 oracle 是官方版；首尾空白忽略；
// 大小写不同或别的值直接报错并带上原值，免得 CI 配置笔误悄悄跑成默认目标。
func TestTargetFromEnv(t *testing.T) {
	cases := []struct {
		name, value string
		set         bool
		want        Target
		wantErr     string
	}{
		{"没设置", "", false, TargetGo, ""},
		{"空字符串", "", true, TargetGo, ""},
		{"只有空白", "  \t", true, TargetGo, ""},
		{"go", "go", true, TargetGo, ""},
		{"oracle", "oracle", true, TargetOracle, ""},
		{"oracle 前后有空白", " oracle\n", true, TargetOracle, ""},
		{"attach", "attach", true, TargetAttach, ""},
		{"dual", "dual", true, TargetDual, ""},
		{"dual 大小写不同", "Dual", true, TargetGo, `未知的 ZLM_TARGET="Dual"`},
		{"大小写不同", "Oracle", true, TargetGo, `未知的 ZLM_TARGET="Oracle"`},
		{"别的值", "docker", true, TargetGo, `未知的 ZLM_TARGET="docker"`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.set {
				t.Setenv("ZLM_TARGET", c.value)
			} else {
				unsetEnvForTest(t, "ZLM_TARGET")
			}
			got, err := TargetFromEnv()
			if c.wantErr == "" {
				if err != nil || got != c.want {
					t.Fatalf("got=%v err=%v，期望 %v", got, err, c.want)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("错误 = %v，期望含 %q", err, c.wantErr)
			}
		})
	}
}

// TestRecordingEnabled 只有 ZLM_RECORD 恰好是 1 才算录制；录制只允许官方版目标，Go 版目标要报错。
func TestRecordingEnabled(t *testing.T) {
	cases := []struct {
		name, record string
		set          bool
		target       Target
		want         bool
		wantErr      string
	}{
		{"没设置，Go 版", "", false, TargetGo, false, ""},
		{"没设置，官方版", "", false, TargetOracle, false, ""},
		{"设为 0，官方版", "0", true, TargetOracle, false, ""},
		{"设为 true 不算", "true", true, TargetOracle, false, ""},
		{"设为 1，官方版", "1", true, TargetOracle, true, ""},
		{"设为 1，Go 版", "1", true, TargetGo, false, "ZLM_RECORD=1 只能与 ZLM_TARGET=oracle 一起使用"},
		{"设为 0，Go 版不报错", "0", true, TargetGo, false, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.set {
				t.Setenv("ZLM_RECORD", c.record)
			} else {
				unsetEnvForTest(t, "ZLM_RECORD")
			}
			got, err := RecordingEnabled(c.target)
			if got != c.want {
				t.Fatalf("录制 = %v，期望 %v", got, c.want)
			}
			if c.wantErr == "" && err != nil {
				t.Fatalf("不应报错: %v", err)
			}
			if c.wantErr != "" && (err == nil || err.Error() != c.wantErr) {
				t.Fatalf("错误 = %v，期望 %q", err, c.wantErr)
			}
		})
	}
}

// TestRequireDocker 只有 ZLM_REQUIRE_DOCKER 恰好是 1 才要求 Docker 必须可用。
func TestRequireDocker(t *testing.T) {
	cases := []struct {
		name, value string
		set         bool
		want        bool
	}{
		{"没设置", "", false, false},
		{"设为 0", "0", true, false},
		{"设为 true 不算", "true", true, false},
		{"设为 1", "1", true, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.set {
				t.Setenv("ZLM_REQUIRE_DOCKER", c.value)
			} else {
				unsetEnvForTest(t, "ZLM_REQUIRE_DOCKER")
			}
			if got := RequireDocker(); got != c.want {
				t.Fatalf("RequireDocker() = %v，期望 %v", got, c.want)
			}
		})
	}
}

// unsetEnvForTest 在当前测试里让环境变量处于“未设置”状态，测试结束后恢复原值。
// 先用 t.Setenv 登记恢复动作，再真正删除变量，因为 t.Setenv 只能把变量设成某个值。
func unsetEnvForTest(t *testing.T, name string) {
	t.Helper()
	t.Setenv(name, "")
	if err := os.Unsetenv(name); err != nil {
		t.Fatal(err)
	}
}

// TestTarget_stringAndExternal 目标的名字与 ZLM_TARGET 取值一致；只有 attach、dual 算外部服务。
func TestTarget_stringAndExternal(t *testing.T) {
	cases := []struct {
		target   Target
		name     string
		external bool
	}{
		{TargetGo, "go", false}, {TargetOracle, "oracle", false},
		{TargetAttach, "attach", true}, {TargetDual, "dual", true},
	}
	for _, c := range cases {
		if c.target.String() != c.name || c.target.External() != c.external {
			t.Errorf("%v: String=%q External=%v，期望 %q %v", int(c.target), c.target.String(), c.target.External(), c.name, c.external)
		}
	}
	if got := Target(99).String(); got != "Target(99)" {
		t.Errorf("未知目标的名字 = %q", got)
	}
}

// TestRecordingEnabled_externalTargets 外部地址模式不允许录制金样：录制只能对官方版自启容器做。
func TestRecordingEnabled_externalTargets(t *testing.T) {
	t.Setenv("ZLM_RECORD", "1")
	for _, target := range []Target{TargetAttach, TargetDual} {
		if _, err := RecordingEnabled(target); err == nil {
			t.Errorf("%v 下 ZLM_RECORD=1 应报错", target)
		}
	}
}

// TestParallelGoAllowed 只让本地 Go 对照在受控并行度内重叠，保护外部服务、录制和串行复现。
func TestParallelGoAllowed(t *testing.T) {
	for _, tc := range []struct {
		name, target, record string
		limit                int
		want                 bool
	}{
		{"未知目标", "bad", "", 4, false},
		{"非法录制", "go", "1", 4, false},
		{"官方比对", "oracle", "0", 4, false},
		{"官方录制", "oracle", "1", 4, false},
		{"外部服务", "attach", "", 4, false},
		{"双端服务", "dual", "", 4, false},
		{"串行复现", "go", "", 1, false},
		{"超过上限", "go", "", 5, false},
		{"默认目标", "", "", 2, true},
		{"达到上限", "go", "0", 4, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ZLM_TARGET", tc.target)
			t.Setenv("ZLM_RECORD", tc.record)
			if got := parallelGoAllowed(tc.limit); got != tc.want {
				t.Fatalf("并行许可 = %v，期望 %v", got, tc.want)
			}
		})
	}
}
