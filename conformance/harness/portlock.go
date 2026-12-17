package harness

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// lockDir 返回端口锁与偏移文件所在目录，测试可通过 ZLM_CONFORMANCE_LOCK_DIR 覆盖。
func lockDir() string {
	if v := os.Getenv("ZLM_CONFORMANCE_LOCK_DIR"); v != "" {
		return v
	}
	return filepath.Join(os.TempDir(), "go-zlm-conformance-port-lock")
}

// acquirePortLock 获取 allocator.lock，超时时返回带锁路径的错误。
func acquirePortLock() (release func() error, err error) {
	return acquirePortLockWith(PortLockWaitTimeout, PortLockStaleAfter)
}

// acquirePortLockWith 按指定等待与遗留阈值获取锁，供单元测试使用短超时。
func acquirePortLockWith(wait, stale time.Duration) (func() error, error) {
	dir := lockDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("创建端口锁目录 %s: %w", dir, err)
	}
	lockPath := filepath.Join(dir, "allocator.lock")
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		payload, got, err := tryCreateLock(lockPath)
		if err != nil {
			return nil, err
		}
		if got {
			return makeLockRelease(lockPath, payload), nil
		}
		staleRemoved, rerr := tryRemoveStaleLock(lockPath, stale)
		if rerr != nil {
			return nil, rerr
		}
		if staleRemoved {
			continue
		}
		time.Sleep(50 * time.Millisecond)
	}
	return nil, fmt.Errorf("获取端口锁超时: %s", lockPath)
}

// tryCreateLock 用 O_EXCL 创建锁文件并写入 pid 与时间戳。
func tryCreateLock(lockPath string) (payload string, ok bool, err error) {
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		if os.IsExist(err) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("创建锁文件 %s: %w", lockPath, err)
	}
	payload = fmt.Sprintf("%d %d\n", os.Getpid(), time.Now().UnixNano())
	if _, werr := f.WriteString(payload); werr != nil {
		ferr := f.Close()
		rerr := os.Remove(lockPath) // 尽力清理：创建锁后写入失败
		return "", false, errors.Join(werr, ferr, rerr)
	}
	if cerr := f.Close(); cerr != nil {
		rerr := os.Remove(lockPath) // 尽力清理：关闭锁文件失败
		return "", false, errors.Join(cerr, rerr)
	}
	return payload, true, nil
}

// tryRemoveStaleLock 在锁文件 mtime 超过 stale 时删除遗留锁。
// 两个进程同时判定同一把遗留锁并删除时，后删的一方可能误删对方刚创建的新锁；台子仅单机测试使用，接受该窄窗口。
func tryRemoveStaleLock(lockPath string, stale time.Duration) (removed bool, err error) {
	info, err := os.Stat(lockPath)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("查看锁文件 %s: %w", lockPath, err)
	}
	if time.Since(info.ModTime()) <= stale {
		return false, nil
	}
	if err := os.Remove(lockPath); err != nil && !os.IsNotExist(err) {
		return false, fmt.Errorf("删除遗留锁 %s: %w", lockPath, err)
	}
	return true, nil
}

// makeLockRelease 返回仅在锁内容未被他人改写时才删除锁的释放函数。
func makeLockRelease(lockPath, expectPayload string) func() error {
	return func() error {
		raw, err := os.ReadFile(lockPath)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return fmt.Errorf("读取锁文件 %s: %w", lockPath, err)
		}
		if string(raw) != expectPayload {
			return nil
		}
		if err := os.Remove(lockPath); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("删除锁文件 %s: %w", lockPath, err)
		}
		return nil
	}
}

// readBlockOffset 读取环形偏移；非法内容视为 0 且不报错（可再生缓存）。
func readBlockOffset() (int, error) {
	path := filepath.Join(lockDir(), "block.offset")
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("读取端口偏移 %s: %w", path, err)
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || n < 0 || n >= portBlockCount {
		return 0, nil
	}
	return n, nil
}

// writeBlockOffset 原子写入端口块偏移。
func writeBlockOffset(n int) error {
	if n < 0 || n >= portBlockCount {
		return fmt.Errorf("端口偏移 %d 超出 [0,%d)", n, portBlockCount)
	}
	dir := lockDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("创建偏移目录: %w", err)
	}
	target := filepath.Join(dir, "block.offset")
	tmp := filepath.Join(dir, fmt.Sprintf("block.offset.%d.tmp", os.Getpid()))
	if err := os.WriteFile(tmp, []byte(strconv.Itoa(n)+"\n"), 0o644); err != nil {
		return fmt.Errorf("写入临时偏移 %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, target); err != nil {
		rerr := os.Remove(tmp) // 尽力清理：重命名失败后删临时文件
		return fmt.Errorf("提交端口偏移: %w（清理临时文件: %v）", err, rerr)
	}
	return nil
}
