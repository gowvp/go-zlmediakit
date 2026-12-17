package harness

// caseT 是 Case 依赖的 testing 能力子集：*testing.T 满足它，单元测试用记录型假实现注入，
// 这样不用起真实的测试进程也能拿到每一次 Errorf 的完整文本。
type caseT interface {
	Helper()
	Name() string
	Errorf(format string, args ...any)
	Fatalf(format string, args ...any)
	Logf(format string, args ...any)
	Failed() bool
	TempDir() string
}
