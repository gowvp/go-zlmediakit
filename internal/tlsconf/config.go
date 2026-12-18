package tlsconf

import (
	"crypto/tls"
	"slices"
	"strings"
)

// serverCipherSuites 是服务端允许的 TLS 1.2 套件：只留前向保密（ECDHE）的 AES-GCM 和 CHACHA20，
// 和官方版 SSL_Initor 的服务端套件列表一致。TLS 1.3 的套件不受这个列表影响（OpenSSL 和 Go 都如此）。
var serverCipherSuites = []uint16{
	tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
	tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,
	tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
	tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
	tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256,
	tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256,
}

// ServerConfig 返回给 TLS 监听用的配置：握手时按 SNI 从仓库选证书，最低 TLS 1.2，套件限定为 serverCipherSuites。
// 每次调用返回新的配置对象，但证书都来自同一个仓库，热加载后新连接立刻用新证书。
func (s *Store) ServerConfig() *tls.Config {
	return &tls.Config{
		MinVersion:     tls.VersionTLS12,
		CipherSuites:   serverCipherSuites,
		GetCertificate: s.getCertificate,
	}
}

// ClientConfig 返回给对外发起 TLS 连接（拉流、Hook 回调、代理推流）用的配置。
// 官方版客户端默认不校验服务端证书（验证模式为 SSL_VERIFY_NONE，回调里忽略无效证书），最低 TLS 1.2；
// 套件列表是 "ALL:!ADH:!LOW:!EXP:!MD5:!3DES:!DES:!IDEA:!RC4:!SEED-SHA"，比服务端宽松，保留 RSA 密钥交换以兼容旧服务端。
// Go 默认不启用 RSA 密钥交换套件，所以这里显式列出 Go 支持的全部套件，只去掉 3DES 和 RC4。
func ClientConfig() *tls.Config {
	var suites []uint16
	for _, cs := range slices.Concat(tls.CipherSuites(), tls.InsecureCipherSuites()) {
		if strings.Contains(cs.Name, "3DES") || strings.Contains(cs.Name, "RC4") {
			continue
		}
		suites = append(suites, cs.ID)
	}
	return &tls.Config{
		MinVersion:         tls.VersionTLS12,
		CipherSuites:       suites,
		InsecureSkipVerify: true, // 与官方版一致：不校验服务端证书
	}
}
