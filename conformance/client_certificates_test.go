package conformance

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"math/big"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// TestClientCertificates 用两种证书和不同 TLS 版本验证同一客户端的双向媒体，避免只验证握手。
// 证书由隔离的测试 CA 或自签名签发，不向系统安装根证书。
func TestClientCertificates(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "通过 TLS 端口发布和拉取双轨媒体"})
	for _, self := range []bool{false, true} {
		name := "ca"
		version := uint16(tls.VersionTLS13)
		if self {
			name = "expired"
			version = tls.VersionTLS12
		}
		c.Doc(name, func(s harness.Server) (any, error) {
			addr := certificateRelay(t, harness.ServerAddr(s, s.Ports().RTMP), &tls.Config{Certificates: []tls.Certificate{relayCert(t, self)}, MinVersion: version, MaxVersion: version})
			return checkClientMedia(t, "rtmps://viewer:p%40ss@"+addr+"/live/nested/"+name+"%20sample?token=x%2By&vhost=__defaultVhost__")
		})
	}
}

// relayCert 生成有效的回环证书或已过期的异名证书，使测试能发现证书策略的变化。
func relayCert(t *testing.T, self bool) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: now.Add(-2 * time.Hour), NotAfter: now.Add(time.Hour), IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	root := cert
	parent := key
	if self {
		cert.NotAfter = now.Add(-time.Hour)
		cert.IPAddresses = []net.IP{net.IPv4(127, 0, 0, 2)}
	} else {
		parent, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		root = &x509.Certificate{SerialNumber: big.NewInt(2), NotBefore: cert.NotBefore, NotAfter: cert.NotAfter, IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, root, &key.PublicKey, parent)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// certificateRelay 转发到同一个真实服务，TLS 只在本机终止，关闭时等转发协程退出。
func certificateRelay(t *testing.T, backend string, cfg *tls.Config) string {
	t.Helper()
	l, err := tls.Listen("tcp4", "127.0.0.1:0", cfg)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	t.Cleanup(func() {
		_ = l.Close() // 尽力清理：让接收协程退出
		wg.Wait()
	})
	wg.Go(func() {
		for {
			front, err := l.Accept()
			if errors.Is(err, net.ErrClosed) {
				return
			}
			if err != nil {
				t.Error(err)
				return
			}
			wg.Go(func() { relayTLSConn(t, front, backend) })
		}
	})
	return l.Addr().String()
}

// relayTLSConn 同时复制推拉两端，任一端退出就关闭另一端，防止失败时残留连接。
func relayTLSConn(t *testing.T, front net.Conn, backend string) {
	defer func() {
		_ = front.Close() // 尽力清理：关闭测试 TLS 会话
	}()
	back, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", backend)
	if err != nil {
		t.Error(err)
		return
	}
	defer func() {
		_ = back.Close() // 尽力清理：关闭测试后端
	}()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var wg sync.WaitGroup
	for _, pair := range [][2]net.Conn{{front, back}, {back, front}} {
		wg.Go(func() {
			defer cancel()
			if _, err := io.Copy(pair[0], pair[1]); err != nil && !errors.Is(err, net.ErrClosed) {
				t.Logf("转发结束 %v", err)
			}
		})
	}
	<-ctx.Done()
	_ = front.Close() // 尽力清理：唤醒等待中的 TLS 读写
	_ = back.Close()  // 尽力清理：唤醒等待中的服务读写
	wg.Wait()
}
