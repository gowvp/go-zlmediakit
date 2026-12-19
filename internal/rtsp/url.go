package rtsp

import (
	"errors"
	"net"
	"strconv"
	"strings"

	"github.com/bluenviron/gortsplib/v5/pkg/base"
)

const (
	// clientURLLimit 与 gortsplib 读取 RTSP 请求的地址上限一致。
	clientURLLimit = 2048
	// 两个默认端口与官方 RtspUrl::setup 一致，显式端口仍保留在请求行。
	rtspPort  = 554
	rtspsPort = 322
)

// ClientURL 区分拨号地址和请求地址，避免把凭据发到请求行。
type ClientURL struct {
	Scheme, Host, App, Stream, User, Password, Raw string
	Port                                           int
	uri                                            *base.URL
}

// ParseClientURL 保留查询串与转义路径，用原地址计算鉴权所需的 URI。
func ParseClientURL(raw string) (*ClientURL, error) {
	if raw == "" || len(raw) > clientURLLimit || strings.ContainsAny(raw, " \r\n\t") {
		return nil, errors.New("rtsp: 地址无效")
	}
	u, err := base.ParseURL(raw)
	if err != nil || u.Hostname() == "" {
		return nil, errors.New("rtsp: 地址格式不合法")
	}
	port := rtspPort
	if u.Scheme == "rtsps" {
		port = rtspsPort
	}
	if u.Port() != "" {
		n, err := strconv.ParseUint(u.Port(), 10, 16)
		if err != nil || n == 0 {
			return nil, errors.New("rtsp: 端口无效")
		}
		port = int(n)
	}
	app, stream, _ := strings.Cut(strings.TrimPrefix(u.Path, "/"), "/")
	parsed := &ClientURL{Scheme: u.Scheme, Host: u.Hostname(), Port: port, App: app, Stream: stream, User: u.User.Username(), Raw: u.CloneWithoutCredentials().String(), uri: u}
	if password, supplied := u.User.Password(); supplied {
		parsed.Password = password
	}
	return parsed, nil
}

// address 补全默认端口并给 IPv6 地址加方括号，供两种客户端拨号。
func (u *ClientURL) address() string { return net.JoinHostPort(u.Host, strconv.Itoa(u.Port)) }
