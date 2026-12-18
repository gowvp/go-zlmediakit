package harness

import (
	"slices"
	"strconv"
	"testing"
)

// TestStartOptions_threadsOrDefault 覆盖：没指定（0、负数）用固定的 ConformanceThreadCount，指定了用指定值。
func TestStartOptions_threadsOrDefault(t *testing.T) {
	cases := map[int]int{0: ConformanceThreadCount, -3: ConformanceThreadCount, 1: 1, 2: 2, 6: 6}
	for in, want := range cases {
		if got := (StartOptions{Threads: in}).threadsOrDefault(); got != want {
			t.Fatalf("Threads=%d 得到 %d，想要 %d", in, got, want)
		}
	}
}

// TestOracleMediaServerArgs_threads 覆盖：-t 后面跟的是传入的线程数，其余参数不变。
func TestOracleMediaServerArgs_threads(t *testing.T) {
	for _, n := range []int{1, 4, 6} {
		args := oracleMediaServerArgs(n)
		i := slices.Index(args, "-t")
		if i < 0 || args[i+1] != strconv.Itoa(n) {
			t.Fatalf("threads=%d 的参数 = %v", n, args)
		}
		if !slices.Contains(args, "-c") || !slices.Contains(args, "-s") {
			t.Fatalf("缺少 -c 或 -s：%v", args)
		}
	}
}

// TestLocalOnlyReason_threads 覆盖：指定了 -t 的用例必须由测试台自己启动服务，外部地址模式下说明原因并跳过。
func TestLocalOnlyReason_threads(t *testing.T) {
	if localOnlyReason(CaseOptions{Start: StartOptions{Threads: 2}}) == "" {
		t.Fatal("指定 Threads 应当要求自启服务")
	}
	if localOnlyReason(CaseOptions{}) != "" {
		t.Fatal("没指定 Threads 不应该限制")
	}
}
