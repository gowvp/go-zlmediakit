package logx

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// testClock 是可手动拨动的时钟。
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

// newTestClock 创建一个从 2026-12-18 10:00（本地时间）开始的时钟。
func newTestClock() *testClock {
	return &testClock{t: time.Date(2026, 12, 18, 10, 0, 0, 0, time.Local)}
}

// now 返回时钟当前时间。
func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

// add 把时钟拨动 d（可以为负）。
func (c *testClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// newTestRolling 创建一个滚动日志，参数可调。
func newTestRolling(t *testing.T, dir string, clock *testClock, maxDay, maxCount int, maxSize int64) *rollingFile {
	t.Helper()
	rf, err := newRollingFile(rollingConfig{dir: dir, maxDay: maxDay, maxCount: maxCount, maxSize: maxSize, now: clock.now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := rf.Close(); err != nil {
			t.Error(err)
		}
	})
	return rf
}

// mustWrite 写一条日志，失败终止用例。
func mustWrite(t *testing.T, rf *rollingFile, s string) {
	t.Helper()
	if n, err := rf.Write([]byte(s)); err != nil || n != len(s) {
		t.Fatalf("Write = %d, %v", n, err)
	}
}

// touchLog 在目录里创建一个日志文件。
func touchLog(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestRolling_Size 文件超过大小上限后换新切片；检查大小有 60 秒的间隔，间隔内不会反复换文件。
func TestRolling_Size(t *testing.T) {
	dir := t.TempDir()
	clock := newTestClock()
	rf := newTestRolling(t, dir, clock, 7, 100, 50)
	big := strings.Repeat("x", 60)
	mustWrite(t, rf, big)
	if got := readDirNames(t, dir); !slices.Equal(got, []string{"2026-12-18_00.log"}) {
		t.Fatalf("第一次写入后文件 %v", got)
	}
	mustWrite(t, rf, big) // 第一次检查：超过上限，换到 _01
	mustWrite(t, rf, big) // 60 秒内不再检查，仍写 _01
	if got := readDirNames(t, dir); !slices.Equal(got, []string{"2026-12-18_00.log", "2026-12-18_01.log"}) {
		t.Fatalf("文件 %v", got)
	}
	clock.add(61 * time.Second)
	mustWrite(t, rf, big) // 间隔已过，_01 已超限，换到 _02
	if got := readDirNames(t, dir); len(got) != 3 || got[2] != "2026-12-18_02.log" {
		t.Fatalf("文件 %v", got)
	}
}

// TestRolling_ContinueIndex 启动时当天已有文件：接着最大序号写（追加），之后换文件从下一个序号开始；
// 其他日期的文件不影响序号。
func TestRolling_ContinueIndex(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"2026-12-18_00.log", "2026-12-18_05.log", "2026-12-17_09.log"} {
		touchLog(t, dir, n)
	}
	clock := newTestClock()
	rf := newTestRolling(t, dir, clock, 7, 100, 10)
	mustWrite(t, rf, "new-line-0123456789\n")
	data, err := os.ReadFile(filepath.Join(dir, "2026-12-18_05.log"))
	if err != nil || string(data) != "old\nnew-line-0123456789\n" {
		t.Fatalf("应追加到 _05: %v %q", err, data)
	}
	mustWrite(t, rf, "next\n") // 超过 10 字节，下一次检查换到 _06
	if _, err := os.Stat(filepath.Join(dir, "2026-12-18_06.log")); err != nil {
		t.Fatalf("应换到 _06: %v", err)
	}
}

// TestRolling_MaxCount 文件数超过上限时从最老的开始删，当前文件始终保留。
func TestRolling_MaxCount(t *testing.T) {
	dir := t.TempDir()
	clock := newTestClock()
	rf := newTestRolling(t, dir, clock, 7, 3, 5)
	for range 6 {
		mustWrite(t, rf, "0123456789")
		clock.add(61 * time.Second)
	}
	got := readDirNames(t, dir)
	if len(got) != 3 || got[2] != "2026-12-18_05.log" {
		t.Fatalf("应只剩最新 3 个: %v", got)
	}
}

// TestRolling_ByDay 超过保存天数的文件被删除；日期前进时序号归零；时钟回拨时序号不归零。
func TestRolling_ByDay(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"2026-12-12_00.log", "2026-12-15_00.log", "2026-12-16_03.log", "2026-12-17_00.log"} {
		touchLog(t, dir, n)
	}
	clock := newTestClock()
	rf := newTestRolling(t, dir, clock, 3, 100, 1<<20)
	mustWrite(t, rf, "today\n")
	// 今天 12-18，保存 3 天：12-15 及更早的被删（18 >= 15+3），12-16、12-17 保留。
	want := []string{"2026-12-16_03.log", "2026-12-17_00.log", "2026-12-18_00.log"}
	if got := readDirNames(t, dir); !slices.Equal(got, want) {
		t.Fatalf("清理后文件 %v，期望 %v", got, want)
	}
	clock.add(24 * time.Hour) // 12-19：日期前进，序号归零，12-16 过期
	mustWrite(t, rf, "tomorrow\n")
	want = []string{"2026-12-17_00.log", "2026-12-18_00.log", "2026-12-19_00.log"}
	if got := readDirNames(t, dir); !slices.Equal(got, want) {
		t.Fatalf("跨天后文件 %v，期望 %v", got, want)
	}
	clock.add(-48 * time.Hour) // 回拨到 12-17：序号不归零，继续用当前序号 1
	mustWrite(t, rf, "back\n")
	if _, err := os.Stat(filepath.Join(dir, "2026-12-17_01.log")); err != nil {
		t.Fatalf("回拨后序号应继续: %v", err)
	}
}

// TestRolling_ForeignFiles 目录里不认识的文件：不是 .log 的和子目录不碰；
// 是 .log 但名字没有日期的当作最老的文件，但清理按文件名字典序从头扫描、遇到第一个没过期的就停，
// 所以排在今天日志前面的（000.log）被清理，排在后面的（weird.log）留下（与官方版一致）。
func TestRolling_ForeignFiles(t *testing.T) {
	dir := t.TempDir()
	touchLog(t, dir, "readme.txt")
	touchLog(t, dir, "000.log")
	touchLog(t, dir, "weird.log")
	if err := os.Mkdir(filepath.Join(dir, "sub.log"), 0o755); err != nil {
		t.Fatal(err)
	}
	clock := newTestClock()
	rf := newTestRolling(t, dir, clock, 7, 100, 1<<20)
	mustWrite(t, rf, "x\n")
	want := []string{"2026-12-18_00.log", "readme.txt", "sub.log", "weird.log"}
	if got := readDirNames(t, dir); !slices.Equal(got, want) {
		t.Fatalf("文件 %v，期望 %v", got, want)
	}
}

// TestRolling_OpenFails 目标文件打不开（同名目录占位）：日志被丢弃但 Write 不报错，之后恢复正常。
func TestRolling_OpenFails(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "2026-12-18_00.log"), 0o755); err != nil {
		t.Fatal(err)
	}
	clock := newTestClock()
	rf := newTestRolling(t, dir, clock, 7, 100, 1<<20)
	mustWrite(t, rf, "dropped\n")
	clock.add(24 * time.Hour)
	mustWrite(t, rf, "kept\n")
	data, err := os.ReadFile(filepath.Join(dir, "2026-12-19_00.log"))
	if err != nil || string(data) != "kept\n" {
		t.Fatalf("第二天应恢复写入: %v %q", err, data)
	}
}

// TestRolling_Close 关闭幂等；从未写过就关闭也不出错；关闭后再写会重新打开文件而不是崩溃。
func TestRolling_Close(t *testing.T) {
	clock := newTestClock()
	rf := newTestRolling(t, t.TempDir(), clock, 7, 100, 1<<20)
	if err := rf.Close(); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, rf, "a\n")
	if err := rf.Close(); err != nil {
		t.Fatal(err)
	}
	if err := rf.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestRolling_Concurrent 并发写：多个 goroutine 同时写，-race 下无数据竞争，写入的行一条不丢。
func TestRolling_Concurrent(t *testing.T) {
	dir := t.TempDir()
	clock := newTestClock()
	rf := newTestRolling(t, dir, clock, 7, 100, 1<<30)
	const workers, perWorker = 8, 100
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			for i := range perWorker {
				mustWrite(t, rf, fmt.Sprintf("w%d-%d\n", w, i))
			}
		})
	}
	wg.Wait()
	data, err := os.ReadFile(filepath.Join(dir, "2026-12-18_00.log"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(data), "\n"); got != workers*perWorker {
		t.Fatalf("行数 %d，期望 %d", got, workers*perWorker)
	}
}
