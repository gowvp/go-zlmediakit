package app

import (
	"net"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/internal/netx"
)

// TestConfigPortsRestart 用同一份配置文件连续重启，检查热改不会重绑，重启才切换监听。
// 另留一个管理端口，关闭其他服务后仍可通过 HTTP 反向切回。每轮只检查 15 个监听点。
func TestConfigPortsRestart(t *testing.T) {
	// RTP 代理启动时会短暂占用相邻的 UDP 端口，下一项放只用 TCP 的 Shell。
	keys := []string{
		"http.port", "http.sslport", "rtsp.port", "rtsp.sslport", "rtmp.port", "rtmp.sslport", "rtp_proxy.port",
		"shell.port", "rtc.port", "rtc.tcpPort", "rtc.icePort", "rtc.iceTcpPort", "rtc.signalingPort", "rtc.signalingSslPort",
	}
	ports, err := harness.AllocatePorts()
	if err != nil {
		t.Fatal(err)
	}
	available := ports.All()
	enabled, disabled := url.Values{}, url.Values{}
	for i, key := range keys {
		enabled.Set(key, strconv.Itoa(available[i]))
		disabled.Set(key, "0")
	}
	control := available[len(keys)]
	disabled.Set("http.port", strconv.Itoa(control))
	conf := writeConf(t, t.TempDir(), nil, control, 0)
	p := startProc(t, conf, control, 0)
	p.waitReady()
	for _, step := range []struct {
		values url.Values
		next   int
		on     bool
	}{{enabled, ports.HTTP, true}, {disabled, control, false}, {enabled, ports.HTTP, true}} {
		checkConfigPorts(t, enabled, !step.on)
		result := p.api("setServerConfig", "&"+step.values.Encode())
		if result["code"] != float64(0) || result["changed"] != float64(len(keys)) {
			t.Fatalf("切换监听失败：%v", result)
		}
		checkConfigPorts(t, enabled, !step.on)
		stopRunningProc(t, p)
		p = startProc(t, conf, step.next, 0)
		p.waitReady()
		checkConfigPorts(t, enabled, step.on)
	}
}

// checkConfigPorts 逐一实连 TCP，UDP 用排他绑定检查占用；RTP 代理两种都检查。
// 探测数量随端口数线性增长，不能把连接超时或权限失败当成已关闭。
func checkConfigPorts(t *testing.T, ports url.Values, on bool) {
	t.Helper()
	for key := range ports {
		addr := net.JoinHostPort("127.0.0.1", ports.Get(key))
		if key == "rtc.port" || key == "rtc.icePort" || key == "rtp_proxy.port" {
			checkConfigUDP(t, addr, on)
			if key != "rtp_proxy.port" {
				continue
			}
		}
		c, err := net.DialTimeout("tcp4", addr, time.Second)
		if err == nil {
			if err := c.Close(); err != nil {
				t.Fatal(err)
			}
		}
		if on && err != nil || !on && netx.SockErrCode(err) != netx.SockRefused {
			t.Fatalf("%s TCP %s 期望监听=%t，连接结果 %v", key, addr, on, err)
		}
	}
}

// checkConfigUDP 单独区分端口占用和其他错误，防止未成功绑定时误判服务在线。
func checkConfigUDP(t *testing.T, addr string, on bool) {
	t.Helper()
	conn, err := net.ListenPacket("udp4", addr)
	if err == nil {
		if err := conn.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if on && netx.ErrText(err) != "address already in use" || !on && err != nil {
		t.Fatalf("UDP %s 期望监听=%t，绑定结果 %v", addr, on, err)
	}
}

// TestConfigListenIP 只允许监听回环。热改为带端口的无效地址后当前监听仍能服务，重启应拒绝绑定。
// 再从隔离配置文件恢复原地址并复用原端口，防止把临时端口冲突当成配置生效。
func TestConfigListenIP(t *testing.T) {
	hp := freePort(t)
	dir := t.TempDir()
	conf := writeConf(t, dir, nil, hp, 0)
	p := startProc(t, conf, hp, 0)
	p.waitReady()
	update := url.Values{"general.listen_ip": {"127.0.0.1:0"}}
	if out := p.api("setServerConfig", "&"+update.Encode()); out["changed"] != float64(1) {
		t.Fatal("监听地址改值失败", out)
	}
	if out := p.api("version", ""); out["code"] != float64(0) {
		t.Fatal("原监听已不能服务", out)
	}
	stopRunningProc(t, p)
	broken := startProc(t, conf, hp, 0)
	if got := broken.exitCode(); got != 255 {
		t.Fatalf("非法监听地址启动退出码 %d，期望 255", got)
	}
	p = startProc(t, writeConf(t, dir, nil, hp, 0), hp, 0)
	p.waitReady()
	if out := p.api("version", ""); out["code"] != float64(0) {
		t.Fatal("恢复后不能服务", out)
	}
}
