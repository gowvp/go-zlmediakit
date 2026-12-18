package tlsconf

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"
)

// makePEM 生成一份自签名证书加私钥的 PEM，cn 可以为空（证书没有 CN），notAfter 为零值时一小时后过期。
func makePEM(t *testing.T, cn string, notAfter time.Time) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if notAfter.IsZero() {
		notAfter = time.Now().Add(time.Hour)
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: cn, Organization: []string{"t"}},
		NotBefore:    notAfter.Add(-2 * time.Hour),
		NotAfter:     notAfter,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kb, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	out := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	return append(out, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb})...)
}

// storeWith 返回依次加载了若干 CN 证书的仓库。
func storeWith(t *testing.T, cns ...string) *Store {
	t.Helper()
	s := NewStore()
	for _, cn := range cns {
		if err := s.LoadData(makePEM(t, cn, time.Time{}), ""); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

// cnOf 返回仓库对某个 SNI 选出的证书的 CN，没有证书时返回 "<none>"。
func cnOf(t *testing.T, s *Store, sni string) string {
	t.Helper()
	c, err := s.getCertificate(&tls.ClientHelloInfo{ServerName: sni})
	if err != nil {
		return "<none>"
	}
	x, err := x509.ParseCertificate(c.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	return x.Subject.CommonName
}

// certFor 返回仓库对某个 SNI 选出的证书，选不出来直接让测试失败。
func certFor(t *testing.T, s *Store, sni string) *tls.Certificate {
	t.Helper()
	c, err := s.getCertificate(&tls.ClientHelloInfo{ServerName: sni})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// TestSelect_ExactCaseInsensitive 精确匹配不区分大小写，和官方版的证书表一致。
func TestSelect_ExactCaseInsensitive(t *testing.T) {
	s := storeWith(t, "a.example.com", "b.example.com")
	for sni, want := range map[string]string{
		"a.example.com": "a.example.com",
		"A.Example.COM": "a.example.com",
		"b.example.com": "b.example.com",
	} {
		if got := cnOf(t, s, sni); got != want {
			t.Errorf("%s: got %s want %s", sni, got, want)
		}
	}
}

// TestSelect_DefaultIsLastLoaded 没有 SNI 或没命中时用最近加载的证书。
func TestSelect_DefaultIsLastLoaded(t *testing.T) {
	s := storeWith(t, "a.example.com", "b.example.com")
	for _, sni := range []string{"", "other.example.com"} {
		if got := cnOf(t, s, sni); got != "b.example.com" {
			t.Errorf("sni %q: got %s", sni, got)
		}
	}
}

// TestSelect_Wildcard 通配符：多级子域名命中，裸域名不命中，后缀要贴在末尾，键只看第一次出现的位置。
func TestSelect_Wildcard(t *testing.T) {
	s := storeWith(t, "*.example.com", "plain.test")
	cases := map[string]string{
		"a.example.com":                   "*.example.com",
		"A.B.EXAMPLE.com":                 "*.example.com",
		"example.com":                     "plain.test", // 裸域名不命中，用默认证书
		"a.example.com.cn":                "plain.test", // 后缀没贴在末尾
		"x.example.com.example.com":       "plain.test", // 只看第一次出现的位置，它不在末尾
		"plain.test":                      "plain.test",
		"x.example.com.example.com.a.com": "plain.test",
	}
	for sni, want := range cases {
		if got := cnOf(t, s, sni); got != want {
			t.Errorf("%s: got %s want %s", sni, got, want)
		}
	}
}

// TestSelect_WildcardOrder 多个通配符都能命中时，按键的字典序取第一个。
func TestSelect_WildcardOrder(t *testing.T) {
	s := storeWith(t, "*.b.example.com", "*.example.com", "other.test")
	if got := cnOf(t, s, "x.b.example.com"); got != "*.b.example.com" {
		t.Fatalf("got %s", got)
	}
	if got := cnOf(t, s, "x.example.com"); got != "*.example.com" {
		t.Fatalf("got %s", got)
	}
}

// TestSelect_EmptyCNFallback 只有 CN 为空的证书时，所有 SNI 都用它。
func TestSelect_EmptyCNFallback(t *testing.T) {
	s := storeWith(t, "")
	for _, sni := range []string{"", "x.example.com"} {
		if got := cnOf(t, s, sni); got != "" {
			t.Errorf("sni %q: got %q", sni, got)
		}
	}
	if err := s.LoadData(makePEM(t, "named.test", time.Time{}), ""); err != nil {
		t.Fatal(err)
	}
	if got := cnOf(t, s, ""); got != "named.test" {
		t.Fatalf("有默认证书后应优先默认证书，got %q", got)
	}
}

// TestSelect_NoCertificate 空仓库握手选证返回错误。
func TestSelect_NoCertificate(t *testing.T) {
	if got := cnOf(t, NewStore(), "a.test"); got != "<none>" {
		t.Fatalf("got %s", got)
	}
}

// TestSelect_SameCNReplaces 同名证书（不区分大小写）后加载的替换先加载的。
func TestSelect_SameCNReplaces(t *testing.T) {
	s := NewStore()
	old, fresh := makePEM(t, "A.test", time.Time{}), makePEM(t, "a.TEST", time.Time{})
	for _, d := range [][]byte{old, fresh} {
		if err := s.LoadData(d, ""); err != nil {
			t.Fatal(err)
		}
	}
	c, err := s.getCertificate(&tls.ClientHelloInfo{ServerName: "a.test"})
	if err != nil {
		t.Fatal(err)
	}
	want, err := tls.X509KeyPair(fresh, fresh)
	if err != nil {
		t.Fatal(err)
	}
	if string(c.Certificate[0]) != string(want.Certificate[0]) {
		t.Fatal("没有替换成新证书")
	}
}

// writeFiles 在目录里按名字写文件。
func writeFiles(t *testing.T, dir string, files map[string][]byte) {
	t.Helper()
	for name, data := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestLoadPath_File 路径是文件时只加载这个文件。
func TestLoadPath_File(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string][]byte{"a.pem": makePEM(t, "a.test", time.Time{})})
	s := NewStore()
	n, err := s.LoadPath(filepath.Join(dir, "a.pem"))
	if err != nil || n != 1 {
		t.Fatalf("n=%d err=%v", n, err)
	}
}

// TestLoadPath_Missing 路径不存在时返回错误，仓库仍然可用（空）。
func TestLoadPath_Missing(t *testing.T) {
	s := NewStore()
	if n, err := s.LoadPath(filepath.Join(t.TempDir(), "none.pem")); err == nil || n != 0 {
		t.Fatalf("n=%d err=%v", n, err)
	}
}

// TestLoadPath_Dir 文件夹：按文件名顺序加载，跳过隐藏文件和子目录，坏文件不影响其他文件，最后加载的是默认证书。
func TestLoadPath_Dir(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string][]byte{
		"1.pem":          makePEM(t, "one.test", time.Time{}),
		"2.pem":          makePEM(t, "two.test", time.Time{}),
		"3-bad.pem":      []byte("garbage"),
		".hidden.pem":    makePEM(t, "hidden.test", time.Time{}),
		"sub/in-sub.pem": makePEM(t, "sub.test", time.Time{}),
	})
	s := NewStore()
	n, err := s.LoadPath(dir)
	if n != 2 || err == nil {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if got := cnOf(t, s, ""); got != "two.test" {
		t.Fatalf("默认证书 got %s", got)
	}
	for _, sni := range []string{"hidden.test", "sub.test"} {
		if got := cnOf(t, s, sni); got != "two.test" {
			t.Errorf("%s 不应被加载，got %s", sni, got)
		}
	}
}

// TestLoadPath_EmptyDir 空文件夹加载 0 个、没有错误。
func TestLoadPath_EmptyDir(t *testing.T) {
	if n, err := NewStore().LoadPath(t.TempDir()); n != 0 || err != nil {
		t.Fatalf("n=%d err=%v", n, err)
	}
}

// TestReload_MergeOnly 重载只增不删：证书被替换后新连接用新证书，被删除的证书仍然保留，坏文件不影响旧证书。
func TestReload_MergeOnly(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string][]byte{
		"a.pem": makePEM(t, "a.test", time.Time{}),
		"b.pem": makePEM(t, "b.test", time.Time{}),
	})
	s := NewStore()
	if _, err := s.LoadPath(dir); err != nil {
		t.Fatal(err)
	}
	before := certFor(t, s, "a.test")

	writeFiles(t, dir, map[string][]byte{"a.pem": makePEM(t, "a.test", time.Time{}), "c.pem": makePEM(t, "c.test", time.Time{}), "b.pem": []byte("broken")})
	if _, err := s.LoadPath(dir); err == nil {
		t.Fatal("坏文件应返回错误")
	}
	after := certFor(t, s, "a.test")
	if string(before.Certificate[0]) == string(after.Certificate[0]) {
		t.Error("a.test 应换成新证书")
	}
	for _, cn := range []string{"b.test", "c.test"} {
		if got := cnOf(t, s, cn); got != cn {
			t.Errorf("%s: got %s", cn, got)
		}
	}
	if err := os.Remove(filepath.Join(dir, "c.pem")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LoadPath(dir); err == nil {
		t.Fatal("b.pem 仍是坏文件")
	}
	if got := cnOf(t, s, "c.test"); got != "c.test" {
		t.Errorf("被删除的证书应保留，got %s", got)
	}
}

// startServer 用仓库的服务端配置监听回环地址，返回地址；握手后立刻关闭连接。
func startServer(t *testing.T, s *Store) string {
	t.Helper()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", s.ServerConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() }) // 尽力清理：测试结束关闭监听
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_ = c.(*tls.Conn).Handshake() // 尽力清理：握手失败由客户端一侧断言
			}()
		}
	}()
	return ln.Addr().String()
}

// dialCN 用 ClientConfig 连接并返回对端证书的 CN。
func dialCN(t *testing.T, addr, sni string) (string, error) {
	t.Helper()
	cfg := ClientConfig()
	cfg.ServerName = sni
	c, err := tls.Dial("tcp", addr, cfg)
	if err != nil {
		return "", err
	}
	defer c.Close()
	return c.ConnectionState().PeerCertificates[0].Subject.CommonName, nil
}

// TestServerConfig_HotReloadVisibleToNewConnections 重载后新连接立刻看到新证书。
func TestServerConfig_HotReloadVisibleToNewConnections(t *testing.T) {
	s := storeWith(t, "old.test")
	addr := startServer(t, s)
	if cn, err := dialCN(t, addr, ""); err != nil || cn != "old.test" {
		t.Fatalf("cn=%s err=%v", cn, err)
	}
	if err := s.LoadData(makePEM(t, "new.test", time.Time{}), ""); err != nil {
		t.Fatal(err)
	}
	if cn, err := dialCN(t, addr, ""); err != nil || cn != "new.test" {
		t.Fatalf("cn=%s err=%v", cn, err)
	}
}

// TestServerConfig_EmptyStoreFailsHandshake 没有任何证书时握手失败。
func TestServerConfig_EmptyStoreFailsHandshake(t *testing.T) {
	addr := startServer(t, NewStore())
	if _, err := dialCN(t, addr, "a.test"); err == nil {
		t.Fatal("应握手失败")
	}
}

// TestServerConfig_RejectsOldVersionsAndWeakCiphers 服务端拒绝 TLS 1.1 和 RSA 密钥交换套件。
func TestServerConfig_RejectsOldVersionsAndWeakCiphers(t *testing.T) {
	addr := startServer(t, storeWith(t, "a.test"))
	old := &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS10, MaxVersion: tls.VersionTLS11}
	if c, err := tls.Dial("tcp", addr, old); err == nil {
		c.Close()
		t.Fatal("TLS 1.1 应被拒绝")
	}
	rsa := &tls.Config{InsecureSkipVerify: true, MaxVersion: tls.VersionTLS12, CipherSuites: []uint16{tls.TLS_RSA_WITH_AES_128_GCM_SHA256}}
	if c, err := tls.Dial("tcp", addr, rsa); err == nil {
		c.Close()
		t.Fatal("RSA 密钥交换应被拒绝")
	}
}

// TestServerConfig_TLS12Suite TLS 1.2 协商出的是 ECDHE 套件。
func TestServerConfig_TLS12Suite(t *testing.T) {
	addr := startServer(t, storeWith(t, "a.test"))
	c, err := tls.Dial("tcp", addr, &tls.Config{InsecureSkipVerify: true, MaxVersion: tls.VersionTLS12})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if got := c.ConnectionState().CipherSuite; got != tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256 {
		t.Fatalf("got %s", tls.CipherSuiteName(got))
	}
}

// TestClientConfig_IgnoresInvalidCertificate 客户端不校验证书：过期的自签名证书也能连上。
func TestClientConfig_IgnoresInvalidCertificate(t *testing.T) {
	s := NewStore()
	if err := s.LoadData(makePEM(t, "expired.test", time.Now().Add(-time.Hour)), ""); err != nil {
		t.Fatal(err)
	}
	if cn, err := dialCN(t, startServer(t, s), "other.name"); err != nil || cn != "expired.test" {
		t.Fatalf("cn=%s err=%v", cn, err)
	}
}

// TestClientConfig_Settings 客户端最低 TLS 1.2，套件里保留 RSA 密钥交换、去掉 3DES 和 RC4。
func TestClientConfig_Settings(t *testing.T) {
	cfg := ClientConfig()
	if cfg.MinVersion != tls.VersionTLS12 || !cfg.InsecureSkipVerify {
		t.Fatalf("%+v", cfg)
	}
	if !slices.Contains(cfg.CipherSuites, tls.TLS_RSA_WITH_AES_128_GCM_SHA256) {
		t.Fatal("客户端套件应包含 RSA 密钥交换")
	}
	for _, bad := range []uint16{tls.TLS_RSA_WITH_RC4_128_SHA, tls.TLS_RSA_WITH_3DES_EDE_CBC_SHA} {
		if slices.Contains(cfg.CipherSuites, bad) {
			t.Fatalf("不应包含 %s", tls.CipherSuiteName(bad))
		}
	}
}

// TestStore_ConcurrentHandshakeAndReload 并发握手和反复加载，配合 -race 检查没有数据竞争。
func TestStore_ConcurrentHandshakeAndReload(t *testing.T) {
	s := storeWith(t, "base.test")
	addr := startServer(t, s)
	data := makePEM(t, "hot.test", time.Time{})
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for range 20 {
				if err := s.LoadData(data, ""); err != nil {
					t.Error(err)
					return
				}
			}
		}()
		go func() {
			defer wg.Done()
			for range 10 {
				if _, err := dialCN(t, addr, "x.test"); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()
}

// TestMatchWildcard_EmptyTable 空表不会命中任何通配符，也不会 panic。
func TestMatchWildcard_EmptyTable(t *testing.T) {
	if (&table{}).matchWildcard("a.test") != nil {
		t.Fatal("空表不应命中")
	}
}
