package conformance

import (
	"errors"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
)

// TestMulticastSetup 在本地以 TTL 0 隔离流量，用三路双轨轮流借两个地址，核实关闭后的复用。
func TestMulticastSetup(t *testing.T) {
	harness.RequireFFmpeg(t)
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "通过回环发布三路媒体并协商组播", Start: harness.StartOptions{
		ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("multicast", "udpTTL", "0")},
	}})
	c.Doc("双轨地址分配和回收", func(s harness.Server) (any, error) {
		set := shellAPI(t, s, "setServerConfig", "multicast.addrMin", "239.23.7.1", "multicast.addrMax", "239.23.7.2")
		if set["code"] != float64(0) {
			return nil, fmt.Errorf("组播配置更新失败 %v", set)
		}
		addr := harness.ServerAddr(s, s.Ports().RTSP)
		var shared [2]int
		var result []string
		for _, stream := range []string{"groupa", "groupb", "groupc"} {
			raw := "rtsp://" + addr + "/live/" + stream
			p, err := harness.PushRTSP(t.Context(), raw, harness.StreamSpec{Video: "h264", Audio: "aac", FPS: 15}, "tcp")
			if err != nil {
				return nil, err
			}
			t.Cleanup(func() {
				_ = p.Stop() // 尽力清理：停止本用例启动的推流端
			})
			if ok, tracks := waitMediaInfoTracks(s, stream); !ok || len(tracks) != 2 {
				return nil, fmt.Errorf("双轨推流失败 %s", p.Logs())
			}
			result = append(result, multicastSetup(t, addr, raw, &shared)...)
		}
		return result, nil
	})
}

// 允许超长：在同一条连接上按顺序核对两条轨道、PLAY 和关闭结果。
// multicastSetup 保留各轨道的控制结果，先显式 TEARDOWN 再断开，避免下一路仍占着原地址。
func multicastSetup(t *testing.T, addr, raw string, shared *[2]int) []string {
	t.Helper()
	client, err := rtspwire.Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = client.Close() // 尽力清理：断开控制连接
	}()
	var session string
	var result []string
	var ports []int
	for i, method := range []string{"DESCRIBE", "SETUP", "SETUP", "PLAY", "TEARDOWN"} {
		uri := raw
		var headers [][2]string
		if session != "" {
			headers = append(headers, [2]string{"Session", session})
		}
		if method == "SETUP" {
			uri += fmt.Sprintf("/streamid=%d", i-1)
			headers = append(headers, [2]string{"Transport", "RTP/AVP;multicast"})
		}
		if err := client.Write(rtspwire.Request(method, uri, i+1, headers, "")); err != nil {
			t.Fatal(err)
		}
		// 官方版组播从 SETUP 就开始发包。RtspSession.cpp:963 跳过读者，PLAY 没有响应。
		if method == "PLAY" {
			r, err := client.ReadResponse(300 * time.Millisecond)
			var timeout net.Error
			if !errors.As(err, &timeout) || !timeout.Timeout() {
				t.Fatalf("组播 PLAY 期望无回复，实际 %v %+v", err, r)
			}
			result = append(result, "PLAY 无回复")
			continue
		}
		r, err := client.ReadResponse(3 * time.Second)
		if err != nil || r.Status != 200 {
			t.Fatalf("%s 异常 %v %+v", method, err, r)
		}
		if id, ok := r.Header("Session"); ok {
			session, _, _ = strings.Cut(id, ";")
		}
		if method == "DESCRIBE" && (!strings.Contains(r.Body, "m=video") || !strings.Contains(r.Body, "m=audio")) {
			t.Fatalf("缺少音视频轨道 %s", r.Body)
		}
		if method == "SETUP" {
			value, ok := r.Header("Transport")
			if !ok {
				t.Fatal("SETUP 缺少 Transport 头")
			}
			line, port := multicastHeader(t, value, &shared[i-1])
			result = append(result, line)
			ports = append(ports, port)
		}
	}
	if ports[0] == ports[1] {
		t.Fatal("音视频占用了同一个端口")
	}
	return result
}

// multicastHeader 保留协议、顺序、目的地址和 TTL。源 IP 随容器网卡变化，端口、SSRC 每次不同，先校验再归一化。
func multicastHeader(t *testing.T, raw string, shared *int) (string, int) {
	t.Helper()
	t.Log(raw)
	re := regexp.MustCompile(`^RTP/AVP;multicast;destination=([0-9.]+);source=([0-9.]+);port=([0-9]+)-([0-9]+);ttl=0;ssrc=([A-F0-9]{8})$`)
	m := re.FindStringSubmatch(raw)
	if m == nil || net.ParseIP(m[2]) == nil {
		t.Fatalf("组播响应头不符 %s", raw)
	}
	a, err := strconv.Atoi(m[3])
	b, err2 := strconv.Atoi(m[4])
	if err != nil || err2 != nil || a == 0 || a > 65535 || b == 0 || b > 65535 {
		t.Fatalf("组播端口不合法 %s", raw)
	}
	// UDPServer.cpp:30 按本机地址与轨道号复用 RTCP，只有首次分配才取 RTP 端口加一。
	if *shared == 0 {
		*shared = a + 1
	}
	if b != *shared {
		t.Fatalf("RTCP 端口 %d，应复用 %d", b, *shared)
	}
	return re.ReplaceAllString(raw, "RTP/AVP;multicast;destination=$1;source=<ip>;port=<rtp>-<rtcp>;ttl=0;ssrc=<ssrc>"), a
}
