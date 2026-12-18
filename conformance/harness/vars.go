package harness

import (
	"fmt"
	"net"
	"net/url"
	"strings"
)

// varTable 保存 {{name}} 展开用的变量；请求、Equals 与 SetVar 共用同一张表。
type varTable struct {
	vals map[string]string
}

// newVarTable 创建空变量表。
func newVarTable() *varTable {
	return &varTable{vals: make(map[string]string)}
}

// set 追加或覆盖一个变量名。
func (v *varTable) set(name, value string) {
	if v.vals == nil {
		v.vals = make(map[string]string)
	}
	v.vals[name] = value
}

// expand 把 s 里的 {{var}} 换成变量表中的值，未知变量名直接报错。
func (v *varTable) expand(s string) (string, error) {
	var b strings.Builder
	i := 0
	for {
		j := strings.Index(s[i:], "{{")
		if j < 0 {
			b.WriteString(s[i:])
			break
		}
		j += i
		b.WriteString(s[i:j])
		k := strings.Index(s[j+2:], "}}")
		if k < 0 {
			return "", fmt.Errorf("未闭合的 {{（位置 %d）", j)
		}
		name := s[j+2 : j+2+k]
		val, ok := v.vals[name]
		if !ok {
			return "", fmt.Errorf("未知变量 %q", name)
		}
		b.WriteString(val)
		i = j + 2 + k + 2
	}
	return b.String(), nil
}

// expandBytes 对字节切片做变量展开，用于 HTTP 请求 target 与 body。
func (v *varTable) expandBytes(b []byte) ([]byte, error) {
	s, err := v.expand(string(b))
	if err != nil {
		return nil, err
	}
	return []byte(s), nil
}

// fillFromServer 用 Server 与端口块填充规格变量表里列出的内置键。
func (v *varTable) fillFromServer(srv Server, target Target, hookPort int) {
	if srv == nil {
		return
	}
	p := srv.Ports()
	v.set("secret", srv.Secret())
	v.set("host", serverHostPort(srv))
	v.set("mediaServerId", ConformanceMediaServerID)
	v.set("http.port", fmt.Sprintf("%d", p.HTTP))
	v.set("http.sslport", fmt.Sprintf("%d", p.HTTPS))
	v.set("rtmp.port", fmt.Sprintf("%d", p.RTMP))
	v.set("rtsp.port", fmt.Sprintf("%d", p.RTSP))
	v.set("rtp_proxy.port", fmt.Sprintf("%d", p.RTPProxy))
	v.set("rtp_proxy.port_range", fmt.Sprintf("%d-%d", p.RTPProxyRangeStart, p.RTPProxyRangeEnd))
	v.set("rtc.port", fmt.Sprintf("%d", p.RTCUDP))
	v.set("rtc.tcpPort", fmt.Sprintf("%d", p.RTCTCP))
	v.set("rtc.port_range", fmt.Sprintf("%d-%d", p.RTCPortRangeStart, p.RTCPortRangeEnd))
	v.set("srt.port", fmt.Sprintf("%d", p.SRT))
	hookHost := fmt.Sprintf("127.0.0.1:%d", hookPort)
	if target == TargetOracle {
		hookHost = fmt.Sprintf("host.docker.internal:%d", hookPort)
	}
	hookBase := "http://" + hookHost + "/index/hook"
	if hb, ok := srv.(hookBaser); ok && hb.HookBase() != "" {
		hookBase = hb.HookBase()
		hookHost = hostOfURL(hookBase)
	}
	v.set("hook.host", hookHost)
	v.set("hook.hostname", hostnameOf(hookHost))
	v.set("hook.base", hookBase)
}

// hookBaser 由外部服务实现：它的 Hook 根 URL 是它自己配置的，不是测试台分配的。
type hookBaser interface {
	HookBase() string
}

// hostOfURL 取 URL 的 host:port 部分；解析失败时返回空串。
func hostOfURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Host
}

// hostnameOf 去掉 host:port 里的端口，只留主机名；不带端口时原样返回。
func hostnameOf(hostPort string) string {
	if h, _, err := net.SplitHostPort(hostPort); err == nil {
		return h
	}
	return hostPort
}
