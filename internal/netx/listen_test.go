package netx

import (
	"context"
	"net"
	"runtime"
	"strconv"
	"testing"
	"time"
)

// waitFor 轮询等条件成立，最多等 5 秒；用轮询而不是固定睡眠，让测试又快又稳。
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("等待超时：%s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// portOf 取监听地址的端口号。
func portOf(t *testing.T, a net.Addr) uint16 {
	t.Helper()
	_, p := splitAddr(a)
	return uint16(p)
}

// TestListen_DualStack 用 "::" 监听，IPv4 和 IPv6 的回环地址都能连上；本机没有 IPv6 时跳过 IPv6 部分。
func TestListen_DualStack(t *testing.T) {
	ln, err := ListenTCP(context.Background(), "::", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close() // 尽力清理：测试只关心能否连上
		}
	}()
	port := portOf(t, ln.Addr())
	for _, host := range []string{"127.0.0.1", "::1"} {
		c, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(int(port))), 3*time.Second)
		if err != nil {
			if host == "::1" {
				t.Logf("本机没有 IPv6 回环，跳过：%v", err)
				continue
			}
			t.Fatalf("连 %s 失败：%v", host, err)
		}
		_ = c.Close() // 尽力清理：连接成功即可
	}
}

// TestListen_ReusePort 类 Unix 系统上两个 UDP 套接字可以绑同一个端口（官方版多线程监听靠这个）；Windows 上第二个会失败。
func TestListen_ReusePort(t *testing.T) {
	a, err := ListenUDP(context.Background(), "127.0.0.1", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := ListenUDP(context.Background(), "127.0.0.1", portOf(t, a.LocalAddr()))
	if runtime.GOOS == "windows" {
		if err == nil {
			_ = b.Close() // 尽力清理：Windows 上不应成功，若成功也要关掉
			t.Fatal("Windows 上不应允许两个 UDP 套接字绑同一端口")
		}
		return
	}
	if err != nil {
		t.Fatalf("SO_REUSEPORT 没生效：%v", err)
	}
	_ = b.Close() // 尽力清理：测试结束
}

// TestListen_BadAddr 监听地址不合法（不是 IP、端口被系统拒绝）时返回错误，错误文字可读。
func TestListen_BadAddr(t *testing.T) {
	if _, err := ListenTCP(context.Background(), "not an ip!", 80); err == nil {
		t.Fatal("非法地址应当失败")
	}
	if _, err := ListenUDP(context.Background(), "not an ip!", 80); err == nil {
		t.Fatal("非法地址应当失败")
	}
	if _, err := ListenTCP(context.Background(), "192.0.2.1", 0); err == nil {
		t.Fatal("本机没有的地址应当失败")
	} else if got := ErrText(err); got != "address not available" {
		t.Logf("本机没有的地址：%q（不同系统文字可能不同）", got)
	}
}

// TestListen_PortInUse 同一个 TCP 端口监听第二次失败，错误文字是官方版的 "address already in use"。
func TestListen_PortInUse(t *testing.T) {
	ln := listenLocal(t)
	_, err := ListenTCP(context.Background(), "127.0.0.1", portOf(t, ln.Addr()))
	if err == nil {
		t.Fatal("端口被占用时应当失败")
	}
	if got := ErrText(err); got != "address already in use" {
		t.Fatalf("got %q (%v)", got, err)
	}
}

// TestListen_Close 监听器关闭后，新连接连不上。
func TestListen_Close(t *testing.T) {
	ln := listenLocal(t)
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	if c, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		_ = c.Close() // 尽力清理：本不该连上
		t.Fatal("关闭后不应还能连上")
	}
}

// TestDialTCPFrom 从指定本地端口发起 TCP 连接：对端看到的来源端口就是这个端口；对端不存在时报错。
func TestDialTCPFrom(t *testing.T) {
	ln, err := ListenTCP(context.Background(), "127.0.0.1", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	free, err := ListenUDPPlain(context.Background(), "127.0.0.1", 0)
	if err != nil {
		t.Fatal(err)
	}
	port := portOf(t, free.LocalAddr())
	if err := free.Close(); err != nil {
		t.Fatal(err)
	}
	accepted := make(chan net.Conn, 1)
	go func() {
		if c, err := ln.Accept(); err == nil {
			accepted <- c
		}
	}()
	c, err := DialTCPFrom(context.Background(), uint16(port), ln.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	srv := <-accepted
	defer srv.Close()
	if got := portOf(t, srv.RemoteAddr()); got != port {
		t.Fatalf("来源端口应是 %d，实际 %d", port, got)
	}
	dead := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := DialTCPFrom(context.Background(), 0, dead, time.Second); err == nil {
		t.Fatal("对端不存在应报错")
	}
}

// TestListenUDPPlain 不带复用选项的 UDP 监听：同一端口第二次绑定必须失败。
func TestListenUDPPlain(t *testing.T) {
	a, err := ListenUDPPlain(context.Background(), "127.0.0.1", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if b, err := ListenUDPPlain(context.Background(), "127.0.0.1", uint16(portOf(t, a.LocalAddr()))); err == nil {
		_ = b.Close() // 尽力清理：不应成功，若成功也要关掉
		t.Fatal("端口被占用时不应绑定成功")
	}
}
