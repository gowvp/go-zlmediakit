package rtpserver

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/netx"
	"github.com/gowvp/go-zlmediakit/internal/rtpserver/rtptest"
	"github.com/gowvp/go-zlmediakit/internal/stat"
)

// loopback 是测试里所有服务绑定的地址。
const loopback = "127.0.0.1"

// newMgr 创建测试用管理器，不需要环境时用。
func newMgr(t *testing.T, h *fakeHooks, kv map[string]string) *Manager {
	t.Helper()
	m := NewManager(newTestEnv(t, h, kv))
	t.Cleanup(m.CloseAll)
	return m
}

// newManager 创建测试用管理器并同时返回它的环境，需要查注册表或改时钟时用。
func newManager(t *testing.T, h *fakeHooks, kv map[string]string) (*Manager, *Env) {
	t.Helper()
	m := newMgr(t, h, kv)
	return m, m.env
}

// open 开一个 UDP 服务并返回端口。
func open(t *testing.T, m *Manager, p Params) uint16 {
	t.Helper()
	if p.LocalIP == "" {
		p.LocalIP = loopback
	}
	if p.Tuple.Stream == "" {
		p.Tuple = testTuple
	}
	port, err := m.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	return port
}

// sendUDP 把一批包通过 UDP 发给服务。
func sendUDP(t *testing.T, port uint16, pkts [][]byte) {
	t.Helper()
	c, err := net.Dial("udp", net.JoinHostPort(loopback, fmt.Sprint(port)))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, pk := range pkts {
		if _, err := c.Write(pk); err != nil {
			t.Fatal(err)
		}
	}
}

// tcpStream 把一批包加上长度前缀拼成 TCP 字节流。
func tcpStream(pkts [][]byte) []byte {
	var b []byte
	for _, p := range pkts {
		b = append(b, rtptest.TCPFrame(p)...)
	}
	return b
}

// streamsOf 返回某个流名在注册表里登记的协议数量。
func streamsOf(env *Env, stream string) int {
	return len(env.Registry.List("", media.DefaultVhost, "rtp", stream))
}

// TestUDPServerIngest 正常路径：随机端口收 UDP，流登记；listRtpServer 能看到；closeRtpServer 命中一次后不再命中。
func TestUDPServerIngest(t *testing.T) {
	m, env := newManager(t, nil, nil)
	port := open(t, m, Params{})
	if port == 0 || port%2 != 0 {
		t.Fatalf("随机端口应是非零偶数：%d", port)
	}
	sendUDP(t, port, psPackets(t, 0xABCD, 30))
	eventually(t, "流登记", func() bool { return streamsOf(env, "live") == 5 })
	list := m.List()
	if len(list) != 1 || list[0].Port != port || list[0].Tuple != testTuple || list[0].OnlyTrack != 0 || list[0].TCPMode != 0 {
		t.Fatalf("列表不对：%+v", list)
	}
	if proc := m.FindProcess(media.DefaultVhost, "rtp", "live"); proc == nil || proc.SockInfo().PeerIP != loopback {
		t.Fatal("应能按流找到收流对象，并带对端地址")
	}
	if !m.Close(testTuple) || m.Close(testTuple) {
		t.Fatal("第一次关闭应命中，第二次不命中")
	}
	if streamsOf(env, "live") != 0 {
		t.Fatal("关闭服务后流要注销")
	}
	if m.FindProcess(media.DefaultVhost, "rtp", "live") != nil {
		t.Fatal("关闭后找不到收流对象")
	}
}

// TestOpenDuplicate 同一个流标识不能重复开，错误和官方一致；关闭后端口可以立刻重用。
func TestOpenDuplicate(t *testing.T) {
	m := newMgr(t, nil, nil)
	port := open(t, m, Params{})
	if _, err := m.Open(Params{LocalIP: loopback, Tuple: testTuple}); !errors.Is(err, ErrExists) || err.Error() != "This stream already exists" {
		t.Fatalf("应报已存在：%v", err)
	}
	m.Close(testTuple)
	again, err := m.Open(Params{LocalIP: loopback, Tuple: testTuple, Port: port})
	if err != nil || again != port {
		t.Fatalf("关闭后应能在原端口重开：%v %d", err, again)
	}
}

// TestOpenPortInUse 指定端口被占用时失败，文字沿用官方的「创建rtp端口 ip:port 失败:原因」。
func TestOpenPortInUse(t *testing.T) {
	m := newMgr(t, nil, nil)
	port := open(t, m, Params{})
	other := media.MediaTuple{Vhost: media.DefaultVhost, App: "rtp", Stream: "other"}
	_, err := m.Open(Params{LocalIP: loopback, Tuple: other, Port: port})
	want := fmt.Sprintf("创建rtp端口 %s:%d 失败:address already in use", loopback, port)
	if err == nil || err.Error() != want {
		t.Fatalf("错误文字不对：%v", err)
	}
	if m.find(other) != nil {
		t.Fatal("失败的服务不能留在表里")
	}
	if _, err := m.Open(Params{LocalIP: loopback, Tuple: other, Port: port, ReusePort: true}); err != nil && !strings.Contains(err.Error(), "address already in use") {
		t.Fatalf("re_use_port 时的错误：%v", err)
	}
}

// TestSSRCFilter 配置了 SSRC 时只收匹配的包：同一个发送端先发错的再发对的，只有对的被统计；
// UpdateSSRC 改写配置，找不到服务时报错。
func TestSSRCFilter(t *testing.T) {
	m, env := newManager(t, nil, nil)
	port := open(t, m, Params{SSRC: 0x1111})
	bad, good := psPackets(t, 0x2222, 30), psPackets(t, 0x1111, 30)
	sendUDP(t, port, append(append([][]byte{}, bad...), good...))
	eventually(t, "匹配的包入流", func() bool { return streamsOf(env, "live") == 5 })
	want := 0
	for _, p := range good {
		want += len(p)
	}
	proc := m.FindProcess(media.DefaultVhost, "rtp", "live")
	eventually(t, "只统计匹配 SSRC 的字节", func() bool {
		proc.mu.Lock()
		defer proc.mu.Unlock()
		return proc.totalBytes == uint64(want)
	})
	eventually(t, "GB RTP counter is exact", func() bool {
		rows := env.Registry.Traffic.Snapshot().Data
		return len(rows) == 1 && rows[0].InboundBytes == uint64(want) && rows[0].OutboundBytes == 0
	})
	if err := m.UpdateSSRC(testTuple, 0x2222); err != nil || m.List()[0].SSRC != 0x2222 {
		t.Fatalf("SSRC 应已更新：%v %+v", err, m.List())
	}
	if err := m.UpdateSSRC(media.MediaTuple{Vhost: media.DefaultVhost, App: "rtp", Stream: "none"}, 1); !errors.Is(err, ErrServerNotFound) {
		t.Fatalf("应报找不到：%v", err)
	}
}

// TestTimeoutHook 超过 timeoutSec 没有数据：服务被移除并发出 on_rtp_server_timeout，参数是创建时的值。
func TestTimeoutHook(t *testing.T) {
	h := &fakeHooks{}
	clk := &fakeClock{t: time.Unix(1700000000, 0)}
	m, env := newManager(t, h, nil)
	env.Clock = clk.now
	port := open(t, m, Params{SSRC: 77, ReusePort: true, TCPMode: TCPModePassive})
	clk.advance(20 * time.Second)
	eventually(t, "超时事件", func() bool { h.mu.Lock(); defer h.mu.Unlock(); return len(h.timeouts) == 1 })
	h.mu.Lock()
	ev := h.timeouts[0]
	h.mu.Unlock()
	if ev.port != port || ev.tuple != testTuple || ev.tcpMode != 1 || !ev.reuse || ev.ssrc != 77 {
		t.Fatalf("超时事件参数不对：%+v", ev)
	}
	eventually(t, "服务移除", func() bool { return len(m.List()) == 0 })
}

// TestAuthRejectRemovesServer 鉴权被拒绝时整个服务被移除（官方：异常触发 onDetach）。
func TestAuthRejectRemovesServer(t *testing.T) {
	m := newMgr(t, &fakeHooks{rejectWith: "no"}, nil)
	port := open(t, m, Params{})
	c, err := net.Dial("udp", net.JoinHostPort(loopback, fmt.Sprint(port)))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	pkt := psPackets(t, 5, 3)[0]
	eventually(t, "服务被移除", func() bool {
		_, _ = c.Write(pkt) // 尽力清理：服务移除后端口关闭，写失败是预期的
		return len(m.List()) == 0
	})
}

// TestTCPPassive TCP 被动：同一个端口监听 TCP；连接上来送数据，流登记；连接断开后服务被移除（没有超时事件）。
func TestTCPPassive(t *testing.T) {
	h := &fakeHooks{}
	m, env := newManager(t, h, nil)
	port := open(t, m, Params{TCPMode: TCPModePassive})
	c, err := net.Dial("tcp", net.JoinHostPort(loopback, fmt.Sprint(port)))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	data := tcpStream(psPackets(t, 5, 30))
	for off := 0; off < len(data); off += 777 { // 故意用和包边界不对齐的写法
		if _, err := c.Write(data[off:min(off+777, len(data))]); err != nil {
			t.Fatal(err)
		}
	}
	eventually(t, "流登记", func() bool { return streamsOf(env, "live") == 5 })
	if got := env.Sessions.List(); len(got) != 1 || got[0].Kind != "RtpSession" {
		t.Fatalf("会话列表里应有一个 RtpSession：%+v", got)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	eventually(t, "断开后服务移除", func() bool { return len(m.List()) == 0 })
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.timeouts) != 0 {
		t.Fatal("连接断开不是超时，不发 on_rtp_server_timeout")
	}
}

// TestTCPRecoversAfterGarbage TCP 流里插入垃圾后能靠 SSRC 搜索恢复，后面的流继续出画面。
func TestTCPRecoversAfterGarbage(t *testing.T) {
	m, env := newManager(t, nil, nil)
	port := open(t, m, Params{TCPMode: TCPModePassive, SSRC: 5})
	c, err := net.Dial("tcp", net.JoinHostPort(loopback, fmt.Sprint(port)))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	pkts := psPackets(t, 5, 36)
	// 在中间塞入一段声称很长的垃圾长度前缀，使后续包全部错位
	good := tcpStream(pkts[:len(pkts)/3])
	rest := tcpStream(pkts[len(pkts)/3:])
	stream := append(append(good, 0xFF, 0xF0, 1, 2, 3, 4, 5), rest...)
	if _, err := c.Write(stream); err != nil {
		t.Fatal(err)
	}
	eventually(t, "恢复后登记", func() bool { return streamsOf(env, "live") == 5 })
}

// TestTCPIllegalConnection 连上来一直不发合法 RTP，超过 10 秒被断开。
func TestTCPIllegalConnection(t *testing.T) {
	sess := newSession(newTestEnv(t, nil, nil), false, testSock, testTuple, 0, TrackAll, nil)
	closed := make(chan struct{})
	sess.closeFn = func() { close(closed) }
	if sess.illegal() {
		t.Fatal("刚建立的连接不算非法")
	}
	clk := &fakeClock{t: time.Now().Add(illegalConnTimeout + time.Second)}
	sess.env = &Env{Config: sess.env.Config, Clock: clk.now}
	if !sess.illegal() {
		t.Fatal("10 秒后仍没有收流对象应判非法")
	}
	sess.shutdown()
	sess.shutdown()
	<-closed
}

// TestTCPActive TCP 主动：先开 UDP 端口，调用 Connect 用本端口连到对端，对端在这条连接上推流。
func TestTCPActive(t *testing.T) {
	m, env := newManager(t, nil, nil)
	port := open(t, m, Params{TCPMode: TCPModeActive})
	ln, err := net.Listen("tcp", net.JoinHostPort(loopback, "0"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err == nil {
			accepted <- c
		}
	}()
	dstPort := uint16(ln.Addr().(*net.TCPAddr).Port)
	if err := m.Connect(context.Background(), testTuple, loopback, dstPort); err != nil {
		t.Fatal(err)
	}
	c := <-accepted
	defer c.Close()
	if got := uint16(c.RemoteAddr().(*net.TCPAddr).Port); got != port {
		t.Fatalf("应从 RTP 端口发起连接：%d != %d", got, port)
	}
	if _, err := c.Write(tcpStream(psPackets(t, 5, 30))); err != nil {
		t.Fatal(err)
	}
	eventually(t, "流登记", func() bool { return streamsOf(env, "live") == 5 })
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	eventually(t, "断开后服务移除", func() bool { return len(m.List()) == 0 })
}

// TestConnectErrors 连接接口的错误：服务不存在、不是主动模式、对端拒绝连接（文字是 libuv 风格）。
func TestConnectErrors(t *testing.T) {
	m := newMgr(t, nil, nil)
	ctx := context.Background()
	if err := m.Connect(ctx, testTuple, loopback, 1); err == nil || err.Error() != "can not find the stream" {
		t.Fatalf("找不到服务：%v", err)
	}
	open(t, m, Params{})
	if err := m.Connect(ctx, testTuple, loopback, 1); !errors.Is(err, ErrNotActive) || err.Error() != "仅支持tcp主动模式" {
		t.Fatalf("非主动模式：%v", err)
	}
	m.Close(testTuple)
	open(t, m, Params{TCPMode: TCPModeActive})
	ln, err := net.Listen("tcp", net.JoinHostPort(loopback, "0"))
	if err != nil {
		t.Fatal(err)
	}
	dst := uint16(ln.Addr().(*net.TCPAddr).Port)
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	if err := m.Connect(ctx, testTuple, loopback, dst); err == nil || err.Error() != "connection refused" {
		t.Fatalf("拒绝连接的文字：%v", err)
	}
}

// TestMultiplexAndDefaultServer 多路复用和常驻服务：按对端区分；常驻服务没有流 ID，流名取 SSRC 的 8 位大写十六进制。
func TestMultiplexAndDefaultServer(t *testing.T) {
	m, env := newManager(t, nil, nil)
	port := open(t, m, Params{Multiplex: true, ReusePort: true})
	sendUDP(t, port, psPackets(t, 0xABCD, 30))
	// UDP 多路复用不使用流 ID，按 SSRC 命名
	eventually(t, "复用流登记", func() bool { return len(env.Registry.List("rtmp", media.DefaultVhost, "rtp", "0000ABCD")) == 1 })
	if got := env.Sessions.List(); len(got) != 1 || got[0].Kind != "RtpSession" || got[0].Proto != "udp" {
		t.Fatalf("应有一个 UDP 的 RtpSession：%+v", got)
	}

}

// TestDefaultServerStreamNaming 常驻服务按 SSRC 命名流。
func TestDefaultServerStreamNaming(t *testing.T) {
	m, env := newManager(t, nil, nil)
	pair, err := makeSockPair(context.Background(), m.pool, loopback, false)
	if err != nil {
		t.Fatal(err)
	}
	port := portOf(pair.rtp)
	pair.release()
	if err := m.StartDefault(loopback, port); err != nil {
		t.Fatal(err)
	}
	sendUDP(t, port, psPackets(t, 0xABCD, 30))
	eventually(t, "按 SSRC 命名", func() bool { return len(env.Registry.List("rtmp", media.DefaultVhost, "rtp", "0000ABCD")) == 1 })
	c, err := net.Dial("tcp", net.JoinHostPort(loopback, fmt.Sprint(port)))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Write(tcpStream(psPackets(t, 0xBEEF, 30))); err != nil {
		t.Fatal(err)
	}
	eventually(t, "TCP 也按 SSRC 命名", func() bool { return len(env.Registry.List("rtmp", media.DefaultVhost, "rtp", "0000BEEF")) == 1 })
	m.CloseAll()
	eventually(t, "全部注销", func() bool { return len(env.Registry.List("", "", "", "")) == 0 })
}

// TestRTCPReceiverReport 收流满 5 秒后回 RTCP RR：发到发送端 RTP 端口加 1；之后 5 秒内不再回。
func TestRTCPReceiverReport(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1700000000, 0)}
	m, env := newManager(t, nil, nil)
	env.Clock = clk.now
	port := open(t, m, Params{})
	rtpC, rtcpC := listenPair(t)
	clk.advance(6 * time.Second)
	if _, err := rtpC.WriteTo(psPackets(t, 5, 3)[0], &net.UDPAddr{IP: net.ParseIP(loopback), Port: int(port)}); err != nil {
		t.Fatal(err)
	}
	if err := rtcpC.SetReadDeadline(time.Now().Add(waitLimit)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 1500)
	n, _, err := rtcpC.ReadFrom(buf)
	if err != nil || n < 8 || buf[1] != 201 {
		t.Fatalf("应收到 RR：%d %v", n, err)
	}
}

// listenPair 找一对相邻的 UDP 端口，模拟发送端的 RTP 和 RTCP 套接字。
func listenPair(t *testing.T) (net.PacketConn, net.PacketConn) {
	t.Helper()
	for range 50 {
		a, err := net.ListenPacket("udp", net.JoinHostPort(loopback, "0"))
		if err != nil {
			t.Fatal(err)
		}
		p := a.LocalAddr().(*net.UDPAddr).Port
		b, err := net.ListenPacket("udp", net.JoinHostPort(loopback, fmt.Sprint(p+1)))
		if err == nil {
			t.Cleanup(func() { a.Close(); b.Close() })
			return a, b
		}
		a.Close()
	}
	t.Fatal("找不到相邻的两个端口")
	return nil, nil
}

// TestBoundPeerOnly 第一个合格包之后，其他对端地址的包被丢弃。
func TestBoundPeerOnly(t *testing.T) {
	m, env := newManager(t, nil, nil)
	port := open(t, m, Params{})
	first := psPackets(t, 5, 30)
	c1, err := net.Dial("udp", net.JoinHostPort(loopback, fmt.Sprint(port)))
	if err != nil {
		t.Fatal(err)
	}
	defer c1.Close()
	if _, err := c1.Write(first[0]); err != nil {
		t.Fatal(err)
	}
	eventually(t, "绑定对端", func() bool {
		p := m.FindProcess(media.DefaultVhost, "rtp", "live")
		return m.find(testTuple).Process().SockInfo() != nil && p == nil || p != nil
	})
	sendUDP(t, port, first[1:]) // 来自另一个本地端口
	for _, pk := range first[1:] {
		if _, err := c1.Write(pk); err != nil {
			t.Fatal(err)
		}
	}
	eventually(t, "登记", func() bool { return streamsOf(env, "live") == 5 })
	if got := m.find(testTuple).Process().SockInfo(); got == nil || got.PeerPort != uint16(c1.LocalAddr().(*net.UDPAddr).Port) {
		t.Fatalf("对端应是第一个发包的地址：%+v", got)
	}
}

// TestConcurrentOpenClose 并发开关：同一个流 ID 只有一个能成功，所有资源最终释放（-race 下运行）。
func TestConcurrentOpenClose(t *testing.T) {
	m := newMgr(t, nil, nil)
	var wg sync.WaitGroup
	var ok, exists int32
	var mu sync.Mutex
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := m.Open(Params{LocalIP: loopback, Tuple: testTuple})
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				ok++
			} else if errors.Is(err, ErrExists) {
				exists++
			}
		}()
	}
	wg.Wait()
	if ok != 1 || exists != 15 {
		t.Fatalf("应只有一个成功：ok=%d exists=%d", ok, exists)
	}
	if !m.Close(testTuple) {
		t.Fatal("应能关闭")
	}
}

// TestPortPool 端口池：按范围生成偶数对，取完报错，归还后可再取；范围写错时用默认范围。
func TestPortPool(t *testing.T) {
	p := newPortPool("30000-30007")
	got := map[uint16]bool{}
	for range 3 {
		pos, err := p.get()
		if err != nil {
			t.Fatal(err)
		}
		got[2*pos] = true
	}
	if !got[30000] || !got[30002] || !got[30004] {
		t.Fatalf("端口对不对：%v", got)
	}
	if _, err := p.get(); !errors.Is(err, ErrNoPort) {
		t.Fatalf("应取空：%v", err)
	}
	p.put(15000)
	if pos, err := p.get(); err != nil || pos != 15000 {
		t.Fatalf("归还后可取：%d %v", pos, err)
	}
	def := newPortPool("garbage")
	if len(def.free) != (defaultPortMax/2)-((defaultPortMin+1)/2) {
		t.Fatalf("默认范围大小不对：%d", len(def.free))
	}
	if slices.Contains(newPortPool("30000").free, 0) || len(newPortPool("30000").free) == 0 {
		t.Fatal("只有下限时上限用默认值")
	}
}

// TestOpenNoPortLeft 端口池耗尽时 openRtpServer 失败，错误和官方一致。
func TestOpenNoPortLeft(t *testing.T) {
	m := newMgr(t, nil, nil)
	m.pool = newPortPool("30000-30001")
	if _, err := m.Open(Params{LocalIP: loopback, Tuple: testTuple}); err == nil || err.Error() != "none reserved port in pool" {
		t.Fatalf("应报端口池已空：%v", err)
	}
}

// TestActiveNeedsStream TCP 主动模式没有流 ID 时启动失败。
func TestActiveNeedsStream(t *testing.T) {
	m := newMgr(t, nil, nil)
	_, err := newServer(m.env, m.pool, Params{LocalIP: loopback, TCPMode: TCPModeActive})
	if !errors.Is(err, ErrActiveNeedStream) {
		t.Fatalf("应报必须指定流 id：%v", err)
	}
}

// TestSSRCAccessors 各种模式下 SSRC 的读写规则：多路复用且没有 TCP 时永远是 0。
func TestSSRCAccessors(t *testing.T) {
	m := newMgr(t, nil, nil)
	udpOnly := media.MediaTuple{Vhost: media.DefaultVhost, App: "rtp", Stream: "mux"}
	open(t, m, Params{Tuple: udpOnly, Multiplex: true, ReusePort: true, SSRC: 9})
	if err := m.UpdateSSRC(udpOnly, 10); err != nil {
		t.Fatal(err)
	}
	for _, i := range m.List() {
		if i.SSRC != 0 {
			t.Fatalf("多路复用且无 TCP 时 SSRC 恒为 0：%+v", i)
		}
	}
}

// TestStatisticRTP 检查单路收流的 RTP、RTCP 共用一个服务，重复创建和关闭不能多算或少算。
func TestStatisticRTP(t *testing.T) {
	m, env := newManager(t, nil, nil)
	stats := stat.NewRegistry()
	env.Sessions.Stats = stats
	open(t, m, Params{})
	if _, err := m.Open(Params{LocalIP: loopback, Tuple: testTuple}); !errors.Is(err, ErrExists) {
		t.Fatal(err)
	}
	got := stats.Snapshot()
	if got[stat.UdpServer] != 1 || got[stat.Socket] != 2 {
		t.Error(got)
	}
	if !m.Close(testTuple) || m.Close(testTuple) {
		t.Error("收流服务只应关闭一次")
	}
	got = stats.Snapshot()
	if got[stat.UdpServer] != 0 || got[stat.Socket] != 0 {
		t.Error(got)
	}
}

// TestSingleRTCPConflict 只占住 RTCP 端口，确认单路收流不能绕过配对检查，失败后也不会留下 RTP 监听。
func TestSingleRTCPConflict(t *testing.T) {
	m := newMgr(t, nil, nil)
	rtp, rtcp := listenPair(t)
	p := Params{LocalIP: loopback, Port: portOf(rtp), Tuple: testTuple}
	if err := rtp.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Open(p); err == nil || !strings.Contains(err.Error(), "创建rtcp端口") {
		t.Fatalf("未拒绝 RTCP 冲突：%v", err)
	}
	if err := rtcp.Close(); err != nil {
		t.Fatal(err)
	}
	if got := open(t, m, p); got != p.Port {
		t.Fatalf("释放后应在原端口 %d 重新启动，实际 %d", p.Port, got)
	}
}

// TestCloseBeforeTCPServe 固定在监听器创建后、Serve 接管前关闭，模拟后续 RTC 启动失败的清理时机。
func TestCloseBeforeTCPServe(t *testing.T) {
	ln, err := net.Listen("tcp4", net.JoinHostPort(loopback, "0"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close() // 尽力清理：断言失败时释放监听器
	s := &Server{tcpLn: ln, tcpSrv: netx.NewTCPServer(netx.NewRegistry(), netx.TCPOptions{}, nil)}
	s.Close()
	again, err := net.Listen("tcp4", ln.Addr().String())
	if err != nil {
		t.Fatalf("Serve 未接管的监听器没有释放：%v", err)
	}
	if err := again.Close(); err != nil {
		t.Fatal(err)
	}
}
