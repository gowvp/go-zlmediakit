package ffmpeg

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
)

const (
	// 预留地址只用于识别非本机目标，测试子进程只连回本机的控制端口。
	sourceDst = "rtmp://192.0.2.1/live/out"
	// 控制连接设有上限，避免测试中途失败后留下子进程。
	sourceWait    = 5 * time.Second
	sourceControl = "ZLM_TEST_SOURCE_CONTROL"
	sourceDir     = "ZLM_TEST_SOURCE_DIR"
	sourceHelper  = `%s -test.run=^TestReproHelperPid$ -- %s %s`
)

// TestReproHelperPid 把实际 PID 和参数回传给测试端，收到退出码或控制连接断开才退出。
func TestReproHelperPid(t *testing.T) {
	address := os.Getenv(sourceControl)
	if address == "" {
		return
	}
	c, err := net.DialTimeout("tcp", address, sourceWait)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.SetDeadline(time.Now().Add(2 * sourceWait)); err != nil {
		t.Fatal(err)
	}
	pid := strconv.Itoa(os.Getpid())
	args := strings.Join(os.Args[3:], "|")
	if err := os.WriteFile(filepath.Join(os.Getenv(sourceDir), "pid-"+pid), []byte(args), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintln(os.Stdout, "marker "+pid); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintln(c, pid); err != nil {
		t.Fatal(err)
	}
	var code int
	if _, err := fmt.Fscan(c, &code); err != nil && !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	os.Exit(code)
}

type sourceTest struct {
	*SourceManager
	dir string
	ln  *net.TCPListener
}

// newSourceTest 隔离每次测试的进程、输出与配置，仅对被控子进程取消 race 的额外退出延迟。
func newSourceTest(t *testing.T, restart string) *sourceTest {
	t.Helper()
	dir := t.TempDir()
	ln, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(sourceControl, ln.Addr().String())
	t.Setenv(sourceDir, dir)
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	cfg := config.New()
	if _, err := cfg.Update(map[string]string{"ffmpeg.log": filepath.Join(dir, "child"), "ffmpeg.restart_sec": restart}, nil, filepath.Join(dir, "config.ini")); err != nil {
		t.Fatal(err)
	}
	m := NewSourceManager(cfg)
	m.SetBin(os.Args[0])
	m.SetTemplate(sourceHelper)
	t.Cleanup(func() {
		m.DelSource(md5Hex(sourceDst))
		if err := ln.Close(); err != nil {
			t.Error(err)
		}
	})
	return &sourceTest{m, dir, ln}
}

// child 等待进程报告就绪并读回参数，避免把进程尚未启动误判为没有泄漏。
func (s *sourceTest) child(t *testing.T, want string) (net.Conn, string) {
	t.Helper()
	deadline := time.Now().Add(sourceWait)
	if err := s.ln.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	c, err := s.ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := c.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := c.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(c).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	pid := strings.TrimSpace(line)
	data, err := os.ReadFile(filepath.Join(s.dir, "pid-"+pid))
	if err != nil || string(data) != want {
		t.Fatalf("pid=%s 参数=%q 期望=%q err=%v", pid, data, want, err)
	}
	return c, pid
}

// stopped 验证子进程确实断开控制连接，并按 PID 文件精确核对创建总数。
func (s *sourceTest) stopped(t *testing.T, c net.Conn, n int) {
	t.Helper()
	if _, err := c.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("进程未退出: %v", err)
	}
	files, err := filepath.Glob(filepath.Join(s.dir, "pid-*"))
	if err != nil || len(files) != n {
		t.Fatalf("进程数应为 %d，实际 %v，错误 %v", n, files, err)
	}
}

// add 在后台等待第一次添加结果，便于按进程就绪事件安排其他请求。
func (s *sourceTest) add(src string) <-chan error {
	result := make(chan error, 1)
	go func() {
		key, err := s.AddSource(src, sourceDst, 1200, false, false, "")
		if err == nil && key != md5Hex(sourceDst) {
			err = fmt.Errorf("任务键错误 %s", key)
		}
		result <- err
	}()
	return result
}

// TestReproConcurrentSameDst 验证同一目标启动时复用任务，删除后唯一进程确实退出。
func TestReproConcurrentSameDst(t *testing.T) {
	s := newSourceTest(t, "0")
	first := s.add("first")
	c, pid := s.child(t, "first|"+sourceDst)
	t.Logf("首个进程 PID=%s", pid)
	second := s.add("second")
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if err := <-second; err != nil {
		t.Fatal(err)
	}
	if !s.DelSource(md5Hex(sourceDst)) || s.DelSource(md5Hex(sourceDst)) {
		t.Fatal("重复删除结果错误")
	}
	s.stopped(t, c, 1)
}

// TestSourcePendingFailure 首进程尚未失败时重复添加必须立即成功，稍后失败只能清掉这一代任务。
func TestSourcePendingFailure(t *testing.T) {
	s := newSourceTest(t, "0")
	first := s.add("fail")
	c, pid := s.child(t, "fail|"+sourceDst)
	t.Logf("发生失败的进程 PID=%s", pid)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if items := s.ListSource(); len(items) != 1 || items[0]["src_url"] != "fail" {
				t.Errorf("待启动列表 %v", items)
			}
			if err := <-s.add("other"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if _, err := fmt.Fprintln(c, 7); err != nil {
		t.Fatal(err)
	}
	if err := <-first; err == nil || err.Error() != "ffmpeg已经退出,exit code = 7" {
		t.Fatalf("首次添加 %v", err)
	}
	if s.ListSource() != nil || s.DelSource(md5Hex(sourceDst)) {
		t.Fatal("失败后仍有记录")
	}
	s.stopped(t, c, 1)
}

// TestSourceReplace 删除启动中的进程并立刻换源，旧进程回收不能误删新记录。
func TestSourceReplace(t *testing.T) {
	s := newSourceTest(t, "0")
	first := s.add("old")
	c, pid := s.child(t, "old|"+sourceDst)
	key := md5Hex(sourceDst)
	if !s.DelSource(key) {
		t.Fatal("启动时删除失败")
	}
	next := s.add("new")
	other, id := s.child(t, "new|"+sourceDst)
	if pid == id || <-first == nil {
		t.Fatal("旧进程未取消")
	}
	if err := <-next; err != nil {
		t.Fatal(err)
	}
	if items := s.ListSource(); len(items) != 1 || items[0]["src_url"] != "new" {
		t.Fatalf("换源结果 %v", items)
	}
	s.stopped(t, c, 2)
	if !s.DelSource(key) {
		t.Fatal("删除新源失败")
	}
	s.stopped(t, other, 2)
}

// TestSourceRestart 从配置加载命令和重启周期，核对受控进程的实参、PID 和退出回收。
// 允许超长：每组需要连续观察两个进程和对应日志，拆开后无法区分自然退出和定时重启。
func TestSourceRestart(t *testing.T) {
	for _, restart := range []string{"0", "1"} {
		t.Run(restart, func(t *testing.T) {
			s := newSourceTest(t, "0")
			s.SetTemplate("")
			if _, err := s.cfg.Update(map[string]string{
				"ffmpeg.cmd":         `%s -test.run=^TestReproHelperPid$ -- "%s"`,
				"ffmpeg.restart_sec": restart,
			}, nil, filepath.Join(s.dir, "config.ini")); err != nil {
				t.Fatal(err)
			}
			key, err := s.AddSource("带 空格", sourceDst, 200, false, false, "missing")
			if err != nil {
				t.Fatal(err)
			}
			c, pid := s.child(t, "带 空格")
			if restart == "0" {
				if _, err := fmt.Fprintln(c, 7); err != nil {
					t.Fatal(err)
				}
			}
			next, id := s.child(t, "带 空格")
			if id == pid || len(s.ListSource()) != 1 || !s.DelSource(key) {
				t.Fatal("重启后登记错误")
			}
			s.stopped(t, c, 2)
			s.stopped(t, next, 2)
			logs, err := filepath.Glob(filepath.Join(s.dir, "child*"))
			if err != nil || len(logs) != 2 {
				t.Fatalf("日志 %v err=%v", logs, err)
			}
			var content string
			for _, name := range logs {
				data, err := os.ReadFile(name)
				if err != nil {
					t.Fatal(err)
				}
				content += string(data)
			}
			if !strings.Contains(content, "marker "+pid) || !strings.Contains(content, "marker "+id) {
				t.Fatalf("子进程日志 %q", content)
			}
		})
	}
}

// 同时换模板和解析模板，检查测试用配置接口在读锁外是否安全。
func TestSourceTemplateRace(t *testing.T) {
	mgr := NewSourceManager(config.New())
	var wg sync.WaitGroup
	wg.Go(func() {
		for range 1000 {
			mgr.SetTemplate("%s %s %s")
			mgr.SetBin("test")
		}
	})
	for range 1000 {
		mgr.resolveTemplate("")
	}
	wg.Wait()
	bin, tmpl := mgr.resolveTemplate("ffmpeg.missing")
	if bin != "test" || tmpl != "%s %s %s" {
		t.Fatalf("模板未回退: %q %q", bin, tmpl)
	}
}

// TestSourceLog 官方在本机协议判断之前启动命令，拒绝推流时也应能追到启动日志。
func TestSourceLog(t *testing.T) {
	s := newSourceTest(t, "0")
	s.SetTemplate("%s " + helperFlag + " " + helperSleep + " %s %s")
	const dst = "rtmps://127.0.0.1/live/denied"
	if _, err := s.AddSource("input", dst, 500, false, false, ""); err == nil || err.Error() != "本服务只支持rtmp/rtsp/srt推流" {
		t.Fatalf("本机协议判定 %v", err)
	}
	name, content := onlyLog(t, filepath.Join(s.dir, "child"))
	if !strings.Contains(content, dst) {
		t.Fatalf("日志 %s 缺少命令 %q", name, content)
	}
	if s.ListSource() != nil {
		t.Fatal("错误任务未清空")
	}
}

// TestSourceExitCodes 验证正常结束与非零退出均保留原值，每次测试都使用独立任务表。
func TestSourceExitCodes(t *testing.T) {
	for _, code := range []string{"0", "7"} {
		t.Run(code, func(t *testing.T) {
			s := newSourceTest(t, "0")
			s.SetTemplate("%s " + helperFlag + " " + helperExit + " %s %s")
			if _, err := s.AddSource(code, sourceDst, 500, false, false, ""); err == nil || err.Error() != "ffmpeg已经退出,exit code = "+code {
				t.Fatalf("退出值 %s，错误 %v", code, err)
			}
			if s.ListSource() != nil {
				t.Fatal("退出后仍有登记")
			}
		})
	}
}
