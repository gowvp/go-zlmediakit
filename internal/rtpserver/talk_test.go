package rtpserver

import (
	"net"
	"sync"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// TestTalkUDPRelease 让目标关闭和两路对讲同时退出，验证端口只归还一次且旧通道不会再开放。
func TestTalkUDPRelease(t *testing.T) {
	pool := newPortPool("39000-43000")
	pair, err := makeSockPair(t.Context(), pool, "127.0.0.1", false)
	if err != nil {
		t.Fatal(err)
	}
	p := new(Process)
	p.BindTalkUDP(pair.rtp, &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 10000})
	talk := p.TalkTransport()
	if !talk.Acquire() || !talk.Acquire() {
		pair.release()
		t.Fatal("未取得目标连接")
	}
	addr := pair.rtp.LocalAddr().(*net.UDPAddr)
	var wg sync.WaitGroup
	wg.Go(talk.Release)
	wg.Go(talk.Release)
	wg.Go(func() {
		if !p.keepTalkUDP(pair) {
			pair.release()
		}
	})
	wg.Wait()
	if talk.Acquire() {
		t.Fatal("目标已关闭但仍能新增订阅")
	}
	conn, err := net.ListenUDP("udp4", addr)
	if err != nil {
		t.Fatal(err)
	}
	closeQuiet(conn)
}

// TestTalkReplacedSource 重建同名设备，保证旧会话收到下线通知，而且不能获取新连接。
func TestTalkReplacedSource(t *testing.T) {
	m, env := newManager(t, nil, nil)
	publish := func(ssrc uint32) *media.Source {
		port := open(t, m, Params{})
		sendUDP(t, port, psPackets(t, ssrc, 30))
		eventually(t, "设备发布", func() bool { return streamsOf(env, "live") == 5 })
		return env.Registry.Find("rtsp", testTuple.Vhost, testTuple.App, testTuple.Stream)
	}
	src := publish(130)
	first := ProcessForSource(src)
	if first == nil || first.TalkTransport() == nil {
		t.Fatal("不能取得首个设备的对讲连接")
	}
	if !m.Close(testTuple) {
		t.Fatal("关闭设备失败")
	}
	next := ProcessForSource(publish(131))
	if next == nil || next == first || ProcessForSource(src) == next {
		t.Fatal("旧会话不能切换到同名新设备")
	}
	select {
	case <-first.Done():
	default:
		t.Fatal("旧设备下线后应唤醒只发话的会话")
	}
	if first.TalkTransport().Acquire() {
		first.TalkTransport().Release()
		t.Fatal("旧设备仍允许回传")
	}
}
