// Package httpcookie 实现服务端 Cookie 管理：按「名字 + 值」登记、查询、过期和删除。
//
// 对外效果和官方版 HttpCookieManager 一致：Cookie 值是 32 位小写十六进制随机串，
// Set-Cookie 头写成 `名字=值;expires=<GMT 时间>;path=<路径>`（分号后没有空格，时间格式
// 和 HTTP 响应的 Date 头一样是月份在日前面），请求里的 Cookie 头按「名字=」子串查找、取到分号为止。
// API 登录（login、logout、check_secret）和后面的文件访问鉴权共用它。
package httpcookie

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	// valueBytes 是随机串的字节数，十六进制后正好 32 个字符。
	valueBytes = 16

	// expireLayout 是 Set-Cookie 里 expires 的时间格式，和官方版 strftime 的 "%a, %b %d %Y %H:%M:%S GMT" 一致。
	expireLayout = "Mon, Jan 02 2006 15:04:05 GMT"

	// sweepInterval 是清理过期 Cookie 的最短间隔：只在登记新 Cookie 时顺带清理，
	// 这样没有后台协程，清理的总开销也不会随登记次数无限放大。
	sweepInterval = 10 * time.Second
)

// Cookie 是一个已登记的 Cookie。字段创建后不再改变，只有过期时间能被 SetExpired 提前。
type Cookie struct {
	name  string
	value string

	mu      sync.Mutex
	expires time.Time
}

// Name 返回 Cookie 名。
func (c *Cookie) Name() string { return c.name }

// Value 返回 Cookie 的随机值。
func (c *Cookie) Value() string { return c.value }

// Header 返回写进 Set-Cookie 头的文字：名字=值;expires=过期时间;path=路径。
func (c *Cookie) Header(path string) string {
	c.mu.Lock()
	exp := c.expires
	c.mu.Unlock()
	return fmt.Sprintf("%s=%s;expires=%s;path=%s", c.name, c.value, exp.UTC().Format(expireLayout), path)
}

// expired 判断在 now 这一刻 Cookie 是否已过期；官方版是存活时间严格大于有效期才算过期。
func (c *Cookie) expired(now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return now.After(c.expires)
}

// Manager 管理全部 Cookie，可以被多个 goroutine 同时使用。
type Manager struct {
	now func() time.Time

	mu        sync.Mutex
	cookies   map[string]map[string]*Cookie // 名字 -> 值 -> Cookie
	lastSweep time.Time
}

// New 创建管理器；now 为 nil 时用系统时钟，测试里传入假时钟控制过期。
func New(now func() time.Time) *Manager {
	if now == nil {
		now = time.Now
	}
	return &Manager{now: now, cookies: map[string]map[string]*Cookie{}}
}

// Add 登记一个新 Cookie，有效期 ttl。随机值若和已有的重复就重新生成，保证同名下值唯一。
func (m *Manager) Add(name string, ttl time.Duration) *Cookie {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	m.sweepLocked(now)
	byValue := m.cookies[name]
	if byValue == nil {
		byValue = map[string]*Cookie{}
		m.cookies[name] = byValue
	}
	for {
		value := randomValue()
		if _, dup := byValue[value]; dup {
			continue
		}
		c := &Cookie{name: name, value: value, expires: now.Add(ttl)}
		byValue[value] = c
		return c
	}
}

// Get 按名字和值查询；不存在或已过期返回 nil，过期的顺手删掉。
func (m *Manager) Get(name, value string) *Cookie {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.cookies[name][value]
	if c == nil {
		return nil
	}
	if c.expired(m.now()) {
		delete(m.cookies[name], value)
		return nil
	}
	return c
}

// FromHeader 从请求的 Cookie 头里找名字对应的 Cookie。查找规则照官方版：
// 在头里找第一处「名字=」，取它后面到第一个分号为止的文字；取到空串就改取到头末尾为止；仍为空或没登记过返回 nil。
func (m *Manager) FromHeader(name, header string) *Cookie {
	i := strings.Index(header, name+"=")
	if i < 0 {
		return nil
	}
	rest := header[i+len(name)+1:]
	value, _, _ := strings.Cut(rest, ";")
	if value == "" {
		value = rest
	}
	if value == "" {
		return nil
	}
	return m.Get(name, value)
}

// Expire 让 Cookie 立刻过期并删除：Header 里的过期时间变成当前时刻，用于告诉浏览器清掉它。传 nil 什么也不做。
func (m *Manager) Expire(c *Cookie) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.expires = m.now()
	c.mu.Unlock()
	m.Delete(c)
}

// Delete 删除一个 Cookie；传 nil 或已删除的 Cookie 什么也不做。
func (m *Manager) Delete(c *Cookie) {
	if c == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.cookies[c.name], c.value)
}

// Len 返回当前登记的 Cookie 总数（含还没被清理的过期项），供测试和排查使用。
func (m *Manager) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, byValue := range m.cookies {
		n += len(byValue)
	}
	return n
}

// sweepLocked 删除全部过期 Cookie，距上次清理不足 sweepInterval 时跳过；调用方必须持有 mu。
func (m *Manager) sweepLocked(now time.Time) {
	if now.Sub(m.lastSweep) < sweepInterval {
		return
	}
	m.lastSweep = now
	for name, byValue := range m.cookies {
		for value, c := range byValue {
			if c.expired(now) {
				delete(byValue, value)
			}
		}
		if len(byValue) == 0 {
			delete(m.cookies, name)
		}
	}
}

// randomValue 用密码学随机数生成 32 位小写十六进制串。
// 系统随机数源失败说明运行环境损坏，Cookie 值又被用作登录凭证，没有安全的降级方式，所以直接终止。
func randomValue() string {
	b := make([]byte, valueBytes)
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Sprintf("httpcookie: 读取系统随机数失败: %v", err))
	}
	return hex.EncodeToString(b)
}
