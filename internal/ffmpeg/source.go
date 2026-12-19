package ffmpeg

import (
	"cmp"
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"log/slog"
	"maps"
	"net"
	"slices"
	"strings"
	"sync"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/httpfile"
	"github.com/gowvp/go-zlmediakit/internal/media"
)

// md5Hex 按目的地址原文计算任务键，便于不同请求复用同一路拉流。
func md5Hex(s string) string {
	h := md5.Sum([]byte(s))
	return hex.EncodeToString(h[:])
}

// isLocalHost 只匹配官方版认可的本机名称和接口地址，其他地址按远端进程存活判定。
func isLocalHost(host string) bool {
	if host == "localhost" || host == "127.0.0.1" {
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		slog.Warn("获取本机接口地址失败", "err", err)
		return false
	}
	// 只扫描一次本机网络接口，耗时与接口地址数成正比。
	return slices.ContainsFunc(addresses, func(addr net.Addr) bool {
		network, ok := addr.(*net.IPNet)
		return ok && ip.Equal(network.IP)
	})
}

// FFmpegSource 从登记开始就能查询和删除，取消和完成通知只属于这一次添加。
type FFmpegSource struct {
	Key       string
	SrcURL    string
	DstURL    string
	TimeoutMs int
	EnableHLS bool
	EnableMP4 bool
	CmdKey    string
	FullCmd   string
	info      media.MediaInfo
	local     bool
	cancel    context.CancelFunc
	done      chan struct{}
}

// SourceManager 只用锁保护登记表和配置入口，等待外部进程时不能挡住重复添加和删除。
type SourceManager struct {
	mu      sync.RWMutex
	cfg     *config.Config
	reg     *media.Registry
	exeDir  string
	cmdTmpl string
	bin     string
	sources map[string]*FFmpegSource
	closed  bool
}

// SetBin 覆盖可执行程序路径，便于用受控子进程验证生命周期。
func (m *SourceManager) SetBin(bin string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.bin = bin
}

// SetTemplate 覆盖默认命令，便于独立验证模板展开和退出状态。
func (m *SourceManager) SetTemplate(tmpl string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cmdTmpl = tmpl
}

// NewSourceManager 创建独立的任务表。没有外部配置时也沿用项目自带的命令模板。
func NewSourceManager(cfg *config.Config) *SourceManager {
	if cfg == nil {
		cfg = config.New()
	}
	return &SourceManager{cfg: cfg, sources: make(map[string]*FFmpegSource)}
}

// BindRegistry 在 WebAPI 开始接收请求前接入共享注册表和程序目录，用于本机流判定和相对路径展开。
func (m *SourceManager) BindRegistry(reg *media.Registry, exeDir string) {
	m.reg = reg
	m.exeDir = exeDir
}

// resolveTemplate 在锁内读取覆盖值和同一版配置，指定键不存在时才回退到默认模板。
func (m *SourceManager) resolveTemplate(cmdKey string) (bin, tmpl string) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	snap := m.cfg.Snapshot()
	bin = cmp.Or(m.bin, snap.Get("ffmpeg.bin"))
	tmpl = cmp.Or(m.cmdTmpl, snap.Get("ffmpeg.cmd"))
	if cmdKey != "" && snap.Has(cmdKey) {
		tmpl = snap.Get(cmdKey)
	}
	return httpfile.AbsolutePath("", bin, m.exeDir), tmpl
}

// AddSource 先按目标登记唯一实例，再启动和等待，避免首个任务失败后其他调用重复创建进程。
// 允许超长：保留三个接口共用的既有拉流参数顺序，两个录制开关独立传入。
func (m *SourceManager) AddSource(srcURL, dstURL string, timeoutMs int, enableHLS, enableMP4 bool, cmdKey string) (string, error) {
	key := md5Hex(dstURL)
	bin, tmpl := m.resolveTemplate(cmdKey)
	s := &FFmpegSource{
		Key: key, SrcURL: srcURL, DstURL: dstURL, TimeoutMs: timeoutMs,
		EnableHLS: enableHLS, EnableMP4: enableMP4, CmdKey: cmdKey,
		FullCmd: FormatSnapCmd(tmpl, bin, srcURL, dstURL), done: make(chan struct{}),
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return "", context.Canceled
	}
	if m.sources[key] != nil {
		m.mu.Unlock()
		return key, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	m.sources[key] = s
	m.mu.Unlock()
	if err := s.prepare(m.cfg.Snapshot(), tmpl); err != nil {
		m.remove(s)
		close(s.done)
		return "", err
	}
	ready := make(chan error, 1)
	go s.run(ctx, m, ready)
	if err := <-ready; err != nil {
		return "", err
	}
	return key, nil
}

// prepare 用媒体服务已有规则识别目标，启动前只检查地址和模板前缀。
func (s *FFmpegSource) prepare(snap *config.Snapshot, tmpl string) error {
	info, err := media.ParseMediaInfo(s.DstURL, snap.Bool("general.enableVhost"))
	if err != nil {
		return err
	}
	if !strings.HasPrefix(tmpl, "%s") {
		return errors.New("ffmpeg cmd template must start with '%s'")
	}
	s.info = info
	s.local = isLocalHost(info.Host)
	return nil
}

// remove 只取消对应的实例，旧进程迟到的失败或关闭事件不能删除同一目标的新源。
func (m *SourceManager) remove(s *FFmpegSource) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sources[s.Key] != s {
		return false
	}
	delete(m.sources, s.Key)
	if s.cancel != nil {
		s.cancel()
	}
	return true
}

// DelSource 先释放任务键，再等该实例的进程和日志回收，不占用其他目标的锁。
func (m *SourceManager) DelSource(key string) bool {
	m.mu.RLock()
	s := m.sources[key]
	m.mu.RUnlock()
	if s == nil || !m.remove(s) {
		return false
	}
	if s.done != nil {
		<-s.done
	}
	return true
}

// Close 阻止新的启动并同时取消所有任务，再逐一等待回收，遍历次数与当前任务数成正比。
func (m *SourceManager) Close() {
	m.mu.Lock()
	m.closed = true
	sources := slices.Collect(maps.Values(m.sources))
	clear(m.sources)
	m.mu.Unlock()
	for _, s := range sources {
		s.cancel()
	}
	for _, s := range sources {
		<-s.done
	}
}

// ListSource 按任务键排序返回启动中和运行中的任务，避免并发查询出现随机顺序，耗时 O(n log n)。
func (m *SourceManager) ListSource() []map[string]any {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var result []map[string]any
	for _, key := range slices.Sorted(maps.Keys(m.sources)) {
		s := m.sources[key]
		result = append(result, map[string]any{"cmd": s.FullCmd, "dst_url": s.DstURL, "ffmpeg_cmd_key": s.CmdKey, "key": key, "src_url": s.SrcURL})
	}
	return result
}
