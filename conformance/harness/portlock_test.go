package harness

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestPortLock_staleRecovery 遗留锁超过 stale 阈值时应被删除并成功获取新锁。
func TestPortLock_staleRecovery(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ZLM_CONFORMANCE_LOCK_DIR", dir)
	lockPath := filepath.Join(dir, "allocator.lock")
	if err := os.WriteFile(lockPath, []byte("999 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-10 * time.Minute)
	if err := os.Chtimes(lockPath, old, old); err != nil {
		t.Fatal(err)
	}
	release, err := acquirePortLockWith(2*time.Second, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if rerr := release(); rerr != nil {
		t.Fatal(rerr)
	}
}

// TestPortLock_timeout 新鲜锁被占用时应在等待超时后返回错误。
func TestPortLock_timeout(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ZLM_CONFORMANCE_LOCK_DIR", dir)
	lockPath := filepath.Join(dir, "allocator.lock")
	if err := os.WriteFile(lockPath, []byte("999 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := acquirePortLockWith(200*time.Millisecond, time.Hour)
	if err == nil {
		t.Fatal("应超时")
	}
	if !strings.Contains(err.Error(), lockPath) {
		t.Fatalf("错误应含锁路径: %v", err)
	}
}

// TestPortLock_exclusive 持有锁时其它尝试应超时，释放后同进程可再次获取。
func TestPortLock_exclusive(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ZLM_CONFORMANCE_LOCK_DIR", dir)
	release, err := acquirePortLock()
	if err != nil {
		t.Fatal(err)
	}
	_, err = acquirePortLockWith(200*time.Millisecond, time.Hour)
	if err == nil {
		t.Fatal("锁被占用时应失败")
	}
	if rerr := release(); rerr != nil {
		t.Fatal(rerr)
	}
	release2, err := acquirePortLockWith(2*time.Second, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if rerr := release2(); rerr != nil {
		t.Fatal(rerr)
	}
}

// TestPortLock_releaseKeepsForeignLock 锁内容被篡改时 release 不应删除文件。
func TestPortLock_releaseKeepsForeignLock(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ZLM_CONFORMANCE_LOCK_DIR", dir)
	release, err := acquirePortLock()
	if err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(dir, "allocator.lock")
	if err := os.WriteFile(lockPath, []byte("foreign\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rerr := release(); rerr != nil {
		t.Fatal(rerr)
	}
	if _, statErr := os.Stat(lockPath); statErr != nil {
		t.Fatalf("外国锁被误删: %v", statErr)
	}
}

// TestWriteBlockOffset_outOfRange 非法偏移应返回含「超出」的错误且不改写已有偏移文件。
func TestWriteBlockOffset_outOfRange(t *testing.T) {
	t.Setenv("ZLM_CONFORMANCE_LOCK_DIR", t.TempDir())
	const legal = 5
	if err := writeBlockOffset(legal); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(lockDir(), "block.offset")
	for _, bad := range []int{-1, portBlockCount} {
		err := writeBlockOffset(bad)
		if err == nil || !strings.Contains(err.Error(), "超出") {
			t.Fatalf("n=%d err=%v 应含「超出」", bad, err)
		}
		raw, rerr := os.ReadFile(path)
		if rerr != nil {
			t.Fatal(rerr)
		}
		if strings.TrimSpace(string(raw)) != strconv.Itoa(legal) {
			t.Fatalf("偏移文件被改写为 %q", raw)
		}
	}
}

// TestOffsetFile_invalidContent 非法偏移文件内容应读成 0 且不报错。
func TestOffsetFile_invalidContent(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ZLM_CONFORMANCE_LOCK_DIR", dir)
	path := filepath.Join(dir, "block.offset")
	cases := []string{"abc", "-3", "9999", "", strconv.Itoa(portBlockCount), strconv.Itoa(portBlockCount + 1)}
	for _, body := range cases {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		n, err := readBlockOffset()
		if err != nil {
			t.Fatalf("body=%q err=%v", body, err)
		}
		if n != 0 {
			t.Fatalf("body=%q n=%d", body, n)
		}
	}
	valid := map[string]int{"0": 0, "7\n": 7, " 42 ": 42, strconv.Itoa(portBlockCount - 1): portBlockCount - 1}
	for body, want := range valid {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if n, err := readBlockOffset(); err != nil || n != want {
			t.Fatalf("body=%q 读回 n=%d err=%v，期望 %d", body, n, err, want)
		}
	}
	if err := writeBlockOffset(42); err != nil {
		t.Fatal(err)
	}
	n, err := readBlockOffset()
	if err != nil || n != 42 {
		t.Fatalf("读回 n=%d err=%v", n, err)
	}
}

// TestTryRemoveStaleLock_missing 锁文件不存在时什么也不做，返回 false。
func TestTryRemoveStaleLock_missing(t *testing.T) {
	removed, err := tryRemoveStaleLock(filepath.Join(t.TempDir(), "none"), time.Minute)
	if removed || err != nil {
		t.Fatalf("removed=%v err=%v", removed, err)
	}
}

// TestTryRemoveStaleLock_fresh 还没过期的锁不能删，返回 false，文件仍在。
func TestTryRemoveStaleLock_fresh(t *testing.T) {
	lock := filepath.Join(t.TempDir(), "l")
	writeLockFile(t, lock, time.Now())
	removed, err := tryRemoveStaleLock(lock, time.Minute)
	if removed || err != nil {
		t.Fatalf("removed=%v err=%v", removed, err)
	}
	if _, statErr := os.Stat(lock); statErr != nil {
		t.Fatalf("没过期的锁不该被删: %v", statErr)
	}
}

// TestTryRemoveStaleLock_expired 过期的锁被删掉，返回 true。
func TestTryRemoveStaleLock_expired(t *testing.T) {
	lock := filepath.Join(t.TempDir(), "l")
	writeLockFile(t, lock, time.Now().Add(-time.Hour))
	removed, err := tryRemoveStaleLock(lock, time.Minute)
	if !removed || err != nil {
		t.Fatalf("removed=%v err=%v", removed, err)
	}
	if _, statErr := os.Stat(lock); !os.IsNotExist(statErr) {
		t.Fatalf("过期的锁应已删除: %v", statErr)
	}
}

// TestTryRemoveStaleLock_removeFailure 锁已过期但删不掉（这里是个非空目录）时报错并返回 false。
func TestTryRemoveStaleLock_removeFailure(t *testing.T) {
	lock := filepath.Join(t.TempDir(), "l")
	if err := os.MkdirAll(filepath.Join(lock, "child"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(lock, old, old); err != nil {
		t.Fatal(err)
	}
	removed, err := tryRemoveStaleLock(lock, time.Minute)
	if removed || err == nil || !strings.Contains(err.Error(), "删除遗留锁") {
		t.Fatalf("removed=%v err=%v", removed, err)
	}
}

// TestTryRemoveStaleLock_statFailure 路径穿过普通文件时 Stat 返回“不是目录”而不是“不存在”，
// 必须报错而不是当作没有锁；Windows 对这种路径报“找不到路径”，按不存在处理，所以只在其他系统上检查。
func TestTryRemoveStaleLock_statFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 把穿过普通文件的路径报成不存在，没有这种错误")
	}
	file := filepath.Join(t.TempDir(), "plain")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	removed, err := tryRemoveStaleLock(filepath.Join(file, "lock"), time.Minute)
	if removed || err == nil || !strings.Contains(err.Error(), "查看锁文件") {
		t.Fatalf("removed=%v err=%v", removed, err)
	}
}

// writeLockFile 写一个锁文件并把修改时间设成 mtime。
func writeLockFile(t *testing.T, path string, mtime time.Time) {
	t.Helper()
	if err := os.WriteFile(path, []byte("1 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}
