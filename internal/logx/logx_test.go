package logx

import (
	"bytes"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fixedNow 返回一个固定时间的时钟，用来让日志文件名可预测。
func fixedNow() func() time.Time {
	t := time.Date(2026, 12, 18, 10, 0, 0, 0, time.Local)
	return func() time.Time { return t }
}

// readDirNames 返回目录里全部文件名（已排序）。
func readDirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// TestLevelFromUpstream 官方版 0~4 对应 slog 的 -8、-4、0、4、8，越界的值夹到两端。
func TestLevelFromUpstream(t *testing.T) {
	tests := []struct {
		in   int
		want slog.Level
	}{
		{math.MinInt, -8}, {-1, -8}, {0, -8}, {1, -4}, {2, 0}, {3, 4}, {4, 8}, {5, 8}, {math.MaxInt, 8},
	}
	for _, tc := range tests {
		if got := LevelFromUpstream(tc.in); got != tc.want {
			t.Errorf("LevelFromUpstream(%d) = %d，期望 %d", tc.in, got, tc.want)
		}
	}
	if LevelTrace != -8 || LevelDebug != -4 || LevelInfo != 0 || LevelWarn != 4 || LevelError != 8 {
		t.Fatal("级别常量与官方版映射不一致")
	}
}

// TestNew_LevelFilter 选项 0 到 4 各自过滤掉该过滤的：级别低于选项的日志不出现，不低于的都出现。
func TestNew_LevelFilter(t *testing.T) {
	names := []string{"trace-msg", "debug-msg", "info-msg", "warn-msg", "error-msg"}
	for lv := range 5 {
		var buf bytes.Buffer
		l, closer, err := New(Options{Level: lv, Console: &buf})
		if err != nil {
			t.Fatal(err)
		}
		Trace(l, names[0])
		l.Debug(names[1])
		l.Info(names[2])
		l.Warn(names[3])
		l.Error(names[4])
		if err := closer.Close(); err != nil {
			t.Fatal(err)
		}
		for i, name := range names {
			if got, want := strings.Contains(buf.String(), name), i >= lv; got != want {
				t.Errorf("level=%d: %s 出现=%v，期望 %v", lv, name, got, want)
			}
		}
		if lv == 0 && !strings.Contains(buf.String(), "level=TRACE") {
			t.Errorf("Trace 级别应显示为 TRACE: %s", buf.String())
		}
	}
}

// TestNew_LogDir 日志目录不存在时自动创建，并按「日期_序号.log」写出文件，控制台同时有输出。
func TestNew_LogDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a", "log")
	var console bytes.Buffer
	l, closer, err := New(Options{Level: 1, Dir: dir, Console: &console, Now: fixedNow()})
	if err != nil {
		t.Fatal(err)
	}
	l.Info("hello-file")
	if err := closer.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "2026-12-18_00.log"))
	if err != nil || !strings.Contains(string(data), "hello-file") {
		t.Fatalf("日志文件内容不对: %v %q", err, data)
	}
	if !strings.Contains(console.String(), "hello-file") {
		t.Fatal("控制台也应有输出")
	}
}

// TestNew_NoDir 目录为空时只输出控制台，不创建任何文件；默认控制台是标准输出（这里只验证不 panic）。
func TestNew_NoDir(t *testing.T) {
	var buf bytes.Buffer
	l, closer, err := New(Options{Level: 2, Console: &buf})
	if err != nil {
		t.Fatal(err)
	}
	l.Info("only-console")
	if !strings.Contains(buf.String(), "only-console") || closer.Close() != nil {
		t.Fatal("只写控制台的日志器工作不正常")
	}
	l2, c2, err := New(Options{Level: 4})
	if err != nil || l2 == nil || c2.Close() != nil {
		t.Fatalf("默认控制台创建失败: %v", err)
	}
}

// TestNew_BadDir 日志目录创建不了（路径上有个普通文件）：返回错误，但日志器仍可用，只写控制台。
func TestNew_BadDir(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	l, closer, err := New(Options{Level: 1, Dir: filepath.Join(blocker, "log"), Console: &buf})
	if err == nil {
		t.Fatal("目录不可创建时应返回错误")
	}
	l.Info("still-works")
	if !strings.Contains(buf.String(), "still-works") || closer.Close() != nil {
		t.Fatal("目录不可用时日志器应继续只写控制台")
	}
}

// TestNew_ReuseDir 同一个目录重复创建（模拟重启）：当天的日志接着写进同一个文件，不丢旧内容。
func TestNew_ReuseDir(t *testing.T) {
	dir := t.TempDir()
	for i := range 2 {
		l, closer, err := New(Options{Level: 1, Dir: dir, Console: &bytes.Buffer{}, Now: fixedNow()})
		if err != nil {
			t.Fatal(err)
		}
		l.Info(fmt.Sprintf("run-%d", i))
		if err := closer.Close(); err != nil {
			t.Fatal(err)
		}
	}
	names := readDirNames(t, dir)
	if len(names) != 1 || names[0] != "2026-12-18_00.log" {
		t.Fatalf("文件列表 %v", names)
	}
	data, err := os.ReadFile(filepath.Join(dir, names[0]))
	if err != nil || !strings.Contains(string(data), "run-0") || !strings.Contains(string(data), "run-1") {
		t.Fatalf("内容 %v %q", err, data)
	}
}

// TestRolling_Clamp 三个滚动选项「小于 2 按 1 处理」：0、负数按 1，其余原样。
func TestRolling_Clamp(t *testing.T) {
	for in, want := range map[int]int{-5: 1, 0: 1, 1: 1, 2: 2, 100: 100} {
		if got := atLeastOne(in); got != want {
			t.Errorf("atLeastOne(%d) = %d，期望 %d", in, got, want)
		}
	}
}
