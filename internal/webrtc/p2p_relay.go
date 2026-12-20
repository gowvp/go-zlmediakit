package webrtc

import (
	"encoding/binary"
	"net"

	"github.com/pion/stun/v3"
	"github.com/pion/transport/v5"
	"github.com/pion/transport/v5/stdnet"
	pion "github.com/pion/webrtc/v4"
)

// relayNetwork 只为当前连接提供 UDP 入口，避免修改共享监听和其他房间的网络行为。
type relayNetwork struct {
	transport.Net
	room *roomICE
}

// prepareRelayNetwork 在创建连接前安装网络适配，收到房间应答后才知道本端是否有 TURN。
func (r *roomICE) prepareRelayNetwork(se *pion.SettingEngine) error {
	network, err := stdnet.NewNet()
	if err != nil {
		return err
	}
	se.SetNet(&relayNetwork{Net: network, room: r})
	return nil
}

// ListenUDP 只在本端没有中继且必须走对端中继时检查探测，其他连接使用原始套接字。
func (n *relayNetwork) ListenUDP(network string, local *net.UDPAddr) (transport.UDPConn, error) {
	conn, err := n.Net.ListenUDP(network, local)
	if err != nil || !n.room.remoteOnly {
		return conn, err
	}
	return &relayUDP{UDPConn: conn, room: n.room}, nil
}

type relayUDP struct {
	transport.UDPConn
	room *roomICE
}

// ReadFrom 阻止 Pion 通过直连探测自动生成更高优先级的反射候选。
// 仅按信令确认的中继地址和端口接受 Binding 请求，响应和媒体交给 Pion 正常验证。每包 O(1)。
func (c *relayUDP) ReadFrom(buf []byte) (int, net.Addr, error) {
	for {
		n, addr, err := c.UDPConn.ReadFrom(buf)
		if err != nil || !stun.IsMessage(buf[:n]) || binary.BigEndian.Uint16(buf[:n]) != stun.BindingRequest.Value() {
			return n, addr, err
		}
		c.room.mu.Lock()
		allowed := c.room.relays[addr.String()]
		c.room.mu.Unlock()
		if allowed {
			return n, addr, nil
		}
	}
}
