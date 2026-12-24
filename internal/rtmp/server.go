// Package rtmp 实现 RTMP 服务端协议：握手、分块、控制消息、AMF 编解码和 connect、createStream、
// publish、play 等命令。对外效果（字节级的回复内容、各种异常输入下的断开时机）和官方版一致。
//
// 包本身不管理媒体源和鉴权：这些通过 Handler 接口交给外部实现，会话只负责协议。
package rtmp

import (
	"log/slog"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/netx"
)

const (
	// SessionKind 是登记到会话表里的类型名，和官方版 getAllSession 返回的 typeid 一致。
	SessionKind = "mediakit::RtmpSession"

	// SecureSessionKind 是 RTMPS 连接登记的类型名。
	SecureSessionKind = "toolkit::SessionWithSSL<mediakit::RtmpSession>"

	// schemaRTMP 是 RTMP 媒体源的协议名。
	schemaRTMP = "rtmp"

	// manageInterval 是检查连接超时的周期，和官方版的会话管理周期一致。
	manageInterval = 2 * time.Second

	// readBufferSize 保留高速连续RTMP发送的读取上限。
	readBufferSize = 64 * 1024
	// minReadBufferSize 控制信令、ACK及低速输入只分配较小读缓冲。
	minReadBufferSize = 8 * 1024
	// smallReadWindow 连续多次低占用才缩小，避免在边界附近每次振荡。
	smallReadWindow = 4

	// defaultHandshakeSeconds 和 defaultKeepAliveSeconds 是 rtmp.handshakeSecond、rtmp.keepAliveSecond 的默认值。
	defaultHandshakeSeconds = 15
	defaultKeepAliveSeconds = 15

	// defaultFlowThresholdKB 是 general.flowThreshold 的默认值：连接收发的数据达到这么多 KB 才上报流量统计。
	defaultFlowThresholdKB = 1024
)

// Config 是 RTMP 服务的配置，对应 config.ini 里 [rtmp] 和 [general] 的相关项。
type Config struct {
	HandshakeSeconds int          // rtmp.handshakeSecond：连接建立后这么久既没推流也没播放就断开
	KeepAliveSeconds int          // rtmp.keepAliveSecond：推流端这么久没有数据就断开，也是发送超时
	EnableVhost      bool         // general.enableVhost：是否按域名区分虚拟主机
	MergeWriteMS     int          // general.mergeWriteMS：推流或播放成功时为正就开启连接级合并发送
	FlowThresholdKB  int          // general.flowThreshold：流量统计的上报阈值，单位 KB
	Secure           bool         // 是否是 RTMPS 连接（只影响 MediaInfo.Protocol 和会话类型名）
	Logger           *slog.Logger // 日志，为空时使用 slog.Default()
}

// DefaultConfig 返回官方版的默认配置。
func DefaultConfig() Config {
	return Config{
		HandshakeSeconds: defaultHandshakeSeconds,
		KeepAliveSeconds: defaultKeepAliveSeconds,
		FlowThresholdKB:  defaultFlowThresholdKB,
	}
}

// ConfigFrom 从配置快照读出 RTMP 服务的各项：rtmp.handshakeSecond、rtmp.keepAliveSecond、
// general.enableVhost、general.mergeWriteMS、general.flowThreshold；secure 为真表示这是 RTMPS 监听。
func ConfigFrom(snap *config.Snapshot, secure bool) Config {
	return Config{
		HandshakeSeconds: snap.Int("rtmp.handshakeSecond"),
		KeepAliveSeconds: snap.Int("rtmp.keepAliveSecond"),
		EnableVhost:      snap.Bool("general.enableVhost"),
		MergeWriteMS:     snap.Int("general.mergeWriteMS"),
		FlowThresholdKB:  snap.Int("general.flowThreshold"),
		Secure:           secure,
	}
}

// Server 是 RTMP 服务：每条连接交给 Serve 处理，直到连接结束。
type Server struct {
	cfg     func() Config
	handler Handler
	log     *slog.Logger
}

// NewServer 创建配置固定不变的 RTMP 服务。handler 提供鉴权和媒体源。
func NewServer(cfg Config, handler Handler) *Server {
	return NewServerFunc(func() Config { return cfg }, handler)
}

// NewServerFunc 创建 RTMP 服务。新连接读取协议配置，存量连接每个管理周期重新读取握手和保活时限，
// 退出时再取流量阈值，保证热更新能影响已建立的连接。日志取第一次调用时返回的 Logger。
func NewServerFunc(cfg func() Config, handler Handler) *Server {
	log := cfg().Logger
	if log == nil {
		log = slog.Default()
	}
	return &Server{cfg: cfg, handler: handler, log: log.With("module", "rtmp")}
}

// TCPOptions 返回挂到 netx.TCPServer 上需要的选项：发送超时等于 rtmp.keepAliveSecond，不设读空闲超时（由会话自己判断）。
// 这两项在挂到 netx.TCPServer 的时候定下来，之后配置热加载不会改变它们。
func (s *Server) TCPOptions() netx.TCPOptions {
	cfg := s.cfg()
	kind := SessionKind
	if cfg.Secure {
		kind = SecureSessionKind
	}
	return netx.TCPOptions{Kind: kind, SendTimeout: time.Duration(cfg.KeepAliveSeconds) * time.Second}
}

// Serve 处理一条已经接受的连接，连接结束时返回。它符合 netx.NewTCPServer 要求的处理函数签名。
func (s *Server) Serve(c *netx.Conn) {
	newSession(s, c).run()
}
