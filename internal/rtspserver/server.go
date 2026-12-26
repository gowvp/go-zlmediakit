// Package rtspserver 提供 RTSP 协议编解码、分帧、会话与服务端能力。
package rtspserver

import (
	"log/slog"
	"sync"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/netx"
)

const (
	// SessionKind 是 RTSP 连接在会话表里的类型名。
	SessionKind = "mediakit::RtspSession"

	// SecureSessionKind 是 RTSPS 连接在会话表里的类型名。
	SecureSessionKind = "toolkit::SessionWithSSL<mediakit::RtspSession>"

	// defaultKeepAlive 是 RTSP 读写超时默认时长（15秒）。
	defaultKeepAlive = 15 * time.Second
)

// ServerConfig 是 RTSP 服务端配置。
type ServerConfig struct {
	Multicast *Multicast
	// Remux 在新推流开始时判断是否重新打包，未配置时沿用默认直通。
	Remux                  func() bool
	KeepAliveSeconds       int
	HandshakeSeconds       int
	AuthBasic, EnableVhost bool
	Transport              int
	MaxRTPSize             uint32
	VideoMTU, AudioMTU     int
	StapA, LowLatency      bool
	Secure                 bool
	Logger                 *slog.Logger
	Media                  *media.Registry
	Hooks                  *hook.Client
	MuxerConfig            func() media.MuxerConfig
	// Merge 每个包到来时取一次合并写配置，热加载后立即生效；为空时按默认值处理。
	Merge   func() MergeConfig
	Outputs map[media.OutputKind]media.OutputFactory
}

// Server 是 RTSP 服务端，挂载在 netx.TCPServer 上运行。
type Server struct {
	cfg      ServerConfig
	log      *slog.Logger
	bridgeMu sync.Mutex
	bridges  map[*media.Source]*sharedBridge // 仅本监听的同源实时转封装，共享 RTP 环。
	getters  sync.Map                        // 只保存等待 POST 的连接，键是 x-sessioncookie，值是 *tunnel。
}

// NewServer 创建 RTSP 服务端实例。
func NewServer(cfg ServerConfig) *Server {
	log := cfg.Logger
	if log == nil {
		log = slog.Default()
	}
	return &Server{cfg: cfg, log: log.With("module", "rtsp")}
}

// TCPOptions 返回供 netx.TCPServer 使用的选项。
func (s *Server) TCPOptions() netx.TCPOptions {
	kind := SessionKind
	if s.cfg.Secure {
		kind = SecureSessionKind
	}
	timeout := defaultKeepAlive
	if s.cfg.KeepAliveSeconds > 0 {
		timeout = time.Duration(s.cfg.KeepAliveSeconds) * time.Second
	}
	return netx.TCPOptions{Kind: kind, IdleTimeout: timeout, SendTimeout: timeout}
}

// Serve 处理接受的 RTSP TCP 连接，连接断开时返回。
func (s *Server) Serve(c *netx.Conn) {
	newSession(s, c).run()
}
