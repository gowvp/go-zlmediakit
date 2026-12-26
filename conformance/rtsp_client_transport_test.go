package conformance

import (
	"crypto/tls"
	"fmt"
	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"strings"
	"testing"
)

// 允许超长：在同一个推流生命周期内验证两种证书和两个方向，确保每次关闭不影响原流。
// TestRTMPSProxyMedia 让被测 MediaServer 自己发起推拉，避免两边都是 Go 客户端。
func TestRTMPSProxyMedia(t *testing.T) {
	harness.RequireFFmpeg(t)
	s := harness.StartServer(t, harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("protocol", "continue_push_ms", "0")}})
	_, cam := proxyCamera(t, s, "rtmp")
	for _, expired := range []bool{false, true} {
		v := uint16(tls.VersionTLS13)
		if expired {
			v = tls.VersionTLS12
		}
		addr := certificateRelay(t, harness.ServerAddr(s, s.Ports().RTMP), &tls.Config{Certificates: []tls.Certificate{relayCert(t, expired)}, MinVersion: v, MaxVersion: v})
		if s.Target() == harness.TargetOracle {
			addr = strings.Replace(addr, "127.0.0.1:", "host.docker.internal:", 1)
		}
		for _, push := range []bool{false, true} {
			dst := fmt.Sprintf("secure%t%t", expired, push)
			t.Run(dst, func(t *testing.T) {
				endpoint := "rtmps://" + addr + "/live/"
				add, del := "addStreamProxy", "delStreamProxy"
				args := []string{"stream", dst, "url", endpoint + "camerartmp?token=ok%2B123"}
				if push {
					add, del = pusherAdd, pusherDel
					args = []string{"schema", "rtmp", "stream", "camerartmp", "dst_url", endpoint + dst + "?token=ok%2B456"}
				}
				args = append(args, "vhost", pusherVhost, "app", "live", "retry_count", "0", "timeout_sec", "3")
				res := shellAPI(t, s, add, args...)
				data, _ := res["data"].(map[string]any)
				key, _ := data["key"].(string)
				t.Logf("%s TLS %x 过期异名 %t 结果 %v", add, v, expired, res)
				if res["code"] != float64(0) || key == "" {
					t.Fatal("未建立代理")
				}
				shellWaitFor(t, "上线", func() bool { return streamOnline(s, dst) })
				decodeRelay(t, 2, []string{"-rtsp_transport", "tcp", "-i", "rtsp://" + harness.ServerAddr(s, s.Ports().RTSP) + "/live/" + dst}, "")
				if r := shellAPI(t, s, del, "key", key); r["code"] != float64(0) {
					t.Fatal(r)
				}
				shellWaitFor(t, "注销", func() bool { return !streamOnline(s, dst) })
				if !streamOnline(s, "camerartmp") {
					t.Fatal("误关源")
				}
			})
		}
	}
	if err := cam.Stop(); err != nil {
		t.Fatal(err)
	}
}

// 允许超长：三种请求共用同一摄像头，依次核对结果与资源回收。
// TestRTSPProxyTransport 对同一个 TCP 来源比较省略参数、默认值和显式 UDP，检查失败是否留键。
func TestRTSPProxyTransport(t *testing.T) {
	harness.RequireFFmpeg(t)
	s := harness.StartServer(t, harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("rtsp", "rtpTransportType", "0"), hlsOverlay("protocol", "continue_push_ms", "0")}})
	raw, cam := proxyCamera(t, s, "rtsp")
	for _, typ := range []string{"", "0", "1"} {
		name := "transp" + typ
		key := pusherVhost + "/live/" + name
		args := []string{"vhost", pusherVhost, "app", "live", "stream", name, "url", raw, "retry_count", "0", "timeout_sec", "3"}
		if typ != "" {
			args = append(args, "rtp_type", typ)
		}
		r := shellAPI(t, s, "addStreamProxy", args...)
		t.Logf("rtp_type=%q => %v", typ, r)
		if r["code"] == float64(0) {
			shellWaitFor(t, "上线", func() bool { return streamOnline(s, name) })
			probeLive(t, "rtsp://"+harness.ServerAddr(s, s.Ports().RTSP)+"/live/"+name, "tcp")
			if del := shellAPI(t, s, "delStreamProxy", "key", key); del["code"] != float64(0) {
				t.Fatal(del)
			}
			shellWaitFor(t, "下线", func() bool { return !streamOnline(s, name) })
		}
		info := shellAPI(t, s, "getProxyInfo", "key", key)
		t.Logf("回收后 %q 代理信息 %v", typ, info)
		if info["code"] != float64(-500) {
			t.Error("代理仍存在")
		}
		if typ == "1" {
			if r["code"] != float64(-1) || r["msg"] != "SETUP:461 Unsupported transport" {
				t.Error("UDP 请求未返回 461")
			}
		} else if r["code"] != float64(0) {
			t.Error("默认 TCP 请求失败")
		}
	}
	if err := cam.Stop(); err != nil {
		t.Fatal(err)
	}
}

// TestRTSPProxyUDP 输入和播放选 RTMP，只有代理内部协商 RTSP，排除 Docker 的外部 UDP 端口映射影响。
func TestRTSPProxyUDP(t *testing.T) {
	harness.RequireFFmpeg(t)
	s := harness.StartServer(t, harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("rtsp", "rtpTransportType", "1"), hlsOverlay("protocol", "continue_push_ms", "0")}})
	_, cam := proxyCamera(t, s, "rtmp")
	shellWaitFor(t, "等转出 RTSP 上线", func() bool {
		return shellAPI(t, s, "getMediaInfo", "schema", "rtsp", "vhost", pusherVhost, "app", "live", "stream", "camerartmp")["code"] == float64(0)
	})
	url := "rtsp://" + harness.ServerAddr(s, s.Ports().RTSP) + "/live/camerartmp"
	r := shellAPI(t, s, "addStreamProxy", "vhost", pusherVhost, "app", "live", "stream", "udp105", "url", url, "rtp_type", "1", "retry_count", "0", "timeout_sec", "5")
	t.Logf("UDP 请求 %v", r)
	if r["code"] != float64(0) {
		t.Fatal("无法拉流")
	}
	shellWaitFor(t, "代理上线", func() bool { return streamOnline(s, "udp105") })
	decodeRelay(t, 2, []string{"-i", "rtmp://" + harness.ServerAddr(s, s.Ports().RTMP) + "/live/udp105"}, "")
	del := shellAPI(t, s, "delStreamProxy", "key", pusherVhost+"/live/udp105")
	if del["code"] != float64(0) {
		t.Fatal(del)
	}
	shellWaitFor(t, "下线", func() bool { return !streamOnline(s, "udp105") })
	if err := cam.Stop(); err != nil {
		t.Fatal(err)
	}
}
