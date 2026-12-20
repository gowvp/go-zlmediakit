package webrtc

import (
	"errors"
	"net"
	"strconv"

	"github.com/gowvp/go-zlmediakit/internal/netx"
	"github.com/gowvp/go-zlmediakit/internal/stat"
	"github.com/pion/turn/v5"
)

// turnRealm 是官方 Allocate 质询使用的固定认证域。
const turnRealm = "ZLM"

// listenTURN 在独立的 ICE 端口上处理 STUN 和 TURN。关闭 TURN 时保留匿名 Binding，拒绝分配。
// 允许超长：两个监听属于同一服务器，初始化失败时集中回收所有已绑定端口。
func listenTURN(host string, s Settings, stats *stat.Registry) (*turn.Server, error) {
	if s.IcePort == 0 && s.IceTCPPort == 0 {
		return nil, nil
	}
	generator, err := relayGenerator(host, s)
	if err != nil {
		return nil, err
	}
	cfg := turn.ServerConfig{Realm: turnRealm, AuthHandler: func(a *turn.RequestAttributes) (string, []byte, bool) {
		if !s.EnableTurn || a.Username != s.IceUfrag || a.Realm != turnRealm || s.IcePwd == "" || s.IceUfrag == "" {
			return "", nil, false
		}
		return a.Username, turn.GenerateAuthKey(a.Username, a.Realm, s.IcePwd), true
	}}
	var udp net.PacketConn
	var tcp net.Listener
	if s.IcePort != 0 {
		udp, err = net.ListenPacket("udp", net.JoinHostPort(host, strconv.Itoa(int(s.IcePort))))
		if err != nil {
			return nil, err
		}
		udp = netx.TrackPacket(udp, stats.Track(stat.UdpServer, stat.Socket))
		cfg.PacketConnConfigs = []turn.PacketConnConfig{{PacketConn: udp, RelayAddressGenerator: generator}}
	}
	if s.IceTCPPort != 0 {
		tcp, err = net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(int(s.IceTCPPort))))
		if err == nil {
			tcp = netx.TrackListener(tcp, nil, stats)
			cfg.ListenerConfigs = []turn.ListenerConfig{{Listener: tcp, RelayAddressGenerator: generator}}
		}
	}
	if err == nil {
		var server *turn.Server
		server, err = turn.NewServer(cfg)
		if err == nil {
			return server, nil
		}
	}
	if udp != nil {
		err = errors.Join(err, udp.Close())
	}
	if tcp != nil {
		err = errors.Join(err, tcp.Close())
	}
	return nil, err
}

// relayGenerator 让分配端口遵守 rtc.port_range，显式外网地址只用于告知客户端。
func relayGenerator(host string, s Settings) (turn.RelayAddressGenerator, error) {
	ip := net.ParseIP(host)
	if ips := s.ResolveExternIPs(); len(ips) > 0 {
		ip = net.ParseIP(ips[0])
		if ip == nil {
			return nil, errors.New("无效的 TURN 对外地址")
		}
	}
	if ip == nil || ip.IsUnspecified() {
		addrs, err := net.InterfaceAddrs()
		if err != nil {
			return nil, err
		}
		ip = net.IPv4(127, 0, 0, 1)
		for _, addr := range addrs {
			if a, ok := addr.(*net.IPNet); ok && a.IP.To4() != nil && a.IP.IsGlobalUnicast() {
				ip = a.IP
				break
			}
		}
	}
	if host == "" {
		host = "0.0.0.0"
	}
	if lo, hi := s.PortRangeBounds(); lo != 0 && hi != 0 {
		return &turn.RelayAddressGeneratorPortRange{RelayAddress: ip, Address: host, MinPort: lo, MaxPort: hi}, nil
	}
	return &turn.RelayAddressGeneratorStatic{RelayAddress: ip, Address: host}, nil
}
