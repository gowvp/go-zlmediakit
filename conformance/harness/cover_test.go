package harness

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// covprogPackage 是覆盖率开关测试用的小程序，相对模块根目录。
const covprogPackage = "./conformance/harness/testdata/covprog"

// shortCoverWait 是测试里代替 10 秒的“等进程正常退出”上限。
const shortCoverWait = 400 * time.Millisecond

// startCovprog 构建并启动测试替身进程，等它打印 ready（信号处理已装好）后返回。
// cover 决定是否用 -cover 构建；coverDir 非空时传给 GOCOVERDIR；mode 是 COVPROG_MODE。
func startCovprog(t *testing.T, cover bool, coverDir, mode string) *goServer {
	t.Helper()
	t.Setenv("COVPROG_MODE", mode)
	root := ModuleRoot(t)
	bin := filepath.Join(t.TempDir(), exeNameFor(runtime.GOOS, "covprog"))
	if err := buildGoBinary(root, covprogPackage, bin, cover); err != nil {
		t.Fatalf("构建 covprog: %v", err)
	}
	runRoot, binDir, confDir, err := createGoRunRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv, err := launchGoServerProcess(Ports{}, goLaunch{bin: bin, root: runRoot, binDir: binDir, confDir: confDir, coverDir: coverDir})
	if err != nil {
		t.Fatalf("启动 covprog: %v", err)
	}
	srv.coverWait = shortCoverWait
	waitForReady(t, srv)
	return srv
}

// waitForReady 轮询进程日志直到出现 ready；超时就让测试失败，不用固定睡眠。
func waitForReady(t *testing.T, srv *goServer) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(srv.Logs(), "ready") {
			return
		}
		if err := srv.Alive(); err != nil {
			t.Fatalf("covprog 提前退出: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("等待 covprog 就绪超时，日志: %q", srv.Logs())
}

// coverFiles 列出覆盖数据目录里指定前缀的文件。
func coverFiles(t *testing.T, dir, prefix string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, prefix+"*"))
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// closeServer 用 15 秒上限关闭服务，返回耗时和错误。
func closeServer(t *testing.T, srv *goServer) (time.Duration, error) {
	t.Helper()
	ctx, cancel := contextWithTimeout(15 * time.Second)
	defer cancel()
	start := time.Now()
	err := srv.Close(ctx)
	return time.Since(start), err
}

// TestCover_gracefulExitWritesData 设了覆盖率目录：进程先收到中断信号正常退出，目录里出现 covmeta 与 covcounters，
// 目录事先不存在也会被创建；重复 Close 不出错。
func TestCover_gracefulExitWritesData(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 上不收集黑盒覆盖率，见 docs/testing.md")
	}
	dir := filepath.Join(t.TempDir(), "不存在的目录", "cov")
	srv := startCovprog(t, true, dir, "exit")
	if _, err := closeServer(t, srv); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if len(coverFiles(t, dir, "covmeta.")) == 0 || len(coverFiles(t, dir, "covcounters.")) == 0 {
		t.Fatalf("目录里应有覆盖数据: meta=%v counters=%v", coverFiles(t, dir, "covmeta."), coverFiles(t, dir, "covcounters."))
	}
	if _, err := closeServer(t, srv); err != nil {
		t.Fatalf("重复 Close 应当无事发生: %v", err)
	}
}

// TestCover_twoRunsKeepBothData 两次启动写进同一个目录，数据互不覆盖。
func TestCover_twoRunsKeepBothData(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 上不收集黑盒覆盖率，见 docs/testing.md")
	}
	dir := t.TempDir()
	for range 2 {
		srv := startCovprog(t, true, dir, "exit")
		if _, err := closeServer(t, srv); err != nil {
			t.Fatalf("Close: %v", err)
		}
	}
	if n := len(coverFiles(t, dir, "covcounters.")); n < 2 {
		t.Fatalf("两次运行应各留一份计数文件，实际 %d 份", n)
	}
}

// TestCover_off 不设覆盖率目录：进程被直接停止，没有覆盖数据，也不会等待。
func TestCover_off(t *testing.T) {
	srv := startCovprog(t, false, "", "ignore")
	log := srv.cmd.Stdout.(*os.File)
	// Windows 和 Unix 对关闭后 Stat 的报错不同，直接检查失效的句柄。
	if fd := log.Fd(); fd != ^uintptr(0) {
		t.Errorf("子进程启动后父进程应关闭日志句柄，实际为 %v", fd)
	}
	elapsed, err := closeServer(t, srv)
	if err != nil {
		t.Fatalf("Close: %v", err)
	}
	if elapsed >= shortCoverWait {
		t.Fatalf("没有开关时应直接强杀，不该等 %v", elapsed)
	}
	if srv.Alive() == nil {
		t.Fatal("Close 之后进程应已退出")
	}
}

// TestCover_ignoredSignalIsKilledAfterTimeout 进程忽略退出信号：等满上限后被强杀，Close 不会挂住，也没有计数文件。
func TestCover_ignoredSignalIsKilledAfterTimeout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 上直接强杀，没有“先等正常退出”这一步")
	}
	dir := t.TempDir()
	srv := startCovprog(t, true, dir, "ignore")
	elapsed, err := closeServer(t, srv)
	if err != nil {
		t.Fatalf("Close: %v", err)
	}
	if elapsed < shortCoverWait || elapsed > 10*time.Second {
		t.Fatalf("应等满 %v 再强杀，实际 %v", shortCoverWait, elapsed)
	}
	if srv.Alive() == nil {
		t.Fatal("强杀之后进程应已退出")
	}
	if n := len(coverFiles(t, dir, "covcounters.")); n != 0 {
		t.Fatalf("被强杀的进程不会有计数文件，实际 %d 份", n)
	}
}

// TestCoverDirFromEnv 环境变量为空表示关闭；相对路径转成绝对路径。
func TestCoverDirFromEnv(t *testing.T) {
	t.Setenv("ZLM_COVER_DIR", "")
	if got, err := coverDirFromEnv(); got != "" || err != nil {
		t.Fatalf("空值: %q %v", got, err)
	}
	t.Setenv("ZLM_COVER_DIR", "   ")
	if got, err := coverDirFromEnv(); got != "" || err != nil {
		t.Fatalf("空白: %q %v", got, err)
	}
	t.Setenv("ZLM_COVER_DIR", "tmp/cov/bb")
	got, err := coverDirFromEnv()
	if err != nil || !filepath.IsAbs(got) || !strings.HasSuffix(filepath.ToSlash(got), "tmp/cov/bb") {
		t.Fatalf("相对路径: %q %v", got, err)
	}
}

// TestBuildGoBinary_error 构建失败时错误里带上 go build 的输出，便于定位。
func TestBuildGoBinary_error(t *testing.T) {
	err := buildGoBinary(ModuleRoot(t), "./conformance/harness/testdata/没有这个包", filepath.Join(t.TempDir(), "x"), false)
	if err == nil || !strings.Contains(err.Error(), "没有这个包") {
		t.Fatalf("err=%v", err)
	}
}

// TestGoBinaryName 覆盖率构建用另一个文件名，避免和普通构建互相覆盖。
func TestGoBinaryName(t *testing.T) {
	if got := goBinaryName("linux", false); got != "MediaServer" {
		t.Fatal(got)
	}
	if got := goBinaryName("linux", true); got != "MediaServer-cover" {
		t.Fatal(got)
	}
	if got := goBinaryName("windows", true); got != "MediaServer-cover.exe" {
		t.Fatal(got)
	}
}
