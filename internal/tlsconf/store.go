package tlsconf

import (
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

const (
	// wildcardPrefix 是通配符证书 CN 的前缀。
	wildcardPrefix = "*."
	// hiddenPrefix 是被扫描文件夹时跳过的隐藏文件名前缀。
	hiddenPrefix = "."
)

// table 是某一时刻的证书表，创建后不再修改：握手时无锁读取，加载时复制一份新表再整体替换。
type table struct {
	hosts    map[string]*tls.Certificate // 按 CN 登记，键是 ASCII 小写的 CN（官方版的表不区分大小写）
	wild     map[string]*tls.Certificate // 通配符证书，键是去掉星号并转小写的后缀，如 ".example.com"
	wildKeys []string                    // wild 的键，按字典序排好，匹配时按这个顺序找
	empty    *tls.Certificate            // CN 为空的证书，没有任何默认 CN 时兜底
	def      string                      // 默认证书在 hosts 里的键：最近一次加载成功的证书
}

// with 返回登记了新证书的新表：CN 非空的证书记到主机名表并成为默认证书，以 "*." 开头的同时登记为通配符；
// CN 为空的证书记为兜底证书。同名（不区分大小写）的证书会被替换；不会删除任何已有证书（热加载只增不删，和官方版一致）。
func (t *table) with(l *loaded) *table {
	n := &table{hosts: maps.Clone(t.hosts), wild: maps.Clone(t.wild), empty: t.empty, def: t.def}
	if n.hosts == nil {
		n.hosts, n.wild = map[string]*tls.Certificate{}, map[string]*tls.Certificate{}
	}
	if l.cn == "" {
		n.empty = l.cert
	} else {
		key := asciiLower(l.cn)
		n.hosts[key] = l.cert
		n.def = key
		if strings.HasPrefix(key, wildcardPrefix) {
			n.wild[key[1:]] = l.cert
		}
	}
	n.wildKeys = slices.Sorted(maps.Keys(n.wild))
	return n
}

// pick 按 SNI 选证书，规则和官方版 findCertificate 一致：
// SNI 非空时先精确匹配（不区分大小写，官方版的证书表用 strcasecmp 排序），再匹配通配符；都没命中或没有 SNI 时用默认证书；
// 没有默认证书时用兜底证书；什么证书都没有返回 nil（握手失败）。
func (t *table) pick(sni string) *tls.Certificate {
	if sni != "" {
		lower := asciiLower(sni)
		if c := t.hosts[lower]; c != nil {
			return c
		}
		if c := t.matchWildcard(lower); c != nil {
			return c
		}
	}
	if t.def != "" {
		return t.hosts[t.def]
	}
	return t.empty
}

// matchWildcard 按通配符键的字典序依次尝试（host 已转小写）：键（如 ".example.com"）在主机名里
// 第一次出现的位置，必须正好贴在主机名末尾才算命中。多级子域名命中，裸域名不命中；
// 键在主机名里出现过不止一次时只看第一次（官方版用 strcasestr，行为如此）。
func (t *table) matchWildcard(host string) *tls.Certificate {
	for _, key := range t.wildKeys {
		i := strings.Index(host, key)
		if i >= 0 && i+len(key) == len(host) {
			return t.wild[key]
		}
	}
	return nil
}

// asciiLower 只把 ASCII 大写字母转成小写，和 C 的 strcasestr 一样不处理其他字符。
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}

// Store 是进程里共用的证书仓库：加载证书、热加载、按 SNI 选证书。
// 握手路径只读原子指针里的不可变表，加载时整体替换，正在握手或已经建立的连接不受影响。
type Store struct {
	mu  sync.Mutex // 串行化加载
	tab atomic.Pointer[table]
}

// NewStore 创建一个空的证书仓库。
func NewStore() *Store {
	s := &Store{}
	s.tab.Store(&table{})
	return s
}

// LoadData 解析一份 pem 或 p12 数据并登记到仓库。解析失败返回错误，仓库保持原样。
func (s *Store) LoadData(data []byte, password string) error {
	l, err := parse(data, password)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tab.Store(s.tab.Load().with(l))
	slog.Debug("已加载证书", "cn", l.cn, "chain", len(l.cert.Certificate))
	return nil
}

// LoadFile 加载一个证书文件（pem 里同时放证书和私钥，或 p12）。官方版 main 不传口令，所以口令固定为空。
func (s *Store) LoadFile(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := s.LoadData(data, ""); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// LoadPath 按官方版 main 的规则加载：路径是文件就加载这一个文件；是文件夹就扫描一层
// （不进子目录，跳过以 "." 开头的隐藏文件），逐个加载，所以文件夹里最后一个加载成功的证书是默认证书。
// 官方版按 readdir 顺序扫描（系统相关），这里按文件名字典序。单个文件失败不影响其他文件，
// 所有失败合并成一个错误返回，调用方只需要记录日志，不应因此退出进程（官方版不检查加载结果）。
func (s *Store) LoadPath(path string) (loaded int, err error) {
	st, statErr := os.Stat(path)
	if statErr != nil || !st.IsDir() {
		if err := s.LoadFile(path); err != nil {
			return 0, err
		}
		return 1, nil
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return 0, err
	}
	var errs []error
	for _, e := range entries {
		full := filepath.Join(path, e.Name())
		if strings.HasPrefix(e.Name(), hiddenPrefix) || isDir(full) {
			continue
		}
		if ferr := s.LoadFile(full); ferr != nil {
			errs = append(errs, ferr)
			continue
		}
		loaded++
	}
	return loaded, errors.Join(errs...)
}

// isDir 判断路径是不是文件夹（跟随符号链接，和官方版 is_dir 一致）。
func isDir(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}

// getCertificate 是握手时的选证回调。
func (s *Store) getCertificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	c := s.tab.Load().pick(hello.ServerName)
	if c == nil {
		return nil, errors.New("没有可用的证书")
	}
	return c, nil
}
