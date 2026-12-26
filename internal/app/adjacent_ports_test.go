package app

import (
	"context"
	"net"
	"strconv"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// TestAdjacentPortLifecycle 在同一进程内复用端口，避免进程退出时内核自动回收掩盖启动错误后的泄漏。
func TestAdjacentPortLifecycle(t *testing.T) {
	p, err := harness.AllocatePorts()
	if err != nil {
		t.Fatal(err)
	}
	rtp, rtc := p.RTPProxy, p.RTCUDP
	for _, tc := range []struct {
		name string
		busy int
		want string
	}{
		{"RTP", rtp, "创建rtp端口"},
		{"RTCP", rtp + 1, "创建rtcp端口"},
		{"RTC", rtc, "启动 WebRTC 监听失败"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			occupied := rtcTestSocket(t, tc.busy)
			defer occupied.Close() // 尽力清理：测试结束后释放独占端口
			runPortConfig(t, rtp, rtc, tc.want)
			runPortConfig(t, 0, 0, "")
		})
		checkPortsReleased(t, rtp, rtc)
	}
	for range 2 {
		runPortConfig(t, rtp, rtp+1, "")
		checkPortsReleased(t, rtp, rtp+1)
	}
}

// runPortConfig 在全部监听就绪时请求正常退出，让启动失败和关闭都走真实的服务清理流程。
func runPortConfig(t *testing.T, rtp, rtc int, want string) {
	t.Helper()
	path := writeConf(t, t.TempDir(), map[string]string{
		"[rtp_proxy]": "port=" + strconv.Itoa(rtp),
		"[rtc]":       "port=" + strconv.Itoa(rtc),
	}, 0, 0)
	ctx, cancel := context.WithTimeout(t.Context(), waitLimit)
	defer cancel()
	ready := false
	err := Run(ctx, EmbeddedRuntime{ConfigPath: path, Ready: func(EmbeddedReady) {
		ready = true
		cancel()
	}})
	if want == "" {
		if err != nil || !ready {
			t.Fatalf("RTP %d 和 RTC %d 未就绪，错误 %v", rtp, rtc, err)
		}
	} else if err == nil || !strings.Contains(err.Error(), want) || ready {
		t.Fatalf("应在就绪前报错 %q，实际 %v，就绪 %v", want, err, ready)
	}
}

// checkPortsReleased 逐个独占 UDP 端口和常驻 RTP 的 TCP 端口，确认没有残留监听。
func checkPortsReleased(t *testing.T, rtp, rtc int) {
	t.Helper()
	for _, port := range []int{rtp, rtp + 1, rtc} {
		if err := rtcTestSocket(t, port).Close(); err != nil {
			t.Fatal(err)
		}
	}
	ln, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(rtp)))
	if err != nil {
		t.Fatal(err)
	}
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
}
