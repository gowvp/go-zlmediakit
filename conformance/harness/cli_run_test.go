package harness

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// 辅助进程在“已经开始运行”时创建的标记文件名；测试靠它知道子进程已经输出完毕，再去取消。
const cliStartedMarker = "started"

// cliHelper 是测试二进制被当作 MediaServer 命令行运行时的行为，由第一个参数决定：
// out <退出码> 输出 OUT 和 ERR 后退出；hang 输出 partial、创建标记文件后一直不退出；
// kill 杀死自己；tree 打印工作目录和运行目录布局。
func cliHelper(args []string) {
	switch args[0] {
	case "out":
		code, err := strconv.Atoi(args[1])
		if err != nil {
			panic(err)
		}
		mustWrite(os.Stdout, "OUT")
		mustWrite(os.Stderr, "ERR")
		os.Exit(code)
	case "hang":
		mustWrite(os.Stdout, "partial")
		if err := os.WriteFile(cliStartedMarker, nil, 0o644); err != nil {
			panic(err)
		}
		blockUntilKilled()
	case "kill":
		self, err := os.FindProcess(os.Getpid())
		if err != nil {
			panic(err)
		}
		if err := self.Kill(); err != nil {
			panic(err)
		}
		blockUntilKilled()
	case "tree":
		printTree()
	}
	os.Exit(0)
}

// blockUntilKilled 让辅助进程一直不退出，等父进程杀它。用带定时器的睡眠而不是 select {}：
// 后者在没有别的协程时会被运行时判成死锁而自己崩溃退出，父进程就看不到“被取消”了。
func blockUntilKilled() { time.Sleep(time.Hour) }

// printTree 打印当前工作目录，以及运行目录里几个关键文件是否存在。
func printTree() {
	wd, err := os.Getwd()
	if err != nil {
		panic(err)
	}
	mustWrite(os.Stdout, "cwd="+wd+"\n")
	for _, rel := range []string{"www/index.html", "default.pem", "../conf/config.ini", "log"} {
		_, statErr := os.Stat(rel)
		mustWrite(os.Stdout, rel+"="+strconv.FormatBool(statErr == nil)+"\n")
	}
}

// mustWrite 往文件里写一段文字，失败就 panic，让辅助进程以非零退出码结束而不是悄悄少输出。
func mustWrite(f *os.File, text string) {
	if _, err := f.WriteString(text); err != nil {
		panic(err)
	}
}

// helperCLIArgs 返回让测试二进制按 cliHelper 的某个模式运行的命令行参数，并设好环境变量。
// GORACE 让竞态检测版的子进程正常退出时不再多睡 1 秒，否则每个退出码为 0 的用例都要慢 1 秒。
func helperCLIArgs(t *testing.T, mode ...string) []string {
	t.Helper()
	t.Setenv("ZLM_HARNESS_HELPER", "cli")
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	return append([]string{"-test.run=^TestHelperProcess$", "--"}, mode...)
}

// TestRunCLIProcess_exitCodesAndStreams 各种退出码都原样返回，标准输出和标准错误分开收集，退出码非零不是错误。
func TestRunCLIProcess_exitCodesAndStreams(t *testing.T) {
	for _, code := range []int{0, 1, 2, 125} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			res, err := runCLIProcess(context.Background(), os.Args[0], helperCLIArgs(t, "out", strconv.Itoa(code)), t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if res.ExitCode != code || string(res.Stdout) != "OUT" || string(res.Stderr) != "ERR" {
				t.Fatalf("结果 %d %q %q", res.ExitCode, res.Stdout, res.Stderr)
			}
		})
	}
}

// TestRunCLIProcess_cancelKeepsPartialOutput 被取消时返回错误，错误里带着已经收到的输出，结果里也保留它们。
func TestRunCLIProcess_cancelKeepsPartialOutput(t *testing.T) {
	dir := t.TempDir()
	args := helperCLIArgs(t, "hang")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		deadline := time.Now().Add(30 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(filepath.Join(dir, cliStartedMarker)); err == nil {
				break
			}
			time.Sleep(5 * time.Millisecond) // 轮询等子进程创建标记文件，有 30 秒的总上限
		}
		cancel()
	}()
	res, err := runCLIProcess(ctx, os.Args[0], args, dir)
	if err == nil || !strings.Contains(err.Error(), "超时或被取消: context canceled") || !strings.Contains(err.Error(), "stdout: partial") {
		t.Fatalf("错误不对: %v", err)
	}
	if string(res.Stdout) != "partial" {
		t.Fatalf("结果里应保留已收到的输出: %q", res.Stdout)
	}
}

// TestRunCLIProcess_deadlineIsAnError 超过截止时间同样是错误，而不是某个退出码。
func TestRunCLIProcess_deadlineIsAnError(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancel()
	_, err := runCLIProcess(ctx, os.Args[0], helperCLIArgs(t, "hang"), t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "超时或被取消: context deadline exceeded") {
		t.Fatalf("错误不对: %v", err)
	}
}

// TestRunCLIProcess_signalKilled 被信号杀死拿不到真实退出码，必须报错而不是返回 -1。
func TestRunCLIProcess_signalKilled(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 上没有信号终止，被杀进程的退出码是 1")
	}
	_, err := runCLIProcess(context.Background(), os.Args[0], helperCLIArgs(t, "kill"), t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "被信号终止") {
		t.Fatalf("错误不对: %v", err)
	}
}

// TestRunCLIProcess_startFailure 命令不存在时返回带命令名的启动错误。
func TestRunCLIProcess_startFailure(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "no-such-binary")
	_, err := runCLIProcess(context.Background(), bin, nil, "")
	if err == nil || !strings.HasPrefix(err.Error(), "运行 "+bin+": ") {
		t.Fatalf("错误不对: %v", err)
	}
}

// TestRunCLIProcess_runsInGivenDir 进程的工作目录就是调用方给的目录。
func TestRunCLIProcess_runsInGivenDir(t *testing.T) {
	dir := t.TempDir()
	res, err := runCLIProcess(context.Background(), os.Args[0], helperCLIArgs(t, "tree"), dir)
	if err != nil {
		t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	got, _, _ := strings.Cut(strings.TrimPrefix(string(res.Stdout), "cwd="), "\n")
	if got, err = filepath.EvalSymlinks(got); err != nil || got != want {
		t.Fatalf("工作目录 %q（错误 %v），期望 %q", got, err, want)
	}
}

// TestOracleCLIArgs 官方版命令行的 docker 参数逐项核对：一次性容器、测试标签、唯一名字、平台、镜像、可执行文件和用户参数。
func TestOracleCLIArgs(t *testing.T) {
	got := oracleCLIArgs("zlm-test-1-2", time.Unix(1700000000, 0), []string{"-v", "--help"})
	want := []string{
		"run", "--rm", "--name", "zlm-test-1-2",
		"--label", DockerLabelKey + "=" + DockerLabelValue,
		"--label", DockerLabelCreated + "=1700000000",
		"--platform", OraclePlatform(), OracleImage(), "./MediaServer", "-v", "--help",
	}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("参数不符\n期望 %q\n实际 %q", want, got)
	}
}

// TestCheckDockerRunResult 退出码 125 是 docker 自己出错，报错里带 stderr；其他退出码交给用例比对。
func TestCheckDockerRunResult(t *testing.T) {
	err := checkDockerRunResult(CLIResult{ExitCode: 125, Stderr: []byte("  daemon refused\n")})
	if err == nil || err.Error() != "docker run 失败（退出码 125）: daemon refused" {
		t.Fatalf("错误不对: %v", err)
	}
	for _, code := range []int{0, 1, 124, 126} {
		if err := checkDockerRunResult(CLIResult{ExitCode: code}); err != nil {
			t.Fatalf("退出码 %d 不应报错: %v", code, err)
		}
	}
}

// fakeModuleRoot 造一个最小的模块根目录：底稿配置、www 目录和证书，够 Go 版命令行运行目录使用。
func fakeModuleRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for rel, text := range map[string]string{"conf/config.ini": "[general]\nx=1\n", "www/index.html": "hi", "default.pem": "pem"} {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// TestGoCLIRunner_freshTreeEachRun 每次运行都在全新的目录里：工作目录是 bin/，旁边有 conf/config.ini，
// 目录里有 www 和证书；运行结束目录被删除；二进制只在第一次运行时才取。
func TestGoCLIRunner_freshTreeEachRun(t *testing.T) {
	root := fakeModuleRoot(t)
	builds := 0
	run := newGoCLIRunner(func() string { builds++; return os.Args[0] }, root)
	if builds != 0 {
		t.Fatalf("创建运行函数时就取了二进制")
	}
	var cwds []string
	for range 2 {
		res, err := run(context.Background(), helperCLIArgs(t, "tree"))
		if err != nil {
			t.Fatal(err)
		}
		out := string(res.Stdout)
		for _, line := range []string{"www/index.html=true", "default.pem=true", "../conf/config.ini=true", "log=true"} {
			if !strings.Contains(out, "\n"+line+"\n") {
				t.Fatalf("运行目录里缺少 %s:\n%s", line, out)
			}
		}
		cwd, _, _ := strings.Cut(strings.TrimPrefix(out, "cwd="), "\n")
		cwds = append(cwds, cwd)
	}
	if builds != 2 || cwds[0] == cwds[1] || filepath.Base(cwds[0]) != "bin" {
		t.Fatalf("构建次数 %d，工作目录 %q", builds, cwds)
	}
	for _, cwd := range cwds {
		if _, err := os.Stat(filepath.Dir(cwd)); !os.IsNotExist(err) {
			t.Fatalf("运行结束后目录 %s 还在（%v）", filepath.Dir(cwd), err)
		}
	}
}

// TestGoCLIRunner_missingBaseConfig 模块根目录里没有底稿配置时直接报错，不运行二进制，也不留下运行目录。
func TestGoCLIRunner_missingBaseConfig(t *testing.T) {
	root := t.TempDir()
	run := newGoCLIRunner(func() string { t.Fatal("不该取二进制"); return "" }, root)
	_, err := run(context.Background(), []string{"-v"})
	if err == nil || !strings.HasPrefix(err.Error(), "读取底稿 config.ini: ") {
		t.Fatalf("错误不对: %v", err)
	}
	if entries, readErr := os.ReadDir(filepath.Join(root, "tmp")); readErr != nil || len(entries) != 0 {
		t.Fatalf("不该留下运行目录: %v %v", entries, readErr)
	}
}

// TestGoCLIRunner_setupFailures 运行目录建不出来、www 或证书缺失时直接报错，不运行二进制，也不留下运行目录。
func TestGoCLIRunner_setupFailures(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, root string)
		want  string // 错误文字里应有的片段，空表示只要求报错
	}{
		{"临时目录的位置被文件占了", func(t *testing.T, root string) {
			if err := os.WriteFile(filepath.Join(root, "tmp"), []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, ""}, // 各系统的报错文字不同，这一项只要求报错
		{"缺少 www 目录", func(t *testing.T, root string) {
			if err := os.RemoveAll(filepath.Join(root, "www")); err != nil {
				t.Fatal(err)
			}
		}, "www"},
		{"缺少证书", func(t *testing.T, root string) {
			if err := os.Remove(filepath.Join(root, "default.pem")); err != nil {
				t.Fatal(err)
			}
		}, "default.pem"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := fakeModuleRoot(t)
			c.setup(t, root)
			run := newGoCLIRunner(func() string { t.Fatal("不该取二进制"); return "" }, root)
			_, err := run(context.Background(), []string{"-v"})
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("错误 = %v，期望含 %q", err, c.want)
			}
			if entries, readErr := os.ReadDir(filepath.Join(root, "tmp")); readErr == nil && len(entries) != 0 {
				t.Fatalf("不该留下运行目录: %v", entries)
			}
		})
	}
}

// TestMapExeDirToOracle 验证路径映射：目录换成 /opt/media/bin/，对齐空格按最长默认值重新补，没有路径的输出不动。
func TestMapExeDirToOracle(t *testing.T) {
	in := "  -c  --config   有参  默认:/tmp/a/b/config.ini  选填  配置\n" +
		"  -t  --threads  有参  默认:8                      选填  线程\n"
	want := "  -c  --config   有参  默认:/opt/media/bin/config.ini  选填  配置\n" +
		"  -t  --threads  有参  默认:8                          选填  线程\n"
	if got := string(mapExeDirToOracle([]byte(in), "/tmp/a/b/")); got != want {
		t.Errorf("映射结果不对:\n%s\n期望:\n%s", got, want)
	}
	plain := []byte("编译日期: x\n")
	if got := mapExeDirToOracle(plain, "/tmp/a/b/"); string(got) != string(plain) {
		t.Errorf("没有路径的输出被改动: %q", got)
	}
}
