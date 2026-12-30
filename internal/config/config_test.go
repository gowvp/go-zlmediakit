package config

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/tools/probes/golden"
)

// defaultsRaw 读取官方版默认配置金样（api.secret、general.mediaServerId 已被替换成固定占位）。
func defaultsRaw(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(golden.Root(), "testdata", "golden", "config", "defaults.ini"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestDefaults_Golden 默认值 184 个键逐项对照官方版：只允许随机 mediaServerId
// 和用户确认的 WebRTC 发送重传缓存 512 包两处差异。
func TestDefaults_Golden(t *testing.T) {
	if len(defaultEntries) != 184 {
		t.Fatalf("默认键数量 %d，应为 184", len(defaultEntries))
	}
	cfg := New()
	got := cfg.Dump()
	id := cfg.Snapshot().Get(KeyMediaServerID)
	if len(id) != mediaServerIDLen || strings.Trim(id, randAlphabet) != "" {
		t.Fatalf("mediaServerId %q 不是 16 位字母数字", id)
	}
	got = strings.Replace(got, "mediaServerId="+id, "mediaServerId=", 1)
	want := defaultsRaw(t)
	if !strings.Contains(want, "maxRtpCacheSize=2048") {
		t.Fatal("官方金样的重传缓存默认值不是 2048")
	}
	want = strings.Replace(want, "maxRtpCacheSize=2048", "maxRtpCacheSize=512", 1)
	if got != want {
		t.Fatalf("默认配置导出与官方版不一致\n got: %q\nwant: %q", got[:min(len(got), 300)], want[:min(len(want), 300)])
	}
}

// TestWebRTCCacheSizeDefault 验证所有新配置入口使用 512。
func TestWebRTCCacheSizeDefault(t *testing.T) {
	const key = "rtc.maxRtpCacheSize"
	for _, tc := range []struct {
		name string
		path string
		want string
	}{
		{"首次启动", filepath.Join(t.TempDir(), "config.ini"), "512"},
		{"出厂模板", filepath.Join(golden.Root(), "conf", "config.ini"), "512"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := New()
			if got := cfg.Snapshot().Get(key); got != "512" {
				t.Errorf("内置默认值 = %s，期望 512", got)
			}
			if _, err := cfg.Load(tc.path); err != nil {
				t.Fatal(err)
			}
			if got := cfg.Snapshot().Get(key); got != tc.want {
				t.Errorf("读取配置后 = %s，期望 %s", got, tc.want)
			}
			raw, err := os.ReadFile(tc.path)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(raw), "maxRtpCacheSize=512") {
				t.Error("配置文件未保留 512")
			}
			if got := cfg.Snapshot().Get("rtc.maxRtpCacheMS"); got != "5000" {
				t.Errorf("时间窗口 = %s，期望 5000", got)
			}
		})
	}
}

// TestWebRTCCacheSizeOverride 确认新默认值不改变用户显式配置。
func TestWebRTCCacheSizeOverride(t *testing.T) {
	const key = "rtc.maxRtpCacheSize"
	for _, value := range []string{"0", "128", "1000", "2048"} {
		t.Run("用户显式配置"+value, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.ini")
			if err := os.WriteFile(path, []byte("[rtc]\nmaxRtpCacheSize="+value+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg := New()
			if _, err := cfg.Load(path); err != nil {
				t.Fatal(err)
			}
			if got := cfg.Snapshot().Get(key); got != value {
				t.Fatalf("用户配置 = %s，期望 %s", got, value)
			}
		})
	}
}

// TestDefaults_NoDuplicateAndSorted 登记的键不重复，并按字节序排列（生成器的约定）。
func TestDefaults_NoDuplicateAndSorted(t *testing.T) {
	for i := 1; i < len(defaultEntries); i++ {
		if defaultEntries[i-1].key >= defaultEntries[i].key {
			t.Fatalf("键 %q 与 %q 顺序或重复有问题", defaultEntries[i-1].key, defaultEntries[i].key)
		}
	}
}

// TestLoad_MissingFileWritesDefaults 文件不存在：把默认配置写到这个路径，返回 false，快照不变。
func TestLoad_MissingFileWritesDefaults(t *testing.T) {
	cfg := New()
	path := filepath.Join(t.TempDir(), "config.ini")
	before := cfg.Snapshot()
	loaded, err := cfg.Load(path)
	if err != nil || loaded {
		t.Fatalf("Load = %v, %v", loaded, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != cfg.Dump() {
		t.Fatal("写出的文件应等于当前配置的导出")
	}
	if cfg.Snapshot() != before {
		t.Fatal("加载失败不应发布新快照")
	}
}

// TestLoad_Unreadable 路径不可写（目录不存在）时 Load 返回 false 并带上写文件的错误。
func TestLoad_Unreadable(t *testing.T) {
	cfg := New()
	loaded, err := cfg.Load(filepath.Join(t.TempDir(), "no", "such", "dir", "c.ini"))
	if loaded || err == nil {
		t.Fatalf("Load = %v, %v，应为 false 且有错误", loaded, err)
	}
}

// TestLoad_ParseError 文件含字节 0xFF（解析异常）：按「文件无效」处理，用默认配置覆盖它。
func TestLoad_ParseError(t *testing.T) {
	cfg := New()
	path := filepath.Join(t.TempDir(), "c.ini")
	if err := os.WriteFile(path, []byte("[a]\nx=1\xff\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	loaded, err := cfg.Load(path)
	if err != nil || loaded {
		t.Fatalf("Load = %v, %v", loaded, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "\xff") || !strings.Contains(string(data), "[api]") {
		t.Fatalf("文件应被默认配置覆盖: %q", data)
	}
}

// TestLoad_MergeAndTyped 正常合并：文件里的值覆盖默认值，未知键保留，类型化读取按官方版规则。
func TestLoad_MergeAndTyped(t *testing.T) {
	cfg := New()
	path := filepath.Join(t.TempDir(), "c.ini")
	text := "[http]\nport=8080\n[general]\nflowThreshold = 12abc\n[my]\nnew=yes\n"
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	loaded, err := cfg.Load(path)
	if err != nil || !loaded {
		t.Fatalf("Load = %v, %v", loaded, err)
	}
	s := cfg.Snapshot()
	if s.Uint16("http.port") != 8080 || s.Int("general.flowThreshold") != 12 {
		t.Fatalf("类型化读取不对: %d %d", s.Uint16("http.port"), s.Int("general.flowThreshold"))
	}
	if !s.Has("my.new") || s.Get("my.new") != "yes" || s.Bool("my.new") {
		t.Fatal("未知键应保留，且 yes 按官方版规则是 false")
	}
	if s.Get("http.sslport") != "443" {
		t.Fatal("文件里没写的键应保留默认值")
	}
	if _, ok := s.All()["my.new"]; !ok {
		t.Fatal("All 应包含全部键")
	}
}

// TestLoad_Twice 重复加载同一个文件：结果与加载一次相同（幂等）。
func TestLoad_Twice(t *testing.T) {
	cfg := New()
	path := filepath.Join(t.TempDir(), "c.ini")
	if err := os.WriteFile(path, []byte("# c\n[http]\nport=81\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if loaded, err := cfg.Load(path); err != nil || !loaded {
			t.Fatalf("Load = %v, %v", loaded, err)
		}
	}
	first := cfg.Dump()
	loaded, err := cfg.Load(path)
	if err != nil || !loaded || cfg.Dump() != first {
		t.Fatal("第三次加载结果变化")
	}
}

// TestLoad_Reload 状态变化：先加载一个文件，再换内容重新加载，快照随之更新，旧快照不受影响。
func TestLoad_Reload(t *testing.T) {
	cfg := New()
	path := filepath.Join(t.TempDir(), "c.ini")
	write := func(v string) {
		if err := os.WriteFile(path, []byte("[http]\nport="+v+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("81")
	if _, err := cfg.Load(path); err != nil {
		t.Fatal(err)
	}
	old := cfg.Snapshot()
	write("82")
	if _, err := cfg.Load(path); err != nil {
		t.Fatal(err)
	}
	if old.Get("http.port") != "81" || cfg.Snapshot().Get("http.port") != "82" {
		t.Fatal("旧快照必须保持不变，新快照要反映新文件")
	}
}

// TestLoad_Truncated 半截文件（节头没写完、键值写到一半）也能解析，不丢进程、不报异常。
func TestLoad_Truncated(t *testing.T) {
	cfg := New()
	path := filepath.Join(t.TempDir(), "c.ini")
	if err := os.WriteFile(path, []byte("[http\nport=8"), 0o644); err != nil {
		t.Fatal(err)
	}
	loaded, err := cfg.Load(path)
	if err != nil || !loaded {
		t.Fatalf("Load = %v, %v", loaded, err)
	}
	if got := cfg.Snapshot().Get(".port"); got != "8" {
		t.Fatalf("半截文件解析结果 %q", got)
	}
}

// TestOnReload 订阅者按订阅顺序收到「旧快照、新快照」，取消订阅后不再收到，重复取消无副作用。
func TestOnReload(t *testing.T) {
	cfg := New()
	path := filepath.Join(t.TempDir(), "c.ini")
	if err := os.WriteFile(path, []byte("[http]\nport=90\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var calls []string
	var oldPort, newPort string
	cancelA := cfg.OnReload(func(old, cur *Snapshot) {
		calls = append(calls, "a")
		oldPort, newPort = old.Get("http.port"), cur.Get("http.port")
	})
	cancelB := cfg.OnReload(func(_, _ *Snapshot) { calls = append(calls, "b") })
	if _, err := cfg.Load(path); err != nil {
		t.Fatal(err)
	}
	if strings.Join(calls, "") != "ab" || oldPort != "80" || newPort != "90" {
		t.Fatalf("calls=%v old=%q new=%q", calls, oldPort, newPort)
	}
	cancelA()
	cancelA()
	calls = nil
	if _, err := cfg.Load(path); err != nil {
		t.Fatal(err)
	}
	if strings.Join(calls, "") != "b" {
		t.Fatalf("取消后 calls=%v", calls)
	}
	cancelB()
	// 加载失败（文件缺失）不发事件。
	calls = nil
	if _, err := cfg.Load(filepath.Join(t.TempDir(), "none.ini")); err != nil || len(calls) != 0 {
		t.Fatalf("加载失败不应通知: %v %v", err, calls)
	}
}

// startReaders 启动 n 个 goroutine 不停读取快照和导出文本，直到 stop 被关闭；
// 读到的 http.port 只能是默认值 80 或文件里的 91，导出文本不能为空。
func startReaders(t *testing.T, cfg *Config, n int, stop <-chan struct{}) *sync.WaitGroup {
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				if p := cfg.Snapshot().Uint16("http.port"); p != 80 && p != 91 {
					t.Errorf("读到异常端口 %d", p)
				}
				if cfg.Dump() == "" {
					t.Error("导出为空")
				}
			}
		})
	}
	return &wg
}

// TestSnapshot_Race 并发：多个 goroutine 一边读快照一边重新加载，-race 下不能报数据竞争，订阅回调次数要对得上。
func TestSnapshot_Race(t *testing.T) {
	cfg := New()
	path := filepath.Join(t.TempDir(), "c.ini")
	if err := os.WriteFile(path, []byte("[http]\nport=91\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var notified atomic.Int32
	cfg.OnReload(func(_, _ *Snapshot) { notified.Add(1) })
	const readers, loads = 8, 20
	stop := make(chan struct{})
	wg := startReaders(t, cfg, readers, stop)
	var loaders sync.WaitGroup
	for range 4 {
		loaders.Go(func() {
			for range loads / 4 {
				if _, err := cfg.Load(path); err != nil {
					t.Error(err)
				}
			}
		})
	}
	loaders.Wait()
	close(stop)
	wg.Wait()
	if notified.Load() != loads {
		t.Fatalf("通知次数 %d，应为 %d", notified.Load(), loads)
	}
}

// TestSnapshot_Typed 类型化读取：键不存在得到零值，Duration 按单位换算。
func TestSnapshot_Typed(t *testing.T) {
	cfg := newConfig([]entry{{"t.a", "5"}, {"t.f", "1.5"}, {"t.n", "-1"}})
	s := cfg.Snapshot()
	if s.Int64("t.a") != 5 || s.Uint8("t.n") != 255 || s.Uint32("t.n") != 1<<32-1 || s.Uint64("t.a") != 5 {
		t.Fatal("整数转换不对")
	}
	if s.Float64("t.f") != 1.5 || s.Int("none") != 0 || s.Has("none") || s.Get("none") != "" {
		t.Fatal("浮点或缺失键不对")
	}
	if got := s.Duration("t.a", time.Millisecond); got != 5*time.Millisecond {
		t.Fatalf("Duration = %v", got)
	}
}

// TestEnsureSecret 默认密钥被改写成 32 位随机串并立即写回文件，不触发 OnReload，之后再调用不再改写。
func TestEnsureSecret(t *testing.T) {
	cfg := New()
	path := filepath.Join(t.TempDir(), "c.ini")
	fired := false
	cfg.OnReload(func(_, _ *Snapshot) { fired = true })
	changed, err := cfg.EnsureSecret(path)
	if err != nil || !changed {
		t.Fatalf("EnsureSecret = %v, %v", changed, err)
	}
	secret := cfg.Snapshot().Get(KeySecret)
	if len(secret) != secretLen || strings.Trim(secret, randAlphabet) != "" || secret == DefaultSecret {
		t.Fatalf("随机密钥不合格: %q", secret)
	}
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), "secret="+secret+"\r\n") {
		t.Fatalf("文件里应写入新密钥: %v %q", err, data)
	}
	if fired {
		t.Fatal("改写密钥不应触发 OnReload")
	}
	if changed, err := cfg.EnsureSecret(path); err != nil || changed {
		t.Fatalf("第二次调用应无改动: %v %v", changed, err)
	}
	if cfg.Snapshot().Get(KeySecret) != secret {
		t.Fatal("第二次调用不应换密钥")
	}
}

// TestEnsureSecret_Custom 自定义密钥原样保留，不写文件；空串当成无效，要改写。
func TestEnsureSecret_Custom(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.ini")
	cfg := newConfig([]entry{{KeySecret, "mine"}})
	if changed, err := cfg.EnsureSecret(path); err != nil || changed {
		t.Fatalf("自定义密钥不应改写: %v %v", changed, err)
	}
	if _, err := os.Stat(path); err == nil {
		t.Fatal("不改写时不应写文件")
	}
	empty := newConfig([]entry{{KeySecret, ""}})
	if changed, err := empty.EnsureSecret(path); err != nil || !changed {
		t.Fatalf("空密钥应被改写: %v %v", changed, err)
	}
}

// TestEnsureSecret_WriteFails 密钥改写后写文件失败：内存里已换新密钥，错误返回给调用方。
func TestEnsureSecret_WriteFails(t *testing.T) {
	cfg := New()
	changed, err := cfg.EnsureSecret(filepath.Join(t.TempDir(), "no", "dir", "c.ini"))
	if !changed || err == nil {
		t.Fatalf("EnsureSecret = %v, %v", changed, err)
	}
}

// TestEnsureSecret_Persist 重启之后：把写回的文件再加载，密钥保持不变且不会再被改写。
func TestEnsureSecret_Persist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.ini")
	first := New()
	if _, err := first.EnsureSecret(path); err != nil {
		t.Fatal(err)
	}
	second := New()
	if loaded, err := second.Load(path); err != nil || !loaded {
		t.Fatalf("Load = %v, %v", loaded, err)
	}
	if changed, err := second.EnsureSecret(path); err != nil || changed {
		t.Fatalf("重启后不应再改写: %v %v", changed, err)
	}
	if second.Snapshot().Get(KeySecret) != first.Snapshot().Get(KeySecret) {
		t.Fatal("重启后密钥应与写回的一致")
	}
}

// TestRandString 随机串长度对、字符集对、两次结果不同（碰撞概率可忽略）。
func TestRandString(t *testing.T) {
	a, b := randString(32), randString(32)
	if len(a) != 32 || a == b || strings.Trim(a, randAlphabet) != "" {
		t.Fatalf("randString 结果不合格: %q %q", a, b)
	}
	if randString(0) != "" {
		t.Fatal("长度 0 应返回空串")
	}
}

// TestOnReload_Nil 订阅 nil 回调被忽略，返回的取消函数可安全调用。
func TestOnReload_Nil(t *testing.T) {
	cfg := New()
	cancel := cfg.OnReload(nil)
	cancel()
	path := filepath.Join(t.TempDir(), "c.ini")
	if err := os.WriteFile(path, []byte("[http]\nport=90\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if loaded, err := cfg.Load(path); err != nil || !loaded {
		t.Fatalf("Load = %v, %v", loaded, err)
	}
}

// TestConfig_RtpSectionDefaults 验证 CFG-013 中 [rtp] 章节 5 个配置项的默认值。
func TestConfig_RtpSectionDefaults(t *testing.T) {
	cfg := New()
	snap := cfg.Snapshot()

	if snap.Int("rtp.audioMtuSize") != 600 {
		t.Fatalf("rtp.audioMtuSize 默认值期望 600，实际为 %d", snap.Int("rtp.audioMtuSize"))
	}
	if snap.Int("rtp.videoMtuSize") != 1400 {
		t.Fatalf("rtp.videoMtuSize 默认值期望 1400，实际为 %d", snap.Int("rtp.videoMtuSize"))
	}
	if snap.Int("rtp.rtpMaxSize") != 10 {
		t.Fatalf("rtp.rtpMaxSize 默认值期望 10，实际为 %d", snap.Int("rtp.rtpMaxSize"))
	}
	if snap.Int("rtp.lowLatency") != 0 {
		t.Fatalf("rtp.lowLatency 默认值期望 0，实际为 %d", snap.Int("rtp.lowLatency"))
	}
	if snap.Int("rtp.h264_stap_a") != 1 {
		t.Fatalf("rtp.h264_stap_a 默认值期望 1，实际为 %d", snap.Int("rtp.h264_stap_a"))
	}
}

// TestConfig_RtpSectionLoad 验证 CFG-013 中 [rtp] 章节 INI 文件的自定义加载与生效行为。
func TestConfig_RtpSectionLoad(t *testing.T) {
	cfg := New()
	iniContent := `
[rtp]
audioMtuSize=800
videoMtuSize=1200
rtpMaxSize=20
lowLatency=1
h264_stap_a=0
`
	p := filepath.Join(t.TempDir(), "rtp.ini")
	if err := os.WriteFile(p, []byte(iniContent), 0o644); err != nil {
		t.Fatal(err)
	}
	if ok, err := cfg.Load(p); err != nil || !ok {
		t.Fatalf("Load rtp.ini 失败: %v, %v", ok, err)
	}

	snap := cfg.Snapshot()
	if snap.Int("rtp.audioMtuSize") != 800 {
		t.Errorf("加载后 rtp.audioMtuSize 期望 800，实际 %d", snap.Int("rtp.audioMtuSize"))
	}
	if snap.Int("rtp.videoMtuSize") != 1200 {
		t.Errorf("加载后 rtp.videoMtuSize 期望 1200，实际 %d", snap.Int("rtp.videoMtuSize"))
	}
	if snap.Int("rtp.rtpMaxSize") != 20 {
		t.Errorf("加载后 rtp.rtpMaxSize 期望 20，实际 %d", snap.Int("rtp.rtpMaxSize"))
	}
	if snap.Int("rtp.lowLatency") != 1 {
		t.Errorf("加载后 rtp.lowLatency 期望 1，实际 %d", snap.Int("rtp.lowLatency"))
	}
	if snap.Int("rtp.h264_stap_a") != 0 {
		t.Errorf("加载后 rtp.h264_stap_a 期望 0，实际 %d", snap.Int("rtp.h264_stap_a"))
	}
}
