// Package httpcookie 实现服务端 Cookie 管理：按「名字 + 值」登记、查询、过期和删除。
//
// 对外效果和官方版 HttpCookieManager 一致：Cookie 值是 32 位小写十六进制随机串，
// Set-Cookie 头写成 `名字=值;expires=<GMT 时间>;path=<路径>`（分号后没有空格，时间格式
// 和 HTTP 响应的 Date 头一样是月份在日前面），请求里的 Cookie 头按「名字=」子串查找、取到分号为止。
// API 登录（login、logout、check_secret）和后面的文件访问鉴权共用它。
package httpcookie

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"slices"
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

// maxClientPerUID 是同一个用户标识下同时有效的 Cookie 个数：登记新 Cookie 时，该用户标识下已有的最老 Cookie 会被删掉。
// 官方版 addCookie 的 max_client 默认就是 1，所有调用方都用默认值。
const maxClientPerUID = 1

// Cookie 是一个已登记的 Cookie。名字、值、用户标识和附加数据创建后不再改变；
// 有效期按「距最近一次刷新的时间」算，Touch 刷新，Expire 把有效期归零。
type Cookie struct {
	name   string
	value  string
	uid    string
	attach any
	now    func() time.Time

	mu      sync.Mutex
	ttl     time.Duration
	touched time.Time
}

// Name 返回 Cookie 名。
func (c *Cookie) Name() string { return c.name }

// Value 返回 Cookie 的随机值。
func (c *Cookie) Value() string { return c.value }

// UID 返回登记时给的用户标识；没给时等于 Cookie 值。
func (c *Cookie) UID() string { return c.uid }

// Attach 返回登记时带的附加数据（比如文件访问鉴权的结果），没带时为 nil。
func (c *Cookie) Attach() any { return c.attach }

// Touch 刷新有效期，让它从现在起重新计时。
func (c *Cookie) Touch() {
	c.mu.Lock()
	c.touched = c.now()
	c.mu.Unlock()
}

// Header 返回写进 Set-Cookie 头的文字：名字=值;expires=过期时间;path=路径。
// 过期时间每次都按「当前时间加有效期」现算，和官方版一致，不是登记时刻加有效期。
func (c *Cookie) Header(path string) string {
	c.mu.Lock()
	exp := c.now().Add(c.ttl)
	c.mu.Unlock()
	return fmt.Sprintf("%s=%s;expires=%s;path=%s", c.name, c.value, exp.UTC().Format(expireLayout), path)
}

// expired 判断在 now 这一刻 Cookie 是否已过期；官方版是距上次刷新的时间严格大于有效期才算过期。
func (c *Cookie) expired(now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return now.Sub(c.touched) > c.ttl
}

// Releaser 是附加数据可以实现的接口：Cookie 因过期、被删除或被同一用户的新 Cookie 顶替而离开管理器后，
// 管理器恰好调用它的 Release 一次（HLS 播放会话靠它结束统计、减少观看人数）。
// Release 在管理器的锁外调用，里面可以放心再用管理器。
type Releaser interface{ Release() }

// Manager 管理全部 Cookie，可以被多个 goroutine 同时使用。
type Manager struct {
	now func() time.Time

	mu        sync.Mutex
	cookies   map[string]map[string]*Cookie   // 名字 -> 值 -> Cookie
	byUID     map[string]map[string][]*Cookie // 名字 -> 用户标识 -> Cookie（按登记先后）
	lastSweep time.Time
	released  []Releaser // 已经离开管理器、等锁释放后调用 Release 的附加数据
}

// New 创建管理器；now 为 nil 时用系统时钟，测试里传入假时钟控制过期。
func New(now func() time.Time) *Manager {
	if now == nil {
		now = time.Now
	}
	return &Manager{now: now, cookies: map[string]map[string]*Cookie{}, byUID: map[string]map[string][]*Cookie{}}
}

// Add 登记一个匿名 Cookie（用户标识就是它自己的值），有效期 ttl。
func (m *Manager) Add(name string, ttl time.Duration) *Cookie {
	return m.AddFor(name, "", ttl, nil)
}

// AddFor 登记一个 Cookie，有效期 ttl，随机值若和已有的重复就重新生成。
// uid 为空时用 Cookie 值当用户标识；同一用户标识下已有 maxClientPerUID 个 Cookie 时先删掉最老的。
// attach 是调用方要跟着 Cookie 保存的数据，之后用 Attach 取回。
func (m *Manager) AddFor(name, uid string, ttl time.Duration, attach any) *Cookie {
	m.mu.Lock()
	c := m.addLocked(name, uid, ttl, attach)
	rel := m.takeReleasedLocked()
	m.mu.Unlock()
	releaseAll(rel)
	return c
}

// addLocked 是 AddFor 的实现；调用方必须持有 mu。
func (m *Manager) addLocked(name, uid string, ttl time.Duration, attach any) *Cookie {
	now := m.now()
	m.sweepLocked(now)
	byValue := m.cookies[name]
	if byValue == nil {
		byValue = map[string]*Cookie{}
		m.cookies[name] = byValue
	}
	value := randomValue()
	for byValue[value] != nil {
		value = randomValue()
	}
	if uid == "" {
		uid = value
	}
	if olds := m.byUID[name][uid]; len(olds) >= maxClientPerUID {
		m.deleteLocked(olds[0])
	}
	c := &Cookie{name: name, value: value, uid: uid, attach: attach, now: m.now, ttl: ttl, touched: now}
	byValue[value] = c
	if m.byUID[name] == nil {
		m.byUID[name] = map[string][]*Cookie{}
	}
	m.byUID[name][uid] = append(m.byUID[name][uid], c)
	return c
}

// Get 按名字和值查询；不存在或已过期返回 nil，过期的顺手删掉。
func (m *Manager) Get(name, value string) *Cookie {
	m.mu.Lock()
	c := m.getLocked(name, value)
	rel := m.takeReleasedLocked()
	m.mu.Unlock()
	releaseAll(rel)
	return c
}

// getLocked 是 Get 的实现；调用方必须持有 mu。
func (m *Manager) getLocked(name, value string) *Cookie {
	c := m.cookies[name][value]
	if c == nil {
		return nil
	}
	if c.expired(m.now()) {
		m.deleteLocked(c)
		return nil
	}
	return c
}

// GetByUID 按用户标识找该名字下最老的那个 Cookie；用户标识为空、没有或已过期返回 nil。
func (m *Manager) GetByUID(name, uid string) *Cookie {
	if name == "" || uid == "" {
		return nil
	}
	m.mu.Lock()
	var c *Cookie
	if olds := m.byUID[name][uid]; len(olds) > 0 {
		c = m.getLocked(name, olds[0].value)
	}
	rel := m.takeReleasedLocked()
	m.mu.Unlock()
	releaseAll(rel)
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
	c.ttl = 0
	c.touched = m.now()
	c.mu.Unlock()
	m.Delete(c)
}

// Delete 删除一个 Cookie；传 nil 或已删除的 Cookie 什么也不做。
func (m *Manager) Delete(c *Cookie) {
	if c == nil {
		return
	}
	m.mu.Lock()
	m.deleteLocked(c)
	rel := m.takeReleasedLocked()
	m.mu.Unlock()
	releaseAll(rel)
}

// deleteLocked 把 Cookie 从值索引和用户标识索引里都去掉；调用方必须持有 mu。
func (m *Manager) deleteLocked(c *Cookie) {
	if m.cookies[c.name][c.value] != c {
		return
	}
	delete(m.cookies[c.name], c.value)
	if r, ok := c.attach.(Releaser); ok {
		m.released = append(m.released, r)
	}
	olds := slices.DeleteFunc(m.byUID[c.name][c.uid], func(o *Cookie) bool { return o == c })
	if len(olds) == 0 {
		delete(m.byUID[c.name], c.uid)
		return
	}
	m.byUID[c.name][c.uid] = olds
}

// takeReleasedLocked 取走待释放的附加数据，调用方必须持有 mu，并在解锁后用 releaseAll 释放它们。
func (m *Manager) takeReleasedLocked() []Releaser {
	r := m.released
	m.released = nil
	return r
}

// releaseAll 依次调用附加数据的 Release。
func releaseAll(rs []Releaser) {
	for _, r := range rs {
		r.Release()
	}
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
	m.sweepNowLocked(now)
}

// sweepNowLocked 不看间隔，立即删除全部过期 Cookie；调用方必须持有 mu。
func (m *Manager) sweepNowLocked(now time.Time) {
	m.lastSweep = now
	for name, byValue := range m.cookies {
		for _, c := range byValue {
			if c.expired(now) {
				m.deleteLocked(c)
			}
		}
		if len(byValue) == 0 {
			delete(m.cookies, name)
			delete(m.byUID, name)
		}
	}
}

// Sweep 立即清理全部过期 Cookie，并让它们的附加数据释放。没有新登记也要定时调用，
// 否则过期的 HLS 播放会话要等到下一次登记才会结束统计。
func (m *Manager) Sweep() {
	m.mu.Lock()
	m.sweepNowLocked(m.now())
	rel := m.takeReleasedLocked()
	m.mu.Unlock()
	releaseAll(rel)
}

// Run 每隔 interval 清理一次过期 Cookie，直到 ctx 结束；在单独的 goroutine 里调用。
func (m *Manager) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.Sweep()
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
