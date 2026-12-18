package tlsconf

import (
	"crypto/tls"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/gowvp/go-zlmediakit/tools/probes/golden"
	"github.com/gowvp/go-zlmediakit/tools/tlsconf/tlsprobe"
)

// httpOKReply 是探针服务对任意请求的回应，只用来证明连接还活着。
const httpOKReply = "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n"

// goTarget 是 Go 版的 TLS 服务：用 Store 的服务端配置监听回环地址，对任意请求回一个 200。
type goTarget struct {
	store *Store
	path  string
	ln    net.Listener
	wg    sync.WaitGroup
	mu    sync.Mutex
	conns []net.Conn
}

// Start 加载证书并开始监听。加载失败（比如无效证书）不是启动失败，和官方版一样继续运行，只是没有可用证书。
func (g *goTarget) Start(certPath string) (string, error) {
	g.store = NewStore()
	g.path = certPath
	_, _ = g.store.LoadPath(certPath) // 尽力清理：加载失败时服务照常启动，握手会失败，这正是要验证的行为
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	g.ln = ln
	g.wg.Add(1)
	go g.accept()
	return ln.Addr().String(), nil
}

// accept 接受连接，每条连接起一个 goroutine 做握手和回应。
func (g *goTarget) accept() {
	defer g.wg.Done()
	cfg := g.store.ServerConfig()
	for {
		raw, err := g.ln.Accept()
		if err != nil {
			return
		}
		g.mu.Lock()
		g.conns = append(g.conns, raw)
		g.mu.Unlock()
		g.wg.Add(1)
		go func() {
			defer g.wg.Done()
			serveProbe(tls.Server(raw, cfg))
		}()
	}
}

// serveProbe 完成握手后，每读到数据就回一个 200，直到连接断开。
func serveProbe(c *tls.Conn) {
	defer c.Close()
	if err := c.Handshake(); err != nil {
		return
	}
	buf := make([]byte, 1024)
	for {
		if _, err := c.Read(buf); err != nil {
			return
		}
		if _, err := c.Write([]byte(httpOKReply)); err != nil {
			return
		}
	}
}

// Reload 重新加载证书路径，等价于官方版收到 SIGHUP；加载出错（比如文件被删光）按官方版处理，不算失败。
func (g *goTarget) Reload() error {
	_, _ = g.store.LoadPath(g.path) // 尽力清理：重载失败时保留原有证书，这是被验证的行为
	return nil
}

// Stop 关闭监听和所有连接。
func (g *goTarget) Stop() error {
	err := g.ln.Close()
	g.mu.Lock()
	for _, c := range g.conns {
		_ = c.Close() // 尽力清理：连接可能已经被对端关闭
	}
	g.mu.Unlock()
	g.wg.Wait()
	return err
}

// loadGolden 读取官方版录下的场景金样。
func loadGolden(t *testing.T) map[string][]tlsprobe.Entry {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(golden.Root(), "testdata", "golden", "tls", "scenarios.json"))
	if err != nil {
		t.Fatal(err)
	}
	var g map[string][]tlsprobe.Entry
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

// sameEntry 比较一条探测结果。协商出的 TLS 1.3 套件由双方各自的偏好决定（C 级差异，不比较）；
// 其余字段（是否成功、CN、链长度、协议版本、TLS 1.2 套件、连接是否存活）必须一致。
func sameEntry(want, got tlsprobe.Entry) bool {
	if want.Version == "TLS 1.3" {
		want.Cipher, got.Cipher = "", ""
	}
	return want == got
}

// TestGolden_AllScenarios 把官方版实测的每个场景（证书格式、选证、目录扫描、热加载、协议与套件）在 Go 版上重放，
// 逐条对照。dir-multi 场景里官方版的默认证书是 *.wild.example.com，恰好也是文件名字典序最后一个加载成功的证书，
// 所以 Go 版按字典序加载就能得到相同的默认证书。
func TestGolden_AllScenarios(t *testing.T) {
	g := loadGolden(t)
	testdata := filepath.Join(golden.Root(), "testdata", "tls")
	for _, sc := range tlsprobe.Scenarios() {
		t.Run(sc.Name, func(t *testing.T) {
			want, ok := g[sc.Name]
			if !ok {
				t.Fatalf("金样里没有场景 %s", sc.Name)
			}
			got, err := tlsprobe.Run(&goTarget{}, sc, testdata, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(want) {
				t.Fatalf("记录数 got %d want %d", len(got), len(want))
			}
			for i := range want {
				if !sameEntry(want[i], got[i]) {
					t.Errorf("步骤 %d %s：官方版 %+v，Go 版 %+v", i, want[i].Step, want[i], got[i])
				}
			}
		})
	}
}
