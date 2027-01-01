package rtspserver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/netx"
	"github.com/gowvp/go-zlmediakit/internal/rtsp"
	"github.com/gowvp/go-zlmediakit/internal/traffic"
	"github.com/gowvp/go-zlmediakit/internal/version"
)

const (
	// dateLayout 沿用官方响应日期格式。
	dateLayout = "Mon, Jan 02 2006 15:04:05 GMT"
	// readSize 媒体推流、隧道和 UDP 保留完整读取缓冲，避免改变高吞吐或数据报行为。
	readSize = 64 * 1024
	// controlReadSize 在识别会话角色前保留原8KiB；发布及隧道握手不改变。
	controlReadSize = 8 * 1024
	// viewerReadSize 已识别观看者主要读取信令和RTCP，超长请求仍由分帧器拼接。
	viewerReadSize = 4 * 1024
	// udpKeepAliveFactor 沿用官方 RtspSession::onManager 的 UDP 播放保活倍数。
	udpKeepAliveFactor = 4
)

type headers = [][2]string

// session 串行处理控制状态，发送协程与控制请求共用写锁，避免信令和 RTP 互相穿插。
type session struct {
	group                  *cast
	srv                    *Server
	conn                   *netx.Conn
	splitter               rtsp.Splitter
	id, base, nonce, realm string
	info                   media.MediaInfo
	source                 *media.Source
	vod                    *media.Muxer
	stream                 *live
	bridge                 *sharedBridge
	bridgeActive           bool
	tracks                 []*transport
	publisher, recording   bool
	option                 media.ProtocolOption
	disconnected           bool
	writeMu                sync.Mutex
	workers                sync.WaitGroup
	reportReaders          sync.WaitGroup
	stopPlay               context.CancelFunc
	// viewer 是本会话在观看者列表里的注销函数，第一次 PLAY 开始发送时登记，会话结束才注销，PAUSE 期间保留。
	viewer         func()
	total          atomic.Uint64
	trafficCounter *traffic.Counter
	started        time.Time
	ctx            context.Context
	cancel         context.CancelFunc
}

// newSession 从 TCP 连接建立时计时，让流量上报包含握手时间。
func newSession(srv *Server, c *netx.Conn) *session {
	ctx, cancel := context.WithCancel(context.Background())
	return &session{srv: srv, conn: c, started: time.Now(), ctx: ctx, cancel: cancel}
}

// read 直接读底层连接，防止 netx 的空闲超时覆盖会话的绝对握手期限。
func (s *session) read(buf []byte) (int, error) {
	if err := s.conn.SetReadDeadline(s.readDeadline()); err != nil {
		return 0, err
	}
	return s.conn.Conn.Read(buf)
}

// readDeadline 让原生连接和 HTTP 隧道共用计时规则。握手从建连算起，OPTIONS 不能续期。
func (s *session) readDeadline() time.Time {
	if s.id == "" {
		timeout := time.Duration(s.srv.cfg.HandshakeSeconds) * time.Second
		if timeout <= 0 {
			timeout = defaultKeepAlive
		}
		return s.started.Add(timeout)
	}
	if s.publisher {
		return time.Now().Add(s.srv.TCPOptions().IdleTimeout)
	}
	var deadline time.Time
	// TCP 观众可以只收媒体。只要有已启用的 UDP 轨道，仍须定期保活，通常只检查音视频两轨。
	for _, tr := range s.tracks {
		if tr.ready && tr.udp != nil {
			deadline = time.Now().Add(udpKeepAliveFactor * s.srv.TCPOptions().IdleTimeout)
			break
		}
	}
	return deadline
}

// run 只允许首次请求建立 HTTP 隧道，避免给已鉴权的会话重新绑定控制连接。
func (s *session) run() {
	defer s.cleanup()
	buf := make([]byte, controlReadSize)
	s.splitter.EnableTunnel()
	first := true
	for {
		n, err := s.read(buf)
		s.total.Add(uint64(n))
		s.trafficIn(n)
		pkts, splitErr := s.splitter.FeedBorrowed(buf[:n])
		if first && len(pkts) > 0 {
			first = false
			if r := pkts[0].Request; r != nil && (r.Method == "GET" || r.Method == "POST") {
				s.serveTunnel(r, make([]byte, readSize))
				return
			}
		}
		if err := s.handlePackets(pkts); err != nil {
			return
		}
		if err != nil || splitErr != nil {
			s.disconnected = err != nil && splitErr == nil
			return
		}
		// 仅原生TCP已RECORD且在包边界时进入精确交织帧读路径。
		if _, plain := s.conn.Conn.(*net.TCPConn); plain && s.recording && s.splitter.CanReadInterleaved() {
			s.readRecordingTCP()
			return
		}
		if s.publisher && len(buf) < readSize {
			buf = make([]byte, readSize)
		} else if !s.publisher && s.id != "" && len(buf) != viewerReadSize {
			buf = make([]byte, viewerReadSize)
		}
	}
}

// handlePackets 按输入顺序处理信令和交织帧，确保切换状态后才消费后面的数据。
func (s *session) handlePackets(pkts []rtsp.Packet) error {
	for _, p := range pkts {
		if p.Kind == rtsp.PacketRequest {
			if err := s.request(p.Request); err != nil {
				return err
			}
			continue
		}
		if err := s.handleInterleaved(p.Frame, false); err != nil {
			return err
		}
	}
	return nil
}

// handleInterleaved 保持反馈与收流顺序。独占帧仅转移一次，其余匹配轨道仍复制。
func (s *session) handleInterleaved(frame []byte, owned bool) error {
	if len(frame) <= 4 {
		return nil
	}
	channel := frame[1]
	for _, tr := range s.tracks {
		if !tr.ready || tr.udp != nil {
			continue
		}
		if tr.channel+1 == channel {
			tr.feedback(frame[4:])
		}
		if s.recording && tr.channel == channel {
			var storage []byte
			if owned {
				storage, owned = frame, false
			}
			if err := s.receiveRTP(tr, frame[4:], storage); err != nil {
				return err
			}
		}
	}
	return nil
}

// cleanup 先阻止新的读写，再等正在收发的工作退出，最后按断开原因释放或保留发布源。
func (s *session) cleanup() {
	s.Close()
	if s.group != nil {
		s.srv.cfg.Multicast.leave(s)
	}
	if s.stopPlay != nil {
		s.stopPlay()
	}
	for _, tr := range s.tracks {
		tr.close()
	}
	s.workers.Wait()
	s.reportReaders.Wait()
	s.trafficCounter.Close()
	s.releaseBridge()
	if s.vod != nil && s.stopPlay != nil {
		s.source.RemoveReader()
	}
	if s.viewer != nil {
		s.viewer()
	}
	if s.publisher && s.stream != nil && s.stream.pub != nil {
		s.stream.pub.release(s)
	}
	if hc := s.srv.cfg.Hooks; hc != nil && s.info.Stream != "" && hc.FlowThresholdReached(s.total.Load()) {
		hc.FlowReport(context.Background(), s.info, hook.SessionFrom(s.Sock()), s.total.Load(), uint64(time.Since(s.started).Seconds()), !s.publisher)
	}
}

// request 在建立会话后禁止切换流，避免沿用另一条流的授权和传输通道。
// 允许超长：按方法集中处理协议请求分支。
func (s *session) request(r *rtsp.Request) error {
	switch r.Method {
	case "OPTIONS":
		return s.ok(r, headers{{"Public", "OPTIONS, DESCRIBE, SETUP, TEARDOWN, PLAY, PAUSE, ANNOUNCE, RECORD, SET_PARAMETER, GET_PARAMETER"}})
	case "ANNOUNCE", "DESCRIBE":
		return s.open(r)
	case "SETUP":
		return s.setup(r)
	case "PLAY", "RECORD", "PAUSE":
		if s.id == "" || r.Header("Session") != s.id {
			return s.reject(r, "454 Session Not Found", "")
		}
		if r.Method == "RECORD" {
			return s.record(r)
		}
		if r.Method == "PLAY" {
			return s.play(r)
		}
		if s.vod != nil && s.stopPlay != nil {
			// 保留订阅，同一文件的其他会话也可以恢复这个读者。
			s.source.Pause(true)
			return s.ok(r, nil)
		}
		// 直播流（非点播）官方行为：PAUSE 仅回 200 OK，媒体照常发送，不停发数据。
		if s.vod == nil {
			return s.ok(r, nil)
		}
		if s.stopPlay != nil {
			s.stopPlay()
			s.workers.Wait()
			s.stopPlay = nil
		}
		return s.ok(r, nil)
	case "GET_PARAMETER", "SET_PARAMETER":
		return s.ok(r, nil)
	case "TEARDOWN":
		return errors.Join(io.EOF, s.ok(r, nil))
	default:
		return errors.Join(io.EOF, s.reply(r, "403 Forbidden", nil, ""))
	}
}

// fullURL 恢复请求的参数串，供带参数的鉴权和设备绝对控制地址使用。
func fullURL(r *rtsp.Request) string {
	if r.Query == "" {
		return r.URL
	}
	return r.URL + "?" + r.Query
}

// open 验证媒体地址后先执行 Hook，只有授权成功的请求才能登记或查找媒体源。
// 允许超长：保留 RTSP 鉴权、初始化与统计登记的会话时序。
func (s *session) open(r *rtsp.Request) error {
	if s.id != "" || s.nonce != "" && (s.base != fullURL(r) || r.Method != "DESCRIBE") {
		return s.reject(r, "454 Session Not Found", "")
	}
	s.publisher = r.Method == "ANNOUNCE"
	s.base = fullURL(r)
	u := s.base
	if s.publisher {
		u = strings.TrimSuffix(u, ".sdp")
	}
	info, err := media.ParseMediaInfo(u, s.srv.cfg.EnableVhost)
	if err != nil {
		return s.reject(r, "400 Bad Request", "")
	}
	info.Schema = media.SchemaRTSP
	info.Protocol = "rtsp"
	if s.srv.cfg.Secure {
		info.Protocol = "rtsps"
	}
	s.info = info
	if s.publisher && (info.App == "" || info.Stream == "") {
		return s.reject(r, "403 Forbidden", "rtsp推流url非法,最少确保两级rtsp url")
	}
	if pass, err := s.authorize(r); !pass {
		return err
	}
	if s.publisher {
		s.trafficCounter = s.srv.cfg.Media.OpenTraffic(info)
		return s.announce(r)
	}
	s.source = s.srv.cfg.Media.FindWait(context.Background(), info, s.Sock())
	if s.source == nil {
		return s.reject(r, "404 Stream Not Found", "")
	}
	s.stream = s.playbackStream()
	if s.stream == nil {
		return s.reject(r, "404 Stream Not Found", "")
	}
	s.trafficCounter = s.srv.cfg.Media.OpenTraffic(info)
	s.initTracks()
	return s.reply(r, "200 OK", headers{{"Content-Base", s.base + "/"}, {"x-Accept-Retransmit", "our-retransmit"}, {"x-Accept-Dynamic-Rate", "1"}, {"Content-Type", "application/sdp"}}, s.stream.SDP())
}

// authorize 推流走发布回调；拉流有专属认证域时只做 RTSP 鉴权，否则使用通用播放回调。
func (s *session) authorize(r *rtsp.Request) (bool, error) {
	hc := s.srv.cfg.Hooks
	if hc == nil {
		return true, nil
	}
	who := hook.SessionFrom(s.Sock())
	ctx := context.Background()
	var err error
	if !s.publisher && s.realm == "" {
		s.realm = hc.RtspRealm(ctx, s.info, who)
	}
	if s.publisher {
		s.option, err = hc.Publish(ctx, s.info, media.OriginRTSPPush, who)
	} else if realm := s.realm; realm != "" {
		if s.verify(realm, r.Header("Authorization")) {
			return true, nil
		}
		s.nonce = rtsp.MakeNonce()
		challenge := rtsp.MakeChallenge(realm, s.srv.cfg.AuthBasic, s.nonce)
		e := s.reply(r, "401 Unauthorized", headers{{"WWW-Authenticate", challenge}}, "")
		if r.Header("Authorization") != "" {
			return false, errors.Join(io.EOF, e)
		}
		return false, e
	} else {
		err = hc.Play(ctx, s.info, who)
	}
	if err != nil {
		return false, s.reject(r, "401 Unauthorized", err.Error())
	}
	return true, nil
}

// verify 从鉴权 Hook 读取凭证，在当前连接上校验质询，避免复用其他连接的 nonce。
func (s *session) verify(realm, header string) bool {
	kind, params, user, pass, err := rtsp.ParseAuthorization(header)
	if err != nil {
		return false
	}
	if kind == "Digest" {
		if s.nonce == "" || params["nonce"] != s.nonce || params["realm"] != realm || params["uri"] == "" || params["username"] == "" || params["response"] == "" {
			return false
		}
		user = params["username"]
	}
	result, err := s.srv.cfg.Hooks.RtspAuth(context.Background(), s.info, hook.SessionFrom(s.Sock()), realm, user, kind == "Basic")
	if err != nil {
		return false
	}
	if kind == "Basic" {
		return rtsp.VerifyBasic(pass, result.Passwd)
	}
	return rtsp.VerifyDigest(params, realm, s.nonce, result.Passwd, result.Encrypted) == nil
}

// reject 发送错误后断开，明确告诉客户端这次请求无法继续。
func (s *session) reject(r *rtsp.Request, status, body string) error {
	h := headers{{"Connection", "Close"}}
	if body != "" {
		h = headers{{"Content-Type", "text/plain"}}
	}
	return errors.Join(io.EOF, s.reply(r, status, h, body))
}

// ok 复用无正文成功响应，所有方法都带上相同的会话标识。
func (s *session) ok(r *rtsp.Request, h headers) error { return s.reply(r, "200 OK", h, "") }

// reply 一次写完整个响应，防止交织流插在响应头和正文之间。
func (s *session) reply(r *rtsp.Request, status string, h headers, body string) error {
	var b strings.Builder
	fmt.Fprintf(&b, "RTSP/1.0 %s\r\nCSeq: %d\r\nServer: %s\r\nDate: %s\r\n", status, r.CSeq(), version.ServerName(), time.Now().UTC().Format(dateLayout))
	if s.id != "" {
		fmt.Fprintf(&b, "Session: %s\r\n", s.id)
	}
	for _, kv := range h {
		if strings.ContainsAny(kv[1], "\r\n") {
			return errors.New("RTSP 响应头含换行")
		}
		fmt.Fprintf(&b, "%s: %s\r\n", kv[0], kv[1])
	}
	if body != "" {
		fmt.Fprintf(&b, "Content-Length: %d\r\n", len(body))
	}
	b.WriteString("\r\n")
	b.WriteString(body)
	return s.write([]byte(b.String()))
}

// write 串行写信令与媒体，并将已发送的字节计入流量。
func (s *session) write(data []byte) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	n, err := s.conn.Write(data)
	s.total.Add(uint64(n))
	s.trafficOut(n)
	return err
}

// Sock 使用会话登记表的标识，让 Hook 和管理接口能够关联同一连接。
func (s *session) Sock() *media.SockInfo {
	peer := s.conn.RemoteAddr().(*net.TCPAddr)
	local := s.conn.LocalAddr().(*net.TCPAddr)
	return &media.SockInfo{PeerIP: peer.IP.String(), PeerPort: uint16(peer.Port), LocalIP: local.IP.String(), LocalPort: uint16(local.Port), Identifier: s.conn.ID}
}

// Close 关闭读写两端，唤醒阻塞中的控制循环。
func (s *session) Close() bool {
	if s.cancel != nil {
		s.cancel()
	}
	_ = s.conn.Close() // 尽力清理：断开会话后资源由控制循环统一释放
	return true
}

// Only the source-facing input and viewer-facing output are media traffic.
// RTSP control bytes in those directions are included after stream authentication.
// trafficIn 仅累计已经绑定统计的输入连接字节。
func (s *session) trafficIn(n int) {
	if s.trafficCounter != nil && s.publisher {
		s.trafficCounter.In(n)
	}
}

// trafficOut 仅累计已经绑定统计的输出连接字节。
func (s *session) trafficOut(n int) {
	if s.trafficCounter != nil && !s.publisher {
		s.trafficCounter.Out(n)
	}
}
