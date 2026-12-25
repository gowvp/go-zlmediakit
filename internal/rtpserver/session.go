package rtpserver

import (
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

// readBufSize 保留 TCP 回传/兼容路径的原读取缓冲。
const readBufSize = 64 * 1024

// ingestReadBufSize 是 GB TCP 收流读取缓冲；长度前缀分帧器支持跨任意读取边界的大包。
const ingestReadBufSize = 16 * 1024

// session 是一条 RTP 输入连接（官方 RtpSession）：TCP 的一条连接，或者多路复用模式下按对端地址区分的 UDP 会话。
// 负责 TCP 分帧、SSRC 绑定与过滤、坏包后的上下文搜索恢复，再把 RTP 包交给 Process。
// 同一个 session 的 onRecv 只会被一个 goroutine 调用。
type session struct {
	env       *Env
	udp       bool
	sock      media.SockInfo
	tuple     media.MediaTuple
	ssrc      uint32
	onlyTrack OnlyTrack
	maxBytes  int

	spl     *splitter
	search  searchState
	process *Process
	// shared 为真表示 process 是服务共享的：连接断开时要通知服务把自己移除。
	shared bool
	// closeFn 断开这条连接，由创建者设置。
	closeFn func()

	mu      sync.Mutex
	hasProc atomic.Bool
	created time.Time
	closed  bool
}

// newSession 创建会话。process 非空表示使用服务共享的收流对象；ssrc 为 0 表示取第一个包里的。
func newSession(env *Env, udp bool, sock media.SockInfo, tuple media.MediaTuple, ssrc uint32, only OnlyTrack, process *Process) *session {
	s := &session{
		env: env, udp: udp, sock: sock, tuple: tuple, ssrc: ssrc, onlyTrack: only,
		maxBytes: 1024 * int(env.Config.Snapshot().Uint32("rtp.rtpMaxSize")),
		process:  process, shared: process != nil, created: env.now(),
	}
	s.hasProc.Store(process != nil)
	s.spl = newSplitter(func(pkt []byte) { s.onRTPPacket(pkt) })
	s.spl.searchTail = s.searchTail
	return s
}

// onRecv 处理收到的数据：UDP 一个数据报就是一个 RTP 包；TCP 经过分帧后逐包处理。
// 返回错误表示这条连接必须断开。
func (s *session) onRecv(data []byte) error {
	if s.udp {
		return s.onRTPPacket(data)
	}
	return s.spl.input(data)
}

// searchTail 是分帧器的找包尾函数：正常时按长度前缀找；坏包之后进入搜索状态，
// 没有收流对象时只能靠 PS 系统头恢复，有对象时先按 SSRC 搜，搜不到再按 PS 头。
func (s *session) searchTail(data []byte) (int, bool) {
	if !s.search.searching {
		return s.spl.defaultTail(data)
	}
	idx := -1
	if !s.hasProc.Load() {
		idx = searchByPSHeaderFlag(data, &s.ssrc, &s.search)
	} else {
		if idx = searchBySSRC(data, s.ssrc, &s.search); idx < 0 {
			idx = searchByPSHeaderFlag(data, &s.ssrc, &s.search)
		}
	}
	if idx < 0 {
		return 0, false
	}
	return idx, true
}

// onRTPPacket 处理一个 RTP 包（官方 onRtpPacket）。错误只在需要断开连接时返回。
func (s *session) onRTPPacket(data []byte) error {
	if !isRTP(data) {
		s.blockPSHistory()
		slog.Warn("Not rtp packet", "stream", s.tuple.Stream)
		return nil
	}
	if !s.udp && s.skipWhileSearching(len(data)) {
		s.blockPSHistory()
		return nil
	}
	if s.ssrc == 0 {
		v, ok := readSSRC(data)
		if !ok {
			return nil
		}
		s.ssrc = v
	}
	if s.tuple.Stream == "" {
		s.tuple.Stream = fmt.Sprintf("%08X", s.ssrc)
	}
	s.ensureProcess()
	if rtpSSRC, ok := readSSRC(data); !ok || rtpSSRC != s.ssrc {
		s.blockPSHistory()
		slog.Warn("ssrc mismatched, rtp dropped", "rtp", rtpSSRC, "want", s.ssrc)
		return nil
	}
	err := s.process.InputRTP(s.udp, s.sock, data)
	return s.handleInputErr(err)
}

// blockPSHistory 禁止已关联来源的历史回放，不改变分帧和报文过滤。
func (s *session) blockPSHistory() {
	if s.process != nil {
		s.process.psHistory.block()
	}
}

// skipWhileSearching 处理 TCP 的搜索恢复状态：搜索期间的包丢弃，恢复成功后的下一个包才是正常包；
// 包长超过 rtp.rtpMaxSize 说明上下文错位，进入搜索状态。返回是否丢弃这个包。
func (s *session) skipWhileSearching(size int) bool {
	if s.search.searching {
		if s.search.finished {
			s.search.finished = false
			s.search.searching = false
		}
		return true
	}
	if size > s.maxBytes {
		s.search.searching = true
		slog.Warn("rtp包长度异常，开始搜索ssrc以便恢复上下文", "len", size)
		return true
	}
	return false
}

// ensureProcess 第一次需要时创建自己的收流对象，对象被移除时断开这条连接。
func (s *session) ensureProcess() {
	if s.process != nil {
		return
	}
	p := newProcess(s.env, s.tuple, s.onlyTrack)
	p.SetOnDetach(func(error) { s.shutdown() })
	s.process = p
	s.hasProc.Store(true)
}

// handleInputErr 按官方规则处理 Process 的返回：坏的 RTP 包在 TCP 上触发搜索恢复，在 UDP 上断开；
// 其他错误（鉴权被拒）断开；不是 RTP 的包忽略。
func (s *session) handleInputErr(err error) error {
	switch {
	case err == nil, errors.Is(err, errNotRTP):
		return nil
	case errors.Is(err, rtp.ErrBadRTP):
		if s.udp {
			return err
		}
		slog.Warn("rtp 包异常，开始搜索ssrc以便恢复上下文", "err", err)
		s.search.searching = true
		return nil
	}
	return err
}

// shutdown 断开这条连接，可以重复调用。
func (s *session) shutdown() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	f := s.closeFn
	s.mu.Unlock()
	if f != nil {
		f()
	}
}

// onClose 在连接结束时清理：共享的收流对象要通知服务移除（官方 onError 里的 onDetach），
// 自己创建的对象直接关闭。
func (s *session) onClose(err error) {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	if s.process == nil {
		return
	}
	if s.shared {
		s.process.detach(err)
		return
	}
	s.process.Close()
}

// illegal 判断是不是「连接建立后 10 秒还没有收过合法 RTP 包」的非法连接。
func (s *session) illegal() bool {
	return !s.hasProc.Load() && s.env.now().Sub(s.created) > illegalConnTimeout
}
