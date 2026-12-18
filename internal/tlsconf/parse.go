// Package tlsconf 管理 TLS 证书：从 pem、p12 文件加载，按域名（SNI）选证书，支持热加载，
// 并给 HTTPS、RTMPS、RTSPS 等 TLS 服务端和各类客户端提供 *tls.Config。
// 加载、登记、选证的规则都和官方版一致（见各函数注释里的依据）。
package tlsconf

import (
	"crypto"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/pem"
	"errors"
	"slices"
	"strings"

	"software.sslmate.com/src/go-pkcs12"
)

const (
	// maxCommonNameLen 是证书 CN 的最大字节数：官方版用 256 字节的缓冲区读 CN，最多取 255 个字节。
	maxCommonNameLen = 255
	// pemCertificate、pemX509Certificate 是官方版（OpenSSL PEM_read_bio_X509）认的证书块类型。
	pemCertificate     = "CERTIFICATE"
	pemX509Certificate = "X509 CERTIFICATE"
)

// oidCommonName 是证书 subject 里 CN 属性的 OID。
var oidCommonName = asn1.ObjectIdentifier{2, 5, 4, 3}

// loaded 是从一个文件里成功解析出来的证书：可用于握手的证书链和登记用的 CN。
type loaded struct {
	cert *tls.Certificate
	cn   string
}

// parse 解析 pem 或 p12 数据，规则和官方版 SSL_Initor::loadCertificate 一致：
// 证书链依次尝试「PEM 里的全部证书块 → 连续的 DER 证书 → p12（只取叶子证书）」；
// 私钥取第一个 PEM 私钥块，没有再从 p12 里取；叶子证书和私钥必须匹配。任何一步失败都返回错误。
func parse(data []byte, password string) (*loaded, error) {
	chain := pemCerts(data)
	var p12Key crypto.PrivateKey
	if len(chain) == 0 {
		chain = derCerts(data)
	}
	if len(chain) == 0 {
		var leaf []byte
		leaf, p12Key = decodeP12(data, password)
		if leaf != nil {
			chain = [][]byte{leaf}
		}
	}
	if len(chain) == 0 {
		return nil, errors.New("文件里没有可用的证书")
	}
	key, err := privateKey(data, p12Key)
	if err != nil {
		return nil, err
	}
	return assemble(chain, key)
}

// pemCerts 依次读出 PEM 里的证书块，遇到解析不了的证书块就停止（和 OpenSSL 循环读取的行为一致）。
func pemCerts(data []byte) [][]byte {
	var out [][]byte
	for rest := data; ; {
		var blk *pem.Block
		blk, rest = pem.Decode(rest)
		if blk == nil {
			return out
		}
		if blk.Type != pemCertificate && blk.Type != pemX509Certificate {
			continue
		}
		if _, err := x509.ParseCertificate(blk.Bytes); err != nil {
			return out
		}
		out = append(out, blk.Bytes)
	}
}

// derCerts 读出连续拼接的 DER 证书，遇到解析不了的就停止。
func derCerts(data []byte) [][]byte {
	var out [][]byte
	for len(data) > 0 {
		var raw asn1.RawValue
		rest, err := asn1.Unmarshal(data, &raw)
		if err != nil {
			return out
		}
		if _, err := x509.ParseCertificate(raw.FullBytes); err != nil {
			return out
		}
		out = append(out, raw.FullBytes)
		data = rest
	}
	return out
}

// decodeP12 解析 p12，返回叶子证书的 DER 和私钥；解析失败（含口令错误）返回 nil。
func decodeP12(data []byte, password string) ([]byte, crypto.PrivateKey) {
	key, leaf, _, err := pkcs12.DecodeChain(data, password)
	if err != nil {
		return nil, nil
	}
	return leaf.Raw, key
}

// privateKey 返回私钥：优先取 PEM 里第一个私钥块；PEM 里没有私钥块时用 p12 里的私钥。
// 遇到加密的私钥块直接失败，不再往后找：官方版 main 不传口令，带口令的 PEM 私钥读不出来。
func privateKey(data []byte, p12Key crypto.PrivateKey) (crypto.PrivateKey, error) {
	for rest := data; ; {
		var blk *pem.Block
		blk, rest = pem.Decode(rest)
		if blk == nil {
			break
		}
		key, isKey, err := pemKey(blk)
		if isKey {
			return key, err
		}
	}
	if p12Key != nil {
		return p12Key, nil
	}
	return nil, errors.New("文件里没有可用的私钥")
}

// pemKey 解析一个 PEM 块：isKey 表示它是私钥块（不管解析是否成功），不是私钥块的调用方应当继续往后找。
func pemKey(blk *pem.Block) (key crypto.PrivateKey, isKey bool, err error) {
	switch blk.Type {
	case "PRIVATE KEY", "RSA PRIVATE KEY", "EC PRIVATE KEY", "ENCRYPTED PRIVATE KEY":
	default:
		return nil, false, nil
	}
	if blk.Type == "ENCRYPTED PRIVATE KEY" || strings.Contains(blk.Headers["Proc-Type"], "ENCRYPTED") {
		return nil, true, errors.New("私钥已加密，不支持")
	}
	key, err = parseKeyDER(blk.Type, blk.Bytes)
	return key, true, err
}

// parseKeyDER 按块类型解析未加密的私钥 DER。
func parseKeyDER(typ string, der []byte) (crypto.PrivateKey, error) {
	switch typ {
	case "RSA PRIVATE KEY":
		return x509.ParsePKCS1PrivateKey(der)
	case "EC PRIVATE KEY":
		return x509.ParseECPrivateKey(der)
	}
	return x509.ParsePKCS8PrivateKey(der)
}

// assemble 校验叶子证书和私钥匹配，组装成 tls.Certificate 并取出登记用的 CN。
func assemble(chain [][]byte, key crypto.PrivateKey) (*loaded, error) {
	leaf, err := x509.ParseCertificate(chain[0])
	if err != nil {
		return nil, err
	}
	signer, ok := key.(crypto.Signer)
	if !ok {
		return nil, errors.New("私钥类型不支持签名")
	}
	pub, ok := signer.Public().(interface{ Equal(crypto.PublicKey) bool })
	if !ok || !pub.Equal(leaf.PublicKey) {
		return nil, errors.New("私钥和证书不匹配")
	}
	cert := &tls.Certificate{Certificate: slices.Clone(chain), PrivateKey: key, Leaf: leaf}
	return &loaded{cert: cert, cn: commonName(leaf.Subject.Names)}, nil
}

// commonName 取 subject 里第一个 CN，最多 255 字节，没有 CN 返回空串。
func commonName(names []pkix.AttributeTypeAndValue) string {
	i := slices.IndexFunc(names, func(a pkix.AttributeTypeAndValue) bool { return a.Type.Equal(oidCommonName) })
	if i < 0 {
		return ""
	}
	s, _ := names[i].Value.(string)
	return s[:min(len(s), maxCommonNameLen)]
}
