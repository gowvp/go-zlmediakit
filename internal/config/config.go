// Package config 实现 config.ini 的读写和全部配置键。
//
// 对外效果和官方版一致：同样的 config.ini 读进来、同样的内容写出去（注释、顺序、CRLF、
// 默认值（已登记的 Go-ZLM 调优项除外）、随机 api.secret 的改写都一样），并且从一开始就登记官方版全部 184 个配置键，
// 即使对应功能还没实现。内部用「不可变快照 + 订阅」：读配置的代码拿 Snapshot 只读使用，
// 重新加载时发布新快照并通知订阅者。
package config

//go:generate go run ../../tools/genconfig -in ../../testdata/golden/config/defaults.ini -go defaults_gen.go -doc ../../docs/config-keys.md

import (
	"crypto/rand"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/events"
)

const (
	// KeySecret 是 HTTP API 密钥的配置键。
	KeySecret = "api.secret"
	// KeyTrafficHook 是 Go-ZLM 可选的通道累计流量回调地址。
	KeyTrafficHook = "hook.on_traffic_stats"
	// KeyTrafficInterval 是回调周期（秒），缺省时使用 30 秒。
	KeyTrafficInterval = "hook.traffic_interval"
	// KeyMediaServerID 是服务器 ID 的配置键，官方版每次启动都随机生成 16 位。
	KeyMediaServerID = "general.mediaServerId"
	// DefaultSecret 是官方版内置的默认 api.secret；启动时发现还是它（或空串）就会被随机值替换。
	DefaultSecret = "035c73f7-bb6b-4889-a715-d9eb2d1925cc"

	// mediaServerIDLen 是随机 mediaServerId 的长度。
	mediaServerIDLen = 16
	// secretLen 是自动改写 api.secret 时随机串的长度。
	secretLen = 32
	// randAlphabet 是随机串用的字符表，和官方版 makeRandStr 的一致。
	randAlphabet = "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"
	// iniFileMode 是写出配置文件用的权限；和官方版一样交给 umask 裁剪。
	iniFileMode = 0o666
)

// entry 是一个配置键和它的默认值。defaultEntries 由 tools/genconfig 生成。
type entry struct {
	key   string
	value string
}

// Snapshot 是某一时刻全部配置的只读副本，创建后不再修改，可以被任意多个 goroutine 同时读取。
type Snapshot struct {
	values map[string]string
}

// Get 返回配置值（字符串），键不存在时返回空串。
func (s *Snapshot) Get(key string) string { return s.values[key] }

// Has 判断键是否存在。
func (s *Snapshot) Has(key string) bool {
	_, ok := s.values[key]
	return ok
}

// Bool 把配置值按官方版规则转成布尔。
func (s *Snapshot) Bool(key string) bool { return Bool(s.values[key]) }

// Int 把配置值按官方版规则转成 int。
func (s *Snapshot) Int(key string) int { return Int(s.values[key]) }

// Int64 把配置值按官方版规则转成 int64。
func (s *Snapshot) Int64(key string) int64 { return Int64(s.values[key]) }

// Uint8 把配置值按官方版规则转成 uint8。
func (s *Snapshot) Uint8(key string) uint8 { return Uint8(s.values[key]) }

// Uint16 把配置值按官方版规则转成 uint16。
func (s *Snapshot) Uint16(key string) uint16 { return Uint16(s.values[key]) }

// Uint32 把配置值按官方版规则转成 uint32。
func (s *Snapshot) Uint32(key string) uint32 { return Uint32(s.values[key]) }

// Uint64 把配置值按官方版规则转成 uint64。
func (s *Snapshot) Uint64(key string) uint64 { return Uint64(s.values[key]) }

// Float64 把配置值按官方版规则转成 float64。
func (s *Snapshot) Float64(key string) float64 { return Float64(s.values[key]) }

// Duration 把配置值读成整数后乘以 unit，比如 Duration("general.maxStreamWaitMS", time.Millisecond)。
func (s *Snapshot) Duration(key string, unit time.Duration) time.Duration {
	return time.Duration(Int64(s.values[key])) * unit
}

// All 返回全部配置的副本，供 getServerConfig 这类需要遍历的场景使用；修改它不影响快照。
func (s *Snapshot) All() map[string]string { return maps.Clone(s.values) }

// Config 是进程内唯一的配置中心：持有当前 ini 状态，发布快照，通知订阅者。
// 零值不可用，必须用 New 创建（进程级共享对象在 main 里创建后通过参数传入）。
type Config struct {
	loadMu sync.Mutex // 串行化 Load、EnsureSecret，让「改状态、发快照、通知」成为一个整体
	ref    *iniDoc    // 当前 ini 状态，只在持有 loadMu 时读写
	snap   atomic.Pointer[Snapshot]
	reload events.Bus[reloadEvent] // 重新加载完成事件，订阅者通过 OnReload 登记
}

// reloadEvent 是「配置重新加载完成」事件，携带加载前后的快照。
type reloadEvent struct {
	old, cur *Snapshot
}

// New 创建配置中心，载入官方版全部 184 个键，再应用 Go-ZLM 已确认的调优默认值。
// general.mediaServerId 每次随机生成 16 位，和官方版启动时的行为一致。
func New() *Config {
	c := newConfig(defaultEntries)
	// 官方默认 2048；Go-ZLM 的资源压测选择 512，文件/API 显式值仍可覆盖。
	c.ref.values["rtc.maxRtpCacheSize"] = "512"
	c.ref.values[KeyMediaServerID] = randString(mediaServerIDLen)
	c.publish()
	return c
}

// newConfig 用给定的键和默认值创建配置中心；New 用全部官方默认值，测试可以传入自己的小集合。
func newConfig(entries []entry) *Config {
	c := &Config{ref: newINIDoc()}
	for _, e := range entries {
		c.ref.values[e.key] = e.value
	}
	c.publish()
	return c
}

// randString 用密码学随机数生成 n 位只含数字和字母的字符串。
// 用拒绝采样避免取模偏差；api.secret 要用它，所以不能用普通伪随机数。
func randString(n int) string {
	const limit = 256 - 256%len(randAlphabet)
	out := make([]byte, 0, n)
	buf := make([]byte, n)
	for len(out) < n {
		// 系统随机数源失败属于运行环境损坏，没有合理的降级方式，直接终止比使用可预测的密钥安全。
		if _, err := rand.Read(buf); err != nil {
			panic(fmt.Sprintf("config: 读取系统随机数失败: %v", err))
		}
		for _, b := range buf {
			if int(b) < limit && len(out) < n {
				out = append(out, randAlphabet[int(b)%len(randAlphabet)])
			}
		}
	}
	return string(out)
}

// Snapshot 返回当前配置快照，无锁、可在任意 goroutine 里随时调用。
func (c *Config) Snapshot() *Snapshot { return c.snap.Load() }

// publish 把当前 ini 状态复制成新快照并发布，返回旧快照。调用方必须持有 loadMu（New 里除外）。
func (c *Config) publish() *Snapshot {
	return c.snap.Swap(&Snapshot{values: maps.Clone(c.ref.values)})
}

// OnReload 订阅「配置重新加载完成」事件：每次 Load 成功读到文件后，按订阅顺序同步调用 fn，
// 参数是加载前后的快照。返回的函数用来取消订阅，重复取消无副作用。
// fn 里不要再调用 Load 或 EnsureSecret，否则会死锁。
func (c *Config) OnReload(fn func(old, cur *Snapshot)) (cancel func()) {
	if fn == nil {
		return func() {}
	}
	return c.reload.Subscribe(func(e reloadEvent) { fn(e.old, e.cur) })
}

// Load 读取配置文件并合并到当前配置，行为和官方版 loadIniConfig 一致：
//   - 文件读不出来、或内容无效（含字节 0xFF）：把当前配置（默认值）写到 path，返回 false；
//     写文件失败时 err 非空，但返回值 false 不变；
//   - 读成功：文件里的键覆盖当前值，文件里有而默认值里没有的键记一条警告并照样保留，
//     注释与书写顺序以文件为准，发布新快照并通知订阅者，返回 true。
func (c *Config) Load(path string) (loaded bool, err error) {
	c.loadMu.Lock()
	defer c.loadMu.Unlock()
	doc, err := readINI(path)
	if err != nil {
		slog.Info("配置文件不可用，写出默认配置", "path", path)
		return false, c.dumpLocked(path)
	}
	for _, key := range c.ref.mergeFrom(doc) {
		if !optionalTrafficKey(key) {
			slog.Warn("unknow config", "key", key)
		}
	}
	old := c.publish()
	c.reload.Emit(reloadEvent{old: old, cur: c.snap.Load()})
	return true, nil
}

// readINI 读取并解析一个 ini 文件；读不出来或内容无效都返回错误。
func readINI(path string) (*iniDoc, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parseINI(string(data))
}

// Dump 返回当前配置导出的 ini 文本。
func (c *Config) Dump() string {
	c.loadMu.Lock()
	defer c.loadMu.Unlock()
	return c.ref.dump()
}

// DumpFile 把当前配置导出到文件，覆盖已有内容。
func (c *Config) DumpFile(path string) error {
	c.loadMu.Lock()
	defer c.loadMu.Unlock()
	return c.dumpLocked(path)
}

// dumpLocked 是 DumpFile 的实现，调用方必须已持有 loadMu。
func (c *Config) dumpLocked(path string) error {
	if err := os.WriteFile(path, []byte(c.ref.dump()), iniFileMode); err != nil {
		return fmt.Errorf("写出配置文件失败: %w", err)
	}
	return nil
}

// EnsureSecret 保证 api.secret 不是默认值或空串：官方版禁止用默认密钥启动，
// 发现这种情况就换成 32 位随机串并立即写回 path。返回 true 表示发生了改写。
// 改写不触发 OnReload（官方版也不广播），但会发布新快照。
func (c *Config) EnsureSecret(path string) (changed bool, err error) {
	c.loadMu.Lock()
	defer c.loadMu.Unlock()
	if s := c.ref.values[KeySecret]; s != DefaultSecret && s != "" {
		return false, nil
	}
	c.ref.values[KeySecret] = randString(secretLen)
	c.publish()
	slog.Warn("api.secret 无效，已改写为随机值", "path", path)
	return true, c.dumpLocked(path)
}
