package rtpserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/netip"
	"sync"

	"github.com/gowvp/go-zlmediakit/internal/netx"
)

// 随机端口分配失败时最多重试的次数，和官方一致。
const maxPortRetry = 3

// 没有解析出端口范围时用的默认值（rtp_proxy.port_range 的默认值）。
const defaultPortMin, defaultPortMax = 30000, 35000

// bindHost 返回实际用来绑定的地址：能解析成 IPv4 或 IPv6 字面量的原样使用，
// 其他（域名、带 zone 的地址、乱写的文字）都退化成双栈通配 "::"，和官方 bind_sock 里
// inet_pton 失败后回落到 ANY 地址的做法一致，所以 local_ip 填错不会让 openRtpServer 失败。
func bindHost(host string) string {
	if a, err := netip.ParseAddr(host); err == nil && a.Zone() == "" {
		return host
	}
	return "::"
}

// ErrNoPort 表示端口池里已经没有可用的端口对。
var ErrNoPort = errors.New("none reserved port in pool")

// portPool 是随机端口的池子：按「偶数 RTP 端口加后面一个 RTCP 端口」成对分配，
// 初始顺序随机打乱，避免重启后分到和上次一样的端口。
type portPool struct {
	mu   sync.Mutex
	free []uint16 // 每个元素是端口对的序号，实际 RTP 端口 = 2 * 序号
}

// newPortPool 按 rtp_proxy.port_range（形如 "30000-35000"）创建端口池。
// 解析不出来时用默认范围，和官方 sscanf 失败后保留默认值一致。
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

// get 取出一个端口对的序号，池子空了返回 ErrNoPort。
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

// put 归还端口对的序号。
func (p *portPool) put(pos uint16) {
	p.mu.Lock()
	p.free = append(p.free, pos)
	p.mu.Unlock()
}

// sockPair 是一对绑定好的 UDP 套接字：RTP 和 RTCP，以及它们占用的端口池序号。
type sockPair struct {
	rtp, rtcp net.PacketConn
	pos       uint16
	pool      *portPool
}

// release 关闭两个套接字并归还端口。
func (s *sockPair) release() {
	if s.rtp != nil {
		closeQuiet(s.rtp)
	}
	if s.rtcp != nil {
		closeQuiet(s.rtcp)
	}
	if s.pool != nil {
		s.pool.put(s.pos)
	}
}

// closeQuiet 关闭连接，失败只记在调试日志里（调用方已经在清理，没有别的办法）。
func closeQuiet(c interface{ Close() error }) {
	if err := c.Close(); err != nil {
		logClose(err)
	}
}

// makeSockPair 从池里取一对端口，绑定 UDP 的 RTP 和 RTCP，并确认同样的两个 TCP 端口也能监听
// （官方保证 UDP、TCP 两种模式都能用）。失败时最多换端口重试 3 次，最后一次的错误原样返回。
func makeSockPair(ctx context.Context, pool *portPool, host string, reuse bool) (*sockPair, error) {
	var err error
	for range maxPortRetry {
		var sp *sockPair
		if sp, err = tryPair(ctx, pool, host, reuse); err == nil {
			return sp, nil
		}
	}
	return nil, err
}

// tryPair 做一次分配：失败时归还端口。
func tryPair(ctx context.Context, pool *portPool, host string, reuse bool) (*sockPair, error) {
	pos, err := pool.get()
	if err != nil {
		return nil, err
	}
	sp := &sockPair{pos: pos, pool: pool}
	listen := netx.ListenUDPPlain
	if reuse {
		listen = netx.ListenUDP
	}
	if sp.rtp, err = listen(ctx, host, 2*pos); err != nil {
		sp.release()
		return nil, errors.New("open udp socket[0] failed")
	}
	if sp.rtcp, err = listen(ctx, host, 2*pos+1); err != nil {
		sp.release()
		return nil, errors.New("open udp socket[1] failed")
	}
	if err = probeTCP(ctx, host, 2*pos); err != nil {
		sp.release()
		return nil, err
	}
	return sp, nil
}

// probeTCP 确认 RTP 和 RTCP 对应的两个 TCP 端口都能监听，探测完立刻关闭。
func probeTCP(ctx context.Context, host string, port uint16) error {
	for i := range uint16(2) {
		ln, err := netx.ListenTCP(ctx, host, port+i)
		if err != nil {
			return fmt.Errorf("listen tcp socket[%d] failed", i)
		}
		closeQuiet(ln)
	}
	return nil
}
