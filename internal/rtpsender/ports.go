package rtpsender

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"sync"

	"github.com/gowvp/go-zlmediakit/internal/netx"
)

// 随机端口分配失败时最多重试次数，与官方一致。
const maxPortRetry = 3

// 端口范围解析失败时的默认值（rtp_proxy.port_range）。
const defaultPortMin, defaultPortMax = 30000, 35000

// ErrNoPort 表示端口池已耗尽。
var ErrNoPort = errors.New("none reserved port in pool")

// portPool 管理 RTP/RTCP 成对端口，逻辑与 internal/rtpserver 一致。
type portPool struct {
	mu   sync.Mutex
	free []uint16
}

// newPortPool 按 "min-max" 字符串创建端口池。
func newPortPool(rangeStr string) *portPool {
	lo, hi := uint16(defaultPortMin), uint16(defaultPortMax)
	var a, b uint16
	n, err := fmt.Sscanf(rangeStr, "%d-%d", &a, &b)
	if n >= 1 {
		lo = a
		if n == 2 {
			hi = b
		}
	} else {
		slog.Debug("rtp_proxy.port_range 解析失败，使用默认范围", "value", rangeStr, "err", err)
	}
	p := &portPool{}
	for pos := (lo + 1) / 2; pos < hi/2; pos++ {
		p.free = append(p.free, pos)
	}
	rand.Shuffle(len(p.free), func(i, j int) { p.free[i], p.free[j] = p.free[j], p.free[i] })
	return p
}

// get 从端口池中取出一个空闲的端口偏移序号。
func (p *portPool) get() (uint16, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.free) == 0 {
		return 0, ErrNoPort
	}
	pos := p.free[0]
	p.free = p.free[1:]
	return pos, nil
}

// put 将端口偏移序号归还端口池。
func (p *portPool) put(pos uint16) {
	p.mu.Lock()
	p.free = append(p.free, pos)
	p.mu.Unlock()
}

// sockPair 是一对 UDP 套接字和占用的池序号。
type sockPair struct {
	rtp, rtcp net.PacketConn
	pos       uint16
	pool      *portPool
}

// release 关闭套接字对并将端口归还连接池。
func (s *sockPair) release() {
	if s.rtp != nil {
		_ = s.rtp.Close() // 尽力清理：归还前关套接字
	}
	if s.rtcp != nil {
		_ = s.rtcp.Close() // 尽力清理：归还前关套接字
	}
	if s.pool != nil {
		s.pool.put(s.pos)
	}
}

// localRTPPort 返回 RTP 套接字的本地端口。
func (s *sockPair) localRTPPort() uint16 {
	if s.rtp == nil {
		return 0
	}
	if ua, ok := s.rtp.LocalAddr().(*net.UDPAddr); ok {
		return uint16(ua.Port)
	}
	return 0
}

// allocSockPair 分配并绑定一对 UDP 端口。
func allocSockPair(ctx context.Context, pool *portPool, host string) (*sockPair, error) {
	var err error
	for range maxPortRetry {
		sp, e := tryPair(ctx, pool, host)
		if e == nil {
			return sp, nil
		}
		err = e
	}
	return nil, err
}

// tryPair 尝试绑定一对偶数RTP与奇数RTCP端口。
func tryPair(ctx context.Context, pool *portPool, host string) (*sockPair, error) {
	pos, err := pool.get()
	if err != nil {
		return nil, err
	}
	sp := &sockPair{pos: pos, pool: pool}
	if sp.rtp, err = netx.ListenUDPPlain(ctx, host, 2*pos); err != nil {
		sp.release()
		return nil, errors.New("open udp socket[0] failed")
	}
	if sp.rtcp, err = netx.ListenUDPPlain(ctx, host, 2*pos+1); err != nil {
		sp.release()
		return nil, errors.New("open udp socket[1] failed")
	}
	return sp, nil
}
