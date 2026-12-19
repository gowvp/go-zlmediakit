package rtsp

import (
	"errors"
	"net"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/proxy"
)

// pairAttempts 限制端口繁忙时的重试次数。
const pairAttempts = 32

// BindUDPPair 分配相邻的 RTP 和 RTCP 端口，偶数给 RTP，冲突时回收后再试。
func BindUDPPair(ip net.IP) (*net.UDPConn, *net.UDPConn, int, error) {
	for range pairAttempts {
		first, err := net.ListenUDP("udp", &net.UDPAddr{IP: ip})
		if err != nil {
			return nil, nil, 0, err
		}
		port := first.LocalAddr().(*net.UDPAddr).Port
		second, err := net.ListenUDP("udp", &net.UDPAddr{IP: ip, Port: port ^ 1})
		if err != nil {
			_ = first.Close() // 尽力清理：第二个端口已被占用
			continue
		}

		if port%2 != 0 {
			first, second = second, first
		}
		return first, second, port &^ 1, nil
	}
	return nil, nil, 0, errors.New("没有可用的 UDP 端口对")
}

// publishUDP 为单条轨道保存独立的 RTP、RTCP 端点，目标主机固定为控制连接的对端。
type publishUDP struct {
	sockets [2]*net.UDPConn
	remote  [2]net.UDPAddr
	counter *proxy.PushCounter
}

// close 同步释放两个端口，SETUP 中途失败时也会执行。
func (u *publishUDP) close() {
	for _, sock := range u.sockets {
		_ = sock.Close() // 尽力清理：控制会话已关闭
	}
}

// write 根据包类型选择端口，不向 UDP 对端发送 TCP 交织前缀。
func (u *publishUDP) write(index int, body []byte) error {
	sock := u.sockets[index]
	if err := sock.SetWriteDeadline(time.Now().Add(clientTimeout)); err != nil {
		return err
	}
	n, err := sock.WriteToUDP(body, &u.remote[index])
	u.counter.Add(n)
	return err
}
