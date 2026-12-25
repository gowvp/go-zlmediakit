package main

import (
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"runtime/metrics"
)

// TestRuntimeGCDefaults 验证新进程的实际运行时GC目标，不以编译命令环境变量当发布默认值。
func TestRuntimeGCDefaults(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  *string
		want uint64
	}{
		{"unset", nil, runtimeGCDefault},
		{"explicit", new("37"), 37},
		{"explicitOff", new("off"), ^uint64(0)},
		{"explicitEmpty", new(""), 100},
		{"explicitInvalid", new("not-a-percent"), 100},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestRuntimeGCChild$")
			cmd.Env = slices.DeleteFunc(os.Environ(), func(s string) bool {
				k, _, _ := strings.Cut(s, "=")
				return strings.EqualFold(k, "GOGC") || strings.EqualFold(k, "GOZLM_TEST_RUNTIME_GC_CHILD")
			})
			cmd.Env = append(cmd.Env, "GOZLM_TEST_RUNTIME_GC_CHILD=1")
			if tc.env != nil {
				cmd.Env = append(cmd.Env, "GOGC="+*tc.env)
			}
			out, err := cmd.CombinedOutput()
			if err != nil || !strings.Contains(string(out), fmt.Sprintf("RUNTIME_GC=%d\n", tc.want)) {
				t.Fatalf("actual runtime GC want %d: %s (%v)", tc.want, out, err)
			}
		})
	}
}

// TestRuntimeGCChild 在子进程调用与真实main相同的配置函数并读取Go运行时指标。
func TestRuntimeGCChild(t *testing.T) {
	if os.Getenv("GOZLM_TEST_RUNTIME_GC_CHILD") != "1" {
		return
	}
	configureRuntimeGC()
	sample := []metrics.Sample{{Name: "/gc/gogc:percent"}}
	metrics.Read(sample)
	fmt.Printf("RUNTIME_GC=%d\n", sample[0].Value.Uint64())
}
