package rtpserver

import (
	"net"
	"sync"
	"testing"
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
