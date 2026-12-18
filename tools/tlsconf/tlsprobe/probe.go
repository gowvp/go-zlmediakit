// Package tlsprobe 是 TLS 证书选择的对照探测工具：对一个 TLS 地址用指定的 SNI、协议版本和套件握手，
// 记录服务端送出的叶子证书 CN、链长度、协商结果。同一套探针既对官方版跑（录金样），也对 Go 版跑（比对金样）。
package tlsprobe

import (
	"crypto/tls"
	"fmt"
	"net"
	"time"
)

const (
	// dialTimeout 是单次握手的总超时；官方版在 qemu 模拟下启动 TLS 较慢，留足时间。
	dialTimeout = 10 * time.Second
	// holdProbeRequest 是对「保持住的连接」发送的探活请求；官方版和 Go 版的探针服务都会回应任意字节。
	holdProbeRequest = "GET / HTTP/1.1\r\nHost: probe\r\nConnection: keep-alive\r\n\r\n"
)

// Probe 描述一次握手探测：用什么 SNI、限制哪些版本和套件。
type Probe struct {
	SNI     string   `json:"sni"`               // 为空表示不发 SNI
	Min     string   `json:"min,omitempty"`     // 最低协议版本，如 "TLS1.2"；空表示不限
	Max     string   `json:"max,omitempty"`     // 最高协议版本；空表示不限
	Ciphers []string `json:"ciphers,omitempty"` // TLS 1.2 及以下只提供这些套件；空表示用 Go 默认
}

// Result 是一次探测的结果。
type Result struct {
	OK      bool   `json:"ok"`                // 握手是否成功
	CN      string `json:"cn,omitempty"`      // 服务端叶子证书的第一个 CN
	Chain   int    `json:"chain,omitempty"`   // 服务端送出的证书个数
	Version string `json:"version,omitempty"` // 协商出的协议版本
	Cipher  string `json:"cipher,omitempty"`  // 协商出的套件
	Alive   bool   `json:"alive,omitempty"`   // 仅「检查保持的连接」步骤使用：连接是否还能收发
}

// versions 是版本名和 crypto/tls 常量的对照。
var versions = map[string]uint16{
	"TLS1.0": tls.VersionTLS10,
	"TLS1.1": tls.VersionTLS11,
	"TLS1.2": tls.VersionTLS12,
	"TLS1.3": tls.VersionTLS13,
}

// clientConfig 把探针翻译成 tls.Config：不校验服务端证书（对照的是服务端送出哪张证书，不是证书是否可信）。
func clientConfig(p Probe) (*tls.Config, error) {
	cfg := &tls.Config{ServerName: p.SNI, InsecureSkipVerify: true}
	for _, v := range []struct {
		name string
		dst  *uint16
	}{{p.Min, &cfg.MinVersion}, {p.Max, &cfg.MaxVersion}} {
		if v.name == "" {
			continue
		}
		ver, ok := versions[v.name]
		if !ok {
			return nil, fmt.Errorf("未知协议版本 %q", v.name)
		}
		*v.dst = ver
	}
	ids, err := cipherIDs(p.Ciphers)
	if err != nil {
		return nil, err
	}
	cfg.CipherSuites = ids
	return cfg, nil
}

// cipherIDs 把套件名换成 crypto/tls 的编号，安全和不安全的套件列表都查。
func cipherIDs(names []string) ([]uint16, error) {
	var ids []uint16
	for _, n := range names {
		id, ok := cipherID(n)
		if !ok {
			return nil, fmt.Errorf("未知套件 %q", n)
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// cipherID 按名字查一个套件编号。
func cipherID(name string) (uint16, bool) {
	for _, list := range [][]*tls.CipherSuite{tls.CipherSuites(), tls.InsecureCipherSuites()} {
		for _, s := range list {
			if s.Name == name {
				return s.ID, true
			}
		}
	}
	return 0, false
}

// resultOf 从握手后的连接状态提取记录项。
func resultOf(st tls.ConnectionState) Result {
	r := Result{OK: true, Chain: len(st.PeerCertificates), Version: tls.VersionName(st.Version), Cipher: tls.CipherSuiteName(st.CipherSuite)}
	if len(st.PeerCertificates) > 0 {
		r.CN = firstCN(st.PeerCertificates[0].Subject.Names)
	}
	return r
}

// Do 对 addr 做一次握手并关闭连接，返回结果；握手失败时 OK 为 false，不算错误。
// 配置本身不合法（未知版本、套件名）才返回 error。
func Do(addr string, p Probe) (Result, error) {
	conn, res, err := dial(addr, p)
	if err != nil {
		return Result{}, err
	}
	if conn != nil {
		_ = conn.Close() // 尽力清理：探测结束
	}
	return res, nil
}

// dial 做握手；成功时返回仍然打开的连接，失败时连接为 nil、结果 OK 为 false。
func dial(addr string, p Probe) (*tls.Conn, Result, error) {
	cfg, err := clientConfig(p)
	if err != nil {
		return nil, Result{}, err
	}
	d := &net.Dialer{Timeout: dialTimeout}
	conn, derr := tls.DialWithDialer(d, "tcp", addr, cfg)
	if derr != nil {
		return nil, Result{}, nil
	}
	return conn, resultOf(conn.ConnectionState()), nil
}

// Hold 握手并保持连接，用于热加载后验证旧连接没有被打断；调用方负责关闭。
func Hold(addr string, p Probe) (*tls.Conn, Result, error) {
	conn, res, err := dial(addr, p)
	if err == nil && conn == nil {
		return nil, res, fmt.Errorf("保持连接的握手失败")
	}
	return conn, res, err
}

// Alive 检查保持住的连接还能不能收发：发一个请求，能读到任意回应就算活着。
func Alive(conn *tls.Conn) bool {
	if err := conn.SetDeadline(time.Now().Add(dialTimeout)); err != nil {
		return false
	}
	if _, err := conn.Write([]byte(holdProbeRequest)); err != nil {
		return false
	}
	buf := make([]byte, 1)
	_, err := conn.Read(buf)
	return err == nil
}
