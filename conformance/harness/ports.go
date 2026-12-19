package harness

import (
	"errors"
	"fmt"
	"net"
	"sort"
)

// ErrPortUnavailable 表示当前端口块无法绑定或 docker 映射失败，ReservePorts 应换块重试。
var ErrPortUnavailable = errors.New("端口被占用")

// Ports 描述一次对照测试实例占用的宿主机端口布局，与 config.ini 覆盖项一一对应；
// 只有 Shell 例外：它在 Docker 里总是被映射，但只有用例要求（StartOptions.EnableShell）时才写进 config.ini，
// 其余用例里 shell.port 保持默认的 0，已有金样不受影响。
type Ports struct {
	HTTP               int
	HTTPS              int
	RTMP               int
	RTSP               int
	RTPProxy           int
	Shell              int
	RTPProxyRangeStart int
	RTPProxyRangeEnd   int
	RTCUDP             int
	RTCTCP             int
	RTCPortRangeStart  int
	RTCPortRangeEnd    int
	SRT                int
	BlockOffset        int
}

// All 返回块内实际占用的全部端口，去重后升序排列，供探针与断言使用。
func (p Ports) All() []int {
	seen := make(map[int]struct{})
	add := func(n int) { seen[n] = struct{}{} }
	add(p.HTTP)
	add(p.HTTPS)
	add(p.RTMP)
	add(p.RTSP)
	add(p.RTPProxy)
	add(p.Shell)
	for i := p.RTPProxyRangeStart; i <= p.RTPProxyRangeEnd; i++ {
		add(i)
	}
	add(p.RTCUDP)
	for i := p.RTCPortRangeStart; i <= p.RTCPortRangeEnd; i++ {
		add(i)
	}
	add(p.SRT)
	out := make([]int, 0, len(seen))
	for n := range seen {
		out = append(out, n)
	}
	sort.Ints(out)
	return out
}

// blockAt 按环形块索引计算端口布局，与历史块内偏移一致。
func blockAt(offset int) Ports {
	base := PortRangeStart + offset*PortBlockSize
	rtpProxyStart := base + 10
	rtcRangeStart := base + 60
	return Ports{
		BlockOffset:        offset,
		HTTP:               base,
		HTTPS:              base + 1,
		RTMP:               base + 2,
		RTSP:               base + 3,
		RTPProxy:           base + 4,
		Shell:              base + 5,
		RTPProxyRangeStart: rtpProxyStart,
		RTPProxyRangeEnd:   rtpProxyStart + RtpProxyPortSpan - 1,
		RTCUDP:             base + 50,
		RTCTCP:             base + 50,
		RTCPortRangeStart:  rtcRangeStart,
		RTCPortRangeEnd:    rtcRangeStart + RTCPortSpan - 1,
		SRT:                base + 100,
	}
}

// AllocatePorts 仅分配并探针空闲块，不调用 bind，供单元测试使用。
func AllocatePorts() (Ports, error) {
	return ReservePorts(func(Ports) error { return nil })
}

// ReservePorts 在进程级锁下环形尝试端口块，选中空闲块后持久化偏移再 bind。
func ReservePorts(bind func(Ports) error) (Ports, error) {
	return reservePortsWith(probeBlock, bind)
}

// reservePortsWith 获取端口锁后从持久化偏移出发尝试分配，便于单元测试注入 probe。
func reservePortsWith(probe func(Ports) bool, bind func(Ports) error) (p Ports, err error) {
	release, err := acquirePortLock()
	if err != nil {
		return Ports{}, err
	}
	defer func() {
		if rerr := release(); rerr != nil {
			if err == nil {
				err = fmt.Errorf("释放端口锁: %w", rerr)
			} else {
				err = errors.Join(err, fmt.Errorf("释放端口锁: %w", rerr))
			}
		}
	}()
	start, err := readBlockOffset()
	if err != nil {
		return Ports{}, err
	}
	return reservePortsFromOffset(start, probe, bind)
}

// reservePortsFromOffset 在已持锁的前提下扫描至多一整圈块：probe 失败只跳过，bind 单独计次。
func reservePortsFromOffset(start int, probe func(Ports) bool, bind func(Ports) error) (Ports, error) {
	var lastBindErr error
	bindTries := 0
	for scan := 0; scan < portBlockCount; scan++ {
		offset := (start + scan) % portBlockCount
		candidate := blockAt(offset)
		if !probe(candidate) {
			continue
		}
		if werr := writeBlockOffset((offset + 1) % portBlockCount); werr != nil {
			return Ports{}, werr
		}
		bindErr := bind(candidate)
		bindTries++
		if bindErr == nil {
			return candidate, nil
		}
		lastBindErr = bindErr
		if !errors.Is(bindErr, ErrPortUnavailable) {
			return Ports{}, bindErr
		}
		if bindTries >= PortReserveMaxTries {
			return Ports{}, fmt.Errorf("在 %d 次尝试内未能分配端口块: %w", PortReserveMaxTries, lastBindErr)
		}
	}
	if lastBindErr != nil {
		return Ports{}, fmt.Errorf("在 %d 次尝试内未能分配端口块: %w", bindTries, lastBindErr)
	}
	return Ports{}, fmt.Errorf("在 %d 个块里没有找到空闲端口块", portBlockCount)
}

// probeBlock 判断端口块内每个去重端口在 TCP/UDP 上均可绑定。
func probeBlock(p Ports) bool {
	for _, port := range p.All() {
		if err := probePortFree(port); err != nil {
			return false
		}
	}
	return true
}

// probePortFree 在 0.0.0.0 上同时探测 TCP 与 UDP 是否可绑定。
func probePortFree(port int) error {
	if err := probeTCP(port); err != nil {
		return err
	}
	return probeUDP(port)
}

// probeTCP 尝试监听 TCP 端口并在成功后关闭监听器。
func probeTCP(port int) error {
	addr := fmt.Sprintf("0.0.0.0:%d", port)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("TCP %d: %w", port, err)
	}
	if err := ln.Close(); err != nil {
		return fmt.Errorf("关闭 TCP 探针 %d: %w", port, err)
	}
	return nil
}

// probeUDP 尝试绑定 UDP 端口并在成功后关闭套接字。
func probeUDP(port int) error {
	addr := fmt.Sprintf("0.0.0.0:%d", port)
	pc, err := net.ListenPacket("udp", addr)
	if err != nil {
		return fmt.Errorf("UDP %d: %w", port, err)
	}
	if err := pc.Close(); err != nil {
		return fmt.Errorf("关闭 UDP 探针 %d: %w", port, err)
	}
	return nil
}
