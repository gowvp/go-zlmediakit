package rtmp

import (
	"errors"
	"math"
	"net/url"
	"strconv"
	"strings"
)

// ClientURL 结构体保存解析后的 RTMP/RTMPS 地址组件。
type ClientURL struct {
	Scheme   string // 协议方案：rtmp 或 rtmps
	Host     string // 服务器主机名或 IP
	Port     int    // 服务端端口号
	App      string // 应用名
	Stream   string // 流名称
	Vhost    string // 虚拟主机名
	TcURL    string // 连接命令使用的 tcUrl
	User     string // 认证用户名（可选）
	Password string // 认证密码（可选）
	RawQuery string // 原始查询参数
}

// ParseClientURL 原样保留转义路径和查询串，避免转发时破坏签名；凭据不写入 tcUrl 和错误。
func ParseClientURL(rawURL string) (*ClientURL, error) {
	invalid := errors.New("rtmp url非法")
	// 命令里的 AMF0 短字符串用两个字节记录长度。
	if len(rawURL) == 0 || len(rawURL) > math.MaxUint16 {
		return nil, invalid
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Hostname() == "" || (u.Scheme != "rtmp" && u.Scheme != "rtmps") || strings.HasSuffix(u.Host, ":") {
		return nil, invalid
	}
	port, ok := clientPort(u)
	if !ok {
		return nil, invalid
	}
	app, stream, _ := strings.Cut(strings.TrimPrefix(u.EscapedPath(), "/"), "/")
	if app == "" || stream == "" {
		return nil, invalid
	}
	if second, rest, ok := strings.Cut(stream, "/"); ok && second != "" {
		app += "/" + second
		stream = rest
		if stream == "" {
			return nil, invalid
		}
	}
	parsed := &ClientURL{
		Scheme: u.Scheme, Host: u.Hostname(), Port: port, App: app, Stream: stream,
		Vhost: u.Query().Get("vhost"), TcURL: u.Scheme + "://" + u.Host + "/" + app,
		User: u.User.Username(), RawQuery: u.RawQuery,
	}
	if pass, ok := u.User.Password(); ok {
		parsed.Password = pass
	}
	return parsed, nil
}

// streamName 为播放和发布复用同一个路径，避免鉴权参数被解析后重排。
func (u *ClientURL) streamName() string {
	if u.RawQuery != "" {
		return u.Stream + "?" + u.RawQuery
	}
	return u.Stream
}

// clientPort 只在地址省略端口时取默认值，避免把越界端口误连到其他服务。
func clientPort(u *url.URL) (int, bool) {
	if u.Port() != "" {
		port, err := strconv.Atoi(u.Port())
		return port, err == nil && port > 0 && port <= math.MaxUint16
	}
	if u.Scheme == "rtmps" {
		return 443, true
	}
	return 1935, true
}
