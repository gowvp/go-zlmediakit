package conformance_test

import (
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// TestMain 在包测试前后清理本进程容器，并捕获 SIGINT/SIGTERM 防止异常退出残留。
func TestMain(m *testing.M) {
	if err := harness.CleanupStaleContainers(harness.StaleContainerMaxAge); err != nil {
		fmt.Fprintf(os.Stderr, "清理过期 conformance 容器: %v\n", err)
	}
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigCh
		if err := harness.RemoveOwnContainers(); err != nil {
			fmt.Fprintf(os.Stderr, "信号退出时清理本进程容器: %v\n", err)
		}
		os.Exit(1)
	}()
	code := m.Run()
	if err := harness.RemoveOwnContainers(); err != nil {
		fmt.Fprintf(os.Stderr, "测试结束清理本进程容器: %v\n", err)
	}
	os.Exit(code)
}
