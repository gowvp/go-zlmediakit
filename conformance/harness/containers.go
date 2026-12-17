package harness

import (
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ownedContainers 登记本进程创建的 docker 容器 id，仅供信号与 TestMain 清理本进程资源。
var ownedContainers = struct {
	mu  sync.Mutex
	ids map[string]struct{}
}{ids: make(map[string]struct{})}

// dockerRunner 抽象 docker CLI，单元测试可注入假实现。
type dockerRunner interface {
	Run(args ...string) ([]byte, error)
}

// execDocker 通过宿主上的 docker 命令执行子命令。
type execDocker struct{}

// Run 调用 docker 并合并 stdout/stderr，失败时错误文本含 stderr。
func (execDocker) Run(args ...string) ([]byte, error) {
	cmd := exec.Command("docker", args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return out, fmt.Errorf("docker %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return out, nil
}

// registerContainer 把容器 id 记入进程级登记表。
func registerContainer(id string) {
	if len(strings.TrimSpace(id)) == 0 {
		return
	}
	ownedContainers.mu.Lock()
	defer ownedContainers.mu.Unlock()
	ownedContainers.ids[id] = struct{}{}
}

// unregisterContainer 从登记表移除已删除的容器 id。
func unregisterContainer(id string) {
	ownedContainers.mu.Lock()
	defer ownedContainers.mu.Unlock()
	delete(ownedContainers.ids, id)
}

// ownedContainerIDs 返回当前登记 id 的副本，避免调用方持锁过久。
func ownedContainerIDs() []string {
	ownedContainers.mu.Lock()
	defer ownedContainers.mu.Unlock()
	out := make([]string, 0, len(ownedContainers.ids))
	for id := range ownedContainers.ids {
		out = append(out, id)
	}
	return out
}

// RemoveOwnContainers 只删除本进程登记的容器，成功后反登记。
func RemoveOwnContainers() error {
	return removeOwnWith(execDocker{})
}

// removeOwnWith 使用指定 runner 删除本进程容器，便于单元测试。
func removeOwnWith(r dockerRunner) error {
	ids := ownedContainerIDs()
	if len(ids) == 0 {
		return nil
	}
	if err := removeContainers(r, ids); err != nil {
		return err
	}
	for _, id := range ids {
		unregisterContainer(id)
	}
	return nil
}

// removeContainers 一次 docker rm -f 删除多个容器，部分失败时合并错误。
func removeContainers(r dockerRunner, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	args := append([]string{"rm", "-f"}, ids...)
	_, err := r.Run(args...)
	return err
}

// CleanupStaleContainers 删除带 conformance 标签且创建时间超过 maxAge 的残留容器。
func CleanupStaleContainers(maxAge time.Duration) error {
	return cleanupStaleWith(execDocker{}, time.Now(), maxAge)
}

// cleanupStaleWith 用注入的 runner 执行过期清扫，便于表驱动测试。
func cleanupStaleWith(r dockerRunner, now time.Time, maxAge time.Duration) error {
	out, err := r.Run("ps", "-a", "--filter", "label="+DockerLabelKey+"="+DockerLabelValue,
		"--format", "{{.ID}}\t{{.Label \""+DockerLabelCreated+"\"}}")
	if err != nil {
		return err
	}
	ids := selectStaleContainers(string(out), now, maxAge)
	if len(ids) == 0 {
		return nil
	}
	return removeContainers(r, ids)
}

// selectStaleContainers 解析 docker ps 输出，选出应删除的容器 id。
func selectStaleContainers(psOutput string, now time.Time, maxAge time.Duration) []string {
	cutoff := now.Add(-maxAge).Unix()
	var stale []string
	for line := range strings.Lines(strings.TrimSpace(psOutput)) {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		id, tsStr, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		ts, err := strconv.ParseInt(strings.TrimSpace(tsStr), 10, 64)
		if err != nil || ts < cutoff {
			stale = append(stale, id)
		}
	}
	return stale
}
