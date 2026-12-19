package app

import (
	"crypto/tls"
	"fmt"
	"net"
	"strconv"
	"testing"
	"time"

	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
)

const (
	// rtmpStatusQuiet 是等 publish、play 回 onStatus 之后再多收一会儿消息的静默时长。
	rtmpStatusQuiet = 300 * time.Millisecond

	// rtmpTestApp 是这些用例推流、播放用的应用名，和 rtmpwire 里 connect 用的默认应用一致。
	rtmpTestApp = "live"
)

// rtmpConf 写一份把 rtmp.port、rtmp.sslport 指到给定端口、HTTP 监听在 httpPort 上的配置，返回路径。
func rtmpConf(t *testing.T, httpPort, rtmpPort, sslPort int) string {
	t.Helper()
	extra := map[string]string{"[rtmp]": fmt.Sprintf("port=%d\nsslport=%d", rtmpPort, sslPort)}
	return writeConf(t, t.TempDir(), extra, httpPort, 0)
}

// canDial 判断一个 TCP 端口现在能不能连上。
func canDial(port int) bool {
	c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), time.Second)
	if err != nil {
		return false
	}
	return c.Close() == nil
}

// publishTestStream 在新连上的会话里完成 connect、createStream、publish，再推一组真实的 H.264 加 AAC 包，
// 返回服务端有没有回 NetStream.Publish.Start。
func publishTestStream(s *w.Session, stream string) bool {
	s.Setup()
	s.SendCmd(0, w.CreateStreamCmd(2))
	s.Drain("createStream")
	s.SendCmd(w.MediaStream, w.PublishCmd(3, stream, rtmpTestApp))
	s.Drain("publish", w.Quiet(rtmpStatusQuiet), w.StopAfter(w.IsAnyStatus))
	s.Send(w.Msg{Type: w.TypeData, Stream: w.MediaStream, Payload: w.SetDataFrame(w.Metadata())}, 4)
	s.Send(w.Msg{Type: w.TypeVideo, Stream: w.MediaStream, Payload: w.H264Config()}, 7)
	s.Send(w.Msg{Type: w.TypeAudio, Stream: w.MediaStream, Payload: w.AACConfig()}, 6)
	s.Send(w.Msg{Type: w.TypeVideo, Stream: w.MediaStream, Payload: w.H264Key()}, 7)
	s.Send(w.Msg{Type: w.TypeAudio, Stream: w.MediaStream, Payload: w.AACFrame()}, 6)
	s.Send(w.Msg{Type: w.TypeVideo, Stream: w.MediaStream, Timestamp: 40, Payload: w.H264Inter()}, 7)
	s.Drain("media", w.Quiet(rtmpStatusQuiet))
	return s.Saw("NetStream.Publish.Start")
}

// playTestStream 在新连上的会话里完成 connect、createStream、play，返回服务端有没有回 NetStream.Play.Reset（找到了这路流）。
func playTestStream(s *w.Session, stream string) bool {
	s.Setup()
	s.SendCmd(0, w.CreateStreamCmd(2))
	s.Drain("createStream")
	s.SendCmd(w.MediaStream, w.PlayCmd(4, stream))
	s.Drain("play", w.Quiet(rtmpStatusQuiet), w.StopAfter(w.IsAnyStatus))
	return s.Saw("NetStream.Play.Reset")
}

// TestRTMPListeners rtmp.port 和 rtmp.sslport 同时开：在 TLS 端口上推流，流出现在 getMediaList 里（来源是 RTMP 推流），
// 明文端口和 TLS 端口上的播放连接都能播到它，说明两个端口共用一张流登记表。
// 允许超长：同一推流的两次播放和依次断开需要共用连接，按客户端操作顺序核对各步人数。
func TestRTMPListeners(t *testing.T) {
	hp, rp, sp := freePort(t), freePort(t), freePort(t)
	p := startProc(t, rtmpConf(t, hp, rp, sp), hp, 0)
	p.waitReady()
	p.eventually("RTMP 和 RTMPS 端口可连", func() bool { return canDial(rp) && canDial(sp) })
	tlsCfg := &tls.Config{InsecureSkipVerify: true} //nolint:gosec // 测试用自签名证书
	pub, err := w.DialTLS(net.JoinHostPort("127.0.0.1", strconv.Itoa(sp)), tlsCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pub.Close()
	if !publishTestStream(pub, "tls_push") || pub.Err() != nil {
		t.Fatalf("在 RTMPS 端口上推流没有收到 Publish.Start: err=%v\n%s", pub.Err(), p.out.String())
	}
	p.eventually("getMediaList 里出现 RTMPS 推上来的流", func() bool {
		list, _ := p.api("getMediaList", "&schema=rtmp&app="+rtmpTestApp+"&stream=tls_push")["data"].([]any)
		if len(list) != 1 {
			return false
		}
		entry, _ := list[0].(map[string]any)
		return entry["originTypeStr"] == "rtmp_push"
	})
	checkTLSReaders(p, 0)
	plain, err := w.Dial(net.JoinHostPort("127.0.0.1", strconv.Itoa(rp)))
	if err != nil {
		t.Fatal(err)
	}
	defer plain.Close()
	if !playTestStream(plain, "tls_push") || plain.Err() != nil {
		t.Errorf("明文端口上播不到 RTMPS 推上来的流: err=%v", plain.Err())
	}
	checkTLSReaders(p, 1)
	secure, err := w.DialTLS(net.JoinHostPort("127.0.0.1", strconv.Itoa(sp)), tlsCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer secure.Close()
	if !playTestStream(secure, "tls_push") || secure.Err() != nil {
		t.Errorf("RTMPS 端口上播不到流: err=%v", secure.Err())
	}
	checkTLSReaders(p, 2)
	plain.Close()
	checkTLSReaders(p, 1)
	secure.Close()
	checkTLSReaders(p, 0)
}

// checkTLSReaders 对同一路 TLS 推流观察明文和加密订阅的总人数，验证有观众时普通关流不会误断。
func checkTLSReaders(p *proc, want int) {
	p.t.Helper()
	const query = "&schema=rtmp&vhost=__defaultVhost__&app=live&stream=tls_push"
	p.eventually(fmt.Sprintf("观看人数达到 %d", want), func() bool {
		info := p.api("getMediaInfo", query)
		return info["readerCount"] == float64(want) && info["totalReaderCount"] == float64(want)
	})
	if want > 0 {
		if got := p.api("close_stream", query+"&force=0"); got["code"] != -1.0 || got["result"] != -1.0 {
			p.t.Fatalf("有观众时不应关流，得到 %v", got)
		}
	}
}

// TestRTMPPortInUseExits255 rtmp.port 被占用时启动失败，退出码 255，和 HTTP 端口被占用一样。
func TestRTMPPortInUseExits255(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := ln.Close(); err != nil {
			t.Error(err)
		}
	}()
	hp := freePort(t)
	p := startProc(t, rtmpConf(t, hp, ln.Addr().(*net.TCPAddr).Port, 0), hp, 0)
	if code := p.exitCode(); code != 255 {
		t.Errorf("退出码 = %d，期望 255\n%s", code, p.out.String())
	}
}

// TestRTMPSPortInUseExits255 rtmp.sslport 被占用时启动失败，退出码 255；已经打开的 rtmp.port 监听随进程退出释放。
func TestRTMPSPortInUseExits255(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := ln.Close(); err != nil {
			t.Error(err)
		}
	}()
	hp, rp := freePort(t), freePort(t)
	p := startProc(t, rtmpConf(t, hp, rp, ln.Addr().(*net.TCPAddr).Port), hp, 0)
	if code := p.exitCode(); code != 255 {
		t.Errorf("退出码 = %d，期望 255\n%s", code, p.out.String())
	}
}
