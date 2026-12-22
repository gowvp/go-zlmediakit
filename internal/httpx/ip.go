package httpx

import (
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
)

const (
	// keyForwardedIPHeader 是「代理转发真实客户端 IP 的请求头名」配置键，为空表示不信任任何头。
	keyForwardedIPHeader = "http.forwarded_ip_header"

	// keyAllowIPRange 是允许访问 HTTP 接口和文件的 IP 范围配置键。
	keyAllowIPRange = "http.allow_ip_range"
)

// PeerIP 返回客户端 IP 的文字形式：配置了 http.forwarded_ip_header 且请求里带了非空的该头时，原样取这个头的值，
// 否则取连接对端地址（IPv4 映射的 IPv6 地址还原成 IPv4）。它同时用于白名单判断和 Hook 请求体里的 ip 字段。
func (s *Server) PeerIP(r *http.Request) string {
	if name := s.cfg.Snapshot().Get(keyForwardedIPHeader); name != "" {
		if v := r.Header.Get(name); v != "" {
			return v
		}
	}
	return ConnIP(r)
}

// ConnIP 返回连接对端地址的文字形式（IPv4 映射的 IPv6 地址还原成 IPv4），完全不看转发头。
// 官方版的接口和 downloadFile 在下一轮事件循环里才执行，此时请求头已被清掉，取到的一直是连接地址，
// 所以接口的白名单判断和 downloadFile 回调请求体里的 ip 字段都用它。
func ConnIP(r *http.Request) string { return remoteIP(r.RemoteAddr) }

// sessionIDKey 是连接的会话 id 在请求上下文里的键。
type sessionIDKey struct{}

// SessionID 返回请求所在连接的会话标识，和 getAllSession、getMediaPlayerList 里的 id 是同一个，Hook 请求体的 id 字段也用它。
// 连接没有登记过会话（比如测试里直接构造的请求）时临时生成一个「序号-对端端口」，格式和官方版一样是「序号-数字」。
func (s *Server) SessionID(r *http.Request) string {
	if id, ok := r.Context().Value(sessionIDKey{}).(string); ok {
		return id
	}
	return strconv.FormatUint(s.sessionSeq.Add(1), 10) + "-" + strconv.Itoa(PeerPort(r))
}

// PeerPort 返回连接对端的端口，取不出来返回 0。
func PeerPort(r *http.Request) int {
	_, port, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return 0
	}
	n := 0
	for _, c := range port {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + int(c-'0')
	}
	return n
}

// ClientIP 是 PeerIP 解析成地址后的结果；解析不出来（比如转发头里写了乱七八糟的东西）返回无效地址。
func (s *Server) ClientIP(r *http.Request) netip.Addr { return ParseIP(s.PeerIP(r)) }

// remoteIP 从连接的对端地址取出 IP 文字；取不出来时原样返回。
func remoteIP(remote string) string {
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		host = remote
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		return addr.Unmap().WithZone("").String()
	}
	return host
}

// ParseIP 把文字解析成地址；IPv4 映射的 IPv6 地址还原成 IPv4，写错了返回无效地址。
func ParseIP(text string) netip.Addr {
	addr, err := netip.ParseAddr(text)
	if err != nil {
		return netip.Addr{}
	}
	return addr.Unmap().WithZone("")
}

// IPAllowed 判断 IP 是否在允许范围内。
// 范围是逗号分隔的「单个 IP」或「起点-终点」，写错的项被忽略，没有任何有效项就不限制；IPv4 和 IPv6 不互相比较。
func IPAllowed(ip netip.Addr, ranges string) bool {
	valid := false
	for item := range strings.SplitSeq(ranges, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		lo, hi, ok := parseIPRange(item)
		if !ok {
			continue
		}
		valid = true
		if ip.IsValid() && ip.Is4() == lo.Is4() && ip.Compare(lo) >= 0 && ip.Compare(hi) <= 0 {
			return true
		}
	}
	return !valid
}

// ClientAllowed 按 http.allow_ip_range 判断这个请求的客户端能否访问文件：配了转发头就按头里的地址判断，接口不走这里，见 ConnAllowed。
func (s *Server) ClientAllowed(r *http.Request) bool {
	return IPAllowed(s.ClientIP(r), s.cfg.Snapshot().Get(keyAllowIPRange))
}

// ConnAllowed 按 http.allow_ip_range 判断这个请求的连接对端能否访问，完全不看转发头；用于接口和 downloadFile。
func (s *Server) ConnAllowed(r *http.Request) bool {
	return IPAllowed(ParseIP(ConnIP(r)), s.cfg.Snapshot().Get(keyAllowIPRange))
}

// parseIPRange 解析一项范围；两端必须同是 IPv4 或同是 IPv6。
func parseIPRange(item string) (lo, hi netip.Addr, ok bool) {
	loText, hiText, isRange := strings.Cut(item, "-")
	lo, err := netip.ParseAddr(strings.TrimSpace(loText))
	if err != nil {
		return lo, hi, false
	}
	if !isRange {
		return lo.Unmap(), lo.Unmap(), true
	}
	hi, err = netip.ParseAddr(strings.TrimSpace(hiText))
	if err != nil || lo.Is4() != hi.Is4() {
		return lo, hi, false
	}
	return lo, hi, true
}
