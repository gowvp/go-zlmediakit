package app

import (
	"net"
	"strconv"
	"testing"
)

// rtcTestSocket 占住指定的 UDP 端口，既可分配临时端口，也可确认服务退出后已经释放端口。
func rtcTestSocket(t *testing.T, port int) *net.UDPConn {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
	if err != nil {
		t.Fatal(err)
	}
	return conn
}

// TestRTCUDPListener 串起禁用、端口冲突、正常监听和退出回收，确保计数对应真实的 UDP 服务。
func TestRTCUDPListener(t *testing.T) {
	hp := freePort(t)
	busy := rtcTestSocket(t, 0)
	port := busy.LocalAddr().(*net.UDPAddr).Port
	t.Cleanup(func() { _ = busy.Close() }) // 尽力清理：用例异常结束时释放占用
	p := startProc(t, writeConf(t, t.TempDir(), nil, hp, 0), hp, 0)
	p.waitReady()
	if got := p.api("getStatistic", "")["data"].(map[string]any)["UdpServer"]; got != float64(0) {
		t.Fatalf("禁用时 UdpServer=%v", got)
	}
	stopRunningProc(t, p)
	extra := map[string]string{"[rtc]": "port=" + strconv.Itoa(port)}
	p = startProc(t, writeConf(t, t.TempDir(), extra, hp, 0), hp, 0)
	if got := p.exitCode(); got != 255 {
		t.Fatalf("端口冲突退出码=%d", got)
	}
	if err := busy.Close(); err != nil {
		t.Fatal(err)
	}
	p = startProc(t, writeConf(t, t.TempDir(), extra, hp, 0), hp, 0)
	p.waitReady()
	if got := p.api("getStatistic", "")["data"].(map[string]any)["UdpServer"]; got != float64(1) {
		t.Fatalf("开启后 UdpServer=%v", got)
	}
	if other, err := net.ListenUDP("udp4", busy.LocalAddr().(*net.UDPAddr)); err == nil {
		_ = other.Close() // 尽力清理：释放意外成功的监听
		t.Fatal("rtc.port 没有被占用")
	}
	stopRunningProc(t, p)
	if err := rtcTestSocket(t, port).Close(); err != nil {
		t.Fatal(err)
	}
}
