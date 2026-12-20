package rtpserver

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/netx"
)

// ErrExists 表示同一个 vhost/app/stream_id 已经开了收流服务（官方不允许重复添加，避免收流对象的所有权混乱）。
var ErrExists = errors.New("This stream already exists")

// ErrServerNotFound 表示按 vhost/app/stream_id 找不到收流服务。
var ErrServerNotFound = errors.New("RtpServer not found by stream_id")

// ErrStreamNotFound 表示 connectRtpServer 按流 ID 找不到服务。
var ErrStreamNotFound = errors.New("can not find the stream")

// Info 是 listRtpServer 里一项的内容。
type Info struct {
	Tuple     media.MediaTuple
	Port      uint16
	SSRC      uint32
	TCPMode   int
	OnlyTrack int
}

// Manager 是收流服务表（官方 s_rtp_server）：按 vhost/app/stream_id 管理所有 openRtpServer 开出来的服务。
type Manager struct {
	env  *Env
	pool *portPool

	mu      sync.Mutex
	servers map[string]*Server
	main    *Server // 常驻的 rtp_proxy.port 服务
}

// NewManager 创建管理器。Env 里没有会话登记表时补一张私有的。
func NewManager(env *Env) *Manager {
	if env.Sessions == nil {
		env.Sessions = netx.NewRegistry()
	}
	// WebRTC 与国标共用传入的输出表，单独复制后再添加国标的 RTSP 统计。
	outputs := map[media.OutputKind]media.OutputFactory{media.OutputRTSP: env.rtspOutput}
	maps.Copy(outputs, env.Outputs)
	env.Outputs = outputs
	return &Manager{
		env:     env,
		pool:    newPortPool(env.Config.Snapshot().Get("rtp_proxy.port_range")),
		servers: map[string]*Server{},
	}
}

// StartDefault 启动常驻的 RTP 收流服务（rtp_proxy.port）：UDP 和 TCP 共用一个端口，不指定流 ID，
// 按对端地址和 SSRC 区分多路流，流名就是 SSRC 的 8 位十六进制大写。失败时返回错误，调用者按启动失败处理。
func (m *Manager) StartDefault(host string, port uint16) error {
	srv, err := newServer(m.env, m.pool, Params{
		Port: port, LocalIP: host, Tuple: media.MediaTuple{Vhost: media.DefaultVhost, App: defaultApp},
		TCPMode: TCPModePassive, ReusePort: true,
	})
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.main = srv
	m.mu.Unlock()
	return nil
}

// Open 创建并启动一个收流服务，返回绑定的端口。流 ID 已经存在时返回 ErrExists。
// 创建过程持有管理器的锁，保证同名服务不会被并发创建两次。
func (m *Manager) Open(p Params) (uint16, error) {
	key := p.Tuple.ShortURL()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.servers[key] != nil {
		return 0, ErrExists
	}
	srv, err := newServer(m.env, m.pool, p)
	if err != nil {
		return 0, err
	}
	m.servers[key] = srv
	if proc := srv.Process(); proc != nil {
		proc.SetOnDetach(func(reason error) { m.onDetach(key, srv, reason) })
	}
	return srv.Port(), nil
}

// onDetach 在服务的收流对象失效（超时、被关闭、连接断开、鉴权被拒）时移除服务；
// 因为超时移除的，再发 on_rtp_server_timeout。关闭放到新的 goroutine 里做，
// 因为这个回调可能就运行在要被关闭的服务自己的连接协程里。
func (m *Manager) onDetach(key string, srv *Server, reason error) {
	if m.remove(key, srv) {
		go srv.Close()
	}
	if errors.Is(reason, ErrTimeout) && m.env.Hooks != nil {
		p := srv.Params()
		m.env.Hooks.RtpServerTimeout(context.Background(), srv.Port(), p.Tuple, p.TCPMode, p.ReusePort, srv.startSS)
	}
}

// remove 把服务从表里摘掉，返回是否真的摘掉了（已经被别人摘掉返回 false）。
func (m *Manager) remove(key string, srv *Server) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.servers[key] != srv {
		return false
	}
	delete(m.servers, key)
	return true
}

// TalkProcess 按收流标识查找对讲用的 RtpProcess；找不到返回 nil。
func (m *Manager) TalkProcess(vhost, app, streamID string) *Process {
	t := media.MediaTuple{Vhost: vhost, App: app, Stream: streamID}
	if app == "" {
		t.App = defaultApp
	}
	if vhost == "" {
		t.Vhost = media.DefaultVhost
	}
	srv := m.find(t)
	if srv == nil {
		return nil
	}
	return srv.Process()
}

// find 按标识找服务。
func (m *Manager) find(t media.MediaTuple) *Server {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.servers[t.ShortURL()]
}

// Close 关闭一个服务（closeRtpServer），返回是否命中。服务关闭完成后才返回，端口随即可以重新使用。
func (m *Manager) Close(t media.MediaTuple) bool {
	key := t.ShortURL()
	m.mu.Lock()
	srv := m.servers[key]
	delete(m.servers, key)
	m.mu.Unlock()
	if srv == nil {
		return false
	}
	srv.Close()
	return true
}

// UpdateSSRC 修改服务的 SSRC，找不到返回 ErrServerNotFound。
func (m *Manager) UpdateSSRC(t media.MediaTuple, ssrc uint32) error {
	srv := m.find(t)
	if srv == nil {
		return ErrServerNotFound
	}
	srv.UpdateSSRC(ssrc)
	return nil
}

// Connect 让 TCP 主动模式的服务连接对端（connectRtpServer）。
func (m *Manager) Connect(ctx context.Context, t media.MediaTuple, host string, port uint16) error {
	srv := m.find(t)
	if srv == nil {
		return ErrStreamNotFound
	}
	return srv.Connect(ctx, host, port)
}

// List 返回所有服务的信息，按 vhost/app/stream_id 排序，输出顺序因此稳定。
func (m *Manager) List() []Info {
	m.mu.Lock()
	keys := make([]string, 0, len(m.servers))
	for k := range m.servers {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	out := make([]Info, 0, len(keys))
	for _, k := range keys {
		srv := m.servers[k]
		p := srv.Params()
		// 官方的 getOnlyTrack 读的成员变量从来没有被赋值，所以列表里的 only_track 永远是 0。
		out = append(out, Info{Tuple: p.Tuple, Port: srv.Port(), SSRC: srv.SSRC(), TCPMode: p.TCPMode})
	}
	m.mu.Unlock()
	return out
}

// CloseAll 关闭全部服务（进程退出时）。
func (m *Manager) CloseAll() {
	m.mu.Lock()
	all := m.servers
	m.servers = map[string]*Server{}
	main := m.main
	m.main = nil
	m.mu.Unlock()
	if main != nil {
		main.Close()
	}
	for _, srv := range all {
		srv.Close()
	}
}

// FindProcess 返回产生这路流的收流对象；流不存在或不是 RTP 推流时返回 nil（getRtpInfo、pauseRtpCheck 用）。
func (m *Manager) FindProcess(vhost, app, stream string) *Process {
	return ProcessForSource(m.env.Registry.FindAny(vhost, app, stream))
}

// ProcessForSource 直接从已选定的源取收流进程，避免同名源重建时把话筒发给新连接。
func ProcessForSource(src *media.Source) *Process {
	if src == nil || src.OriginType() != media.OriginRTPPush {
		return nil
	}
	// 只有 RTMP 或 HLS 时也通过实际输出取来源，避免同名推流覆盖另一张索引。
	mux, err := media.MuxerFromSource(src)
	if err != nil {
		return nil
	}
	o, ok := mux.Origin().(*origin)
	if !ok {
		return nil
	}
	return o.p
}

// DefaultApp 是不传 app 时使用的应用名。
func DefaultApp() string { return defaultApp }
