package rtspwire

import (
	"errors"
	"fmt"
	"net"
	"strings"
	"time"
)

// UDPSample 记录实际到达间隔和完整数据报，避免用宿主与容器的时钟差推断延迟。
type UDPSample struct {
	Elapsed time.Duration
	Data    []byte
}

// VideoUDP 在 PLAY 后持续接收视频，保留每个数据报边界，便于核对合并写的发送时机。
func VideoUDP(addr, path string, period time.Duration) ([]UDPSample, error) {
	p, err := NewPlayer(addr, "rtsp://"+addr+path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = p.Close() }() // 尽力清理：关闭播放控制连接
	sdp, base, err := p.Describe()
	if err != nil {
		return nil, err
	}
	_, video, ok := strings.Cut(sdp, "m=video")
	_, control, found := strings.Cut(video, "a=control:")
	if !ok || !found {
		return nil, fmt.Errorf("缺少视频轨道 %s", sdp)
	}
	track, _, _ := strings.Cut(control, "\r\n")
	if !strings.HasPrefix(track, "rtsp://") {
		track = strings.TrimSuffix(base, "/") + "/" + track
	}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }() // 尽力清理：停止接收媒体
	if err := p.SetupUDP(track, conn.LocalAddr().(*net.UDPAddr).Port); err != nil {
		return nil, err
	}
	if err := p.Play(base); err != nil {
		return nil, err
	}
	return captureUDP(conn, period)
}

// captureUDP 用单调时钟统计播放期间的到达时刻，超时只在实际收到过数据后才算观察结束。
func captureUDP(conn *net.UDPConn, period time.Duration) ([]UDPSample, error) {
	start := time.Now()
	if err := conn.SetReadDeadline(start.Add(period)); err != nil {
		return nil, err
	}
	var out []UDPSample
	buf := make([]byte, 65536)
	for {
		n, err := conn.Read(buf)
		var timeout net.Error
		if len(out) > 0 && errors.As(err, &timeout) && timeout.Timeout() {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		if n < 12 || buf[0]>>6 != 2 {
			return nil, fmt.Errorf("RTP 数据报无效 %x", buf[:n])
		}
		out = append(out, UDPSample{Elapsed: time.Since(start), Data: append([]byte(nil), buf[:n]...)})
	}
}
