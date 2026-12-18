package media

import (
	"errors"
	"net/netip"
	"strings"

	"github.com/gowvp/go-zlmediakit/internal/httpx"
)

const (
	// DefaultVhost 是默认虚拟主机名，访问 localhost 或 IP、没写 vhost 或关闭虚拟主机时都用它。
	DefaultVhost = "__defaultVhost__"
	// vhostKey 是 URL 参数里指定虚拟主机的键，不区分大小写。
	vhostKey = "vhost"
	// schemeSep 是 URL 里协议和地址之间的分隔符。
	schemeSep = "://"
	// maxPortBits 是端口的位数：官方用 sscanf 的 %hu 读端口，超出 16 位的部分被截掉。
	maxPortBits = 16
)

// ErrBadMediaURL 表示地址写法解析不了（官方版在这些情况下抛异常，调用方一般当作请求非法处理）。
var ErrBadMediaURL = errors.New("media: 非法的媒体地址")

// MediaTuple 是流的唯一标识（不含协议）：虚拟主机、应用名、流 ID，Params 是 URL 里 ? 后面的参数串。
type MediaTuple struct {
	Vhost  string
	App    string
	Stream string
	Params string
}

// ShortURL 返回 vhost/app/stream 形式的短地址，和官方 shortUrl 一致（有参数时不带参数）。
func (t MediaTuple) ShortURL() string { return t.Vhost + "/" + t.App + "/" + t.Stream }

// MediaInfo 是从播放或推流地址里解析出来的媒体信息。
type MediaInfo struct {
	MediaTuple
	Port    uint16
	FullURL string
	Schema  string
	Host    string

	// Protocol 是客户端实际使用的协议名（比如 rtsps、ws），由会话在解析后设置；
	// ParseMediaInfo 不填，Hook 请求体里为空时用 Schema 代替。
	Protocol string
}

// URL 返回 schema://vhost/app/stream 形式的完整地址。
func (m MediaInfo) URL() string { return m.Schema + schemeSep + m.ShortURL() }

// ParseMediaInfo 按官方 MediaInfo::parse 解析地址：schema://host:port/app/stream?params，返回一个新的 MediaInfo。
// 写法容错很宽：没有 schema、缺 app 或 stream、多层路径（第三段起拼成流 ID）都能解析，
// 解析不了（空主机段、端口不是数字、IPv6 方括号里不是 IPv6）返回 ErrBadMediaURL。
// vhost 的取值：主机是 localhost 或 IP 时为默认虚拟主机，否则是主机名；URL 参数 vhost 优先；
// 关闭虚拟主机（enableVhost 为假）或取到空串时一律用默认虚拟主机。
func ParseMediaInfo(url string, enableVhost bool) (MediaInfo, error) {
	var info MediaInfo
	if err := info.Parse(url, enableVhost); err != nil {
		return MediaInfo{}, err
	}
	return info, nil
}

// Parse 在当前对象上解析地址，规则同 ParseMediaInfo；地址里没有出现的部分保留原来的值：
// 官方版在同一个连接的 MediaInfo 上先后解析 tcUrl 和流名，没有问号时参数串沿用上一次的值，
// 地址里没有应用或流这一段时对应字段也不动。解析失败时对象可能已被部分修改，调用方应当放弃它。
func (m *MediaInfo) Parse(url string, enableVhost bool) error {
	m.FullURL = url
	rest := url
	if before, after, ok := strings.Cut(rest, "?"); ok {
		rest, m.Params = before, after
	}
	if i := strings.Index(rest, schemeSep); i >= 0 {
		m.Schema = rest[:i]
		rest = rest[i+len(schemeSep):]
	}
	parts := splitNonEmpty(rest, "/")
	if len(parts) > 0 {
		if err := m.setHost(parts[0]); err != nil {
			return err
		}
	}
	if len(parts) > 1 {
		m.App = parts[1]
	}
	if len(parts) > 2 {
		m.Stream = strings.Join(parts[2:], "/")
	}
	if v, ok := httpx.ParseArgs(m.Params, "&", "=").Get(vhostKey); ok {
		m.Vhost = v
	}
	if !enableVhost || m.Vhost == "" {
		m.Vhost = DefaultVhost
	}
	return nil
}

// setHost 解析第一段「主机[:端口]」，并按主机决定默认的 vhost（localhost 和 IP 用默认虚拟主机，其余用主机名）。
func (m *MediaInfo) setHost(hostPort string) error {
	host, port, err := splitHostPort(hostPort)
	if err != nil {
		return err
	}
	m.Host, m.Port, m.Vhost = host, port, host
	if host == "localhost" || isIP(host) {
		m.Vhost = DefaultVhost
	}
	return nil
}

// splitNonEmpty 按分隔符拆分并丢掉空段；输入为空串时返回只含一个空串的切片，和官方 split 一致
// （这样空地址会走到「空主机」的错误分支，而只有斜杠的地址不会）。
func splitNonEmpty(s, sep string) []string {
	if s == "" {
		return []string{""}
	}
	var out []string
	for p := range strings.SplitSeq(s, sep) {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// splitHostPort 按官方 splitUrl 拆出主机和端口：从最后一个冒号切开；没有冒号或以 ] 结尾时整段是主机；
// 主机带方括号时去掉方括号并要求里面是 IPv6 地址。端口按 C 的 sscanf("%hu") 规则读取，
// 所以允许前导空白和正负号、后面跟任意字符，超出 16 位的部分被截断（-1 读成 65535）。
func splitHostPort(s string) (host string, port uint16, err error) {
	if s == "" {
		return "", 0, ErrBadMediaURL
	}
	pos := strings.LastIndexByte(s, ':')
	if pos < 0 || strings.HasSuffix(s, "]") {
		host, err = unbracket(s)
		return host, 0, err
	}
	if pos == 0 {
		return "", 0, ErrBadMediaURL
	}
	port, ok := scanPort(s[pos+1:])
	if !ok {
		return "", 0, ErrBadMediaURL
	}
	host, err = unbracket(s[:pos])
	return host, port, err
}

// unbracket 去掉 IPv6 外面的方括号；方括号里不是 IPv6 地址时报错，没有成对方括号时原样返回。
func unbracket(host string) (string, error) {
	if len(host) >= 2 && host[0] == '[' && host[len(host)-1] == ']' {
		inner := host[1 : len(host)-1]
		if a, err := netip.ParseAddr(inner); err != nil || !a.Is6() || a.Zone() != "" {
			return "", ErrBadMediaURL
		}
		return inner, nil
	}
	return host, nil
}

// scanPort 模拟 sscanf("%hu")：跳过前导空白，读可选的正负号和至少一位十进制数字，
// 数值按 strtoul 规则（负数取补码，超出 64 位按 ULONG_MAX），最后只留低 16 位。没有数字时返回 false。
func scanPort(s string) (uint16, bool) {
	s = strings.TrimLeft(s, " \t\n\v\f\r")
	neg := false
	if s != "" && (s[0] == '+' || s[0] == '-') {
		neg = s[0] == '-'
		s = s[1:]
	}
	var v uint64
	digits, overflow := 0, false
	for ; digits < len(s) && s[digits] >= '0' && s[digits] <= '9'; digits++ {
		d := uint64(s[digits] - '0')
		if v > (^uint64(0)-d)/10 {
			overflow = true
		}
		v = v*10 + d
	}
	if digits == 0 {
		return 0, false
	}
	if overflow {
		v = ^uint64(0)
	} else if neg {
		v = -v
	}
	return uint16(v & (1<<maxPortBits - 1)), true
}

// isIP 判断字符串是不是 IPv4 或 IPv6 地址，和 inet_pton 一样不接受区域标识和前导零；遇到 NUL 就截断（C 字符串）。
func isIP(s string) bool {
	if i := strings.IndexByte(s, 0); i >= 0 {
		s = s[:i]
	}
	a, err := netip.ParseAddr(s)
	return err == nil && a.Zone() == ""
}
