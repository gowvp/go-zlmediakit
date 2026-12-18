package hls

import (
	"net"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// testSock 是测试里用的播放会话连接信息。
var testSock = media.SockInfo{PeerIP: "10.0.0.2", PeerPort: 4000, LocalIP: "10.0.0.1", LocalPort: 80, Identifier: "sess-1"}

// newTestPlayer 为 live/s 创建播放会话，并接上 hls 流对象。
func newTestPlayer(te *testEnv, m *Media) *Player {
	p := NewPlayer(te.Env, media.MediaInfo{MediaTuple: tupleOf("live", "s"), Schema: schemaHLS}, testSock)
	p.SetMedia(m)
	return p
}

// TestPlayer_ReaderLifecycle 第一次取到索引或切片才算观看者（流的人数加一），之后不重复加；
// 结束时人数减一，累计流量和时长（最后一次使用减创建时间的整秒数）达到阈值就异步发 on_flow_report，且只发一次。
func TestPlayer_ReaderLifecycle(t *testing.T) {
	te := newTestEnv(t, nil)
	te.hooks.flowOver = true
	m := te.newRecorder(tupleOf("live", "s"), te.option()).media
	p := newTestPlayer(te, m)
	if m.src.ReaderCount() != 0 {
		t.Fatal("没取过数据不算观看者")
	}
	p.AddByteUsage(7)
	p.AddByteUsage(5)
	if m.src.ReaderCount() != 1 || len(m.Players()) != 1 {
		t.Fatalf("取过数据后应是 1 个观看者：%d", m.src.ReaderCount())
	}
	te.clock.advance(5*time.Second + 900*time.Millisecond)
	p.AddByteUsage(3)
	p.Release()
	p.Release()
	if m.src.ReaderCount() != 0 || len(m.Players()) != 0 {
		t.Fatal("结束后人数应减回 0")
	}
	eventually(t, "流量上报", func() bool { return te.hooks.flowCount() == 1 })
	call := te.hooks.flows[0]
	if call.total != 15 || call.duration != 5 || !call.isPlayer || call.info.Schema != schemaHLS || call.session.IP != "10.0.0.2" ||
		call.session.Port != 4000 || call.session.ID != "sess-1" {
		t.Fatalf("流量上报 %+v", call)
	}
}

// TestPlayer_BelowThreshold 流量没达到阈值时不上报；没有 Hook 对象时也不出错。
func TestPlayer_BelowThreshold(t *testing.T) {
	te := newTestEnv(t, nil)
	m := te.newRecorder(tupleOf("live", "s"), te.option()).media
	p := newTestPlayer(te, m)
	p.AddByteUsage(100)
	p.Release()
	if te.hooks.flowCount() != 0 {
		t.Fatal("没达到阈值不该上报")
	}

	te.Hooks = nil
	p = newTestPlayer(te, m)
	p.AddByteUsage(100)
	p.Release()
}

// TestPlayer_ReleaseWithoutReader 从没成为观看者的会话结束时什么也不做：不上报、不改人数。
func TestPlayer_ReleaseWithoutReader(t *testing.T) {
	te := newTestEnv(t, nil)
	te.hooks.flowOver = true
	m := te.newRecorder(tupleOf("live", "s"), te.option()).media
	p := newTestPlayer(te, m)
	p.Release()
	if te.hooks.flowCount() != 0 || m.src.ReaderCount() != 0 {
		t.Fatal("没当过观看者不该有任何动作")
	}
	lone := NewPlayer(te.Env, media.MediaInfo{}, testSock)
	lone.AddByteUsage(10)
	lone.Release()
	if lone.Media() != nil {
		t.Fatal("没有关联流的会话 Media 应为空")
	}
}

// TestPlayer_SourceGone 流被注销后，会话不再是观看者：结束时不上报、不再改人数；会话的 Media 变空。
func TestPlayer_SourceGone(t *testing.T) {
	te := newTestEnv(t, nil)
	te.hooks.flowOver = true
	rec := te.newRecorder(tupleOf("live", "s"), te.option())
	p := newTestPlayer(te, rec.media)
	p.AddByteUsage(10)
	rec.Close()
	if p.Media() != nil {
		t.Fatal("流关闭后会话的 Media 应为空")
	}
	p.Release()
	if te.hooks.flowCount() != 0 {
		t.Fatal("流没了之后结束的会话不该上报流量")
	}
}

// TestPlayer_AttachAfterClose 流已经关闭时，新会话取数据只记流量，不成为观看者。
func TestPlayer_AttachAfterClose(t *testing.T) {
	te := newTestEnv(t, nil)
	rec := te.newRecorder(tupleOf("live", "s"), te.option())
	rec.Close()
	p := newTestPlayer(te, rec.media)
	p.AddByteUsage(10)
	if rec.media.src.ReaderCount() != 0 {
		t.Fatal("已关闭的流不该有观看者")
	}
	p.Release()
}

// TestPlayer_Concurrent 多个会话并发取数据和结束（配 -race 检查数据竞争），最后人数回到 0。
func TestPlayer_Concurrent(t *testing.T) {
	te := newTestEnv(t, nil)
	te.hooks.flowOver = true
	m := te.newRecorder(tupleOf("live", "s"), te.option()).media
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			p := newTestPlayer(te, m)
			for range 50 {
				p.AddByteUsage(10)
				te.clock.advance(time.Millisecond)
			}
			p.Release()
		})
	}
	wg.Wait()
	if m.src.ReaderCount() != 0 || len(m.Players()) != 0 {
		t.Fatalf("并发结束后人数应为 0：%d", m.src.ReaderCount())
	}
	eventually(t, "8 个会话的流量上报", func() bool { return te.hooks.flowCount() == 8 })
}

// TestPlayerInfoPreservesSession 改写自上游门禁用例 test_hls_cookie_data 的第二项：成为观看者之后，
// 播放列表里有这个会话，连接两端的地址、端口和会话标识原样保留（用例里的数值取自上游）。
// 上游还检查了会话所在的 EventPoller，Go 没有这个概念，不适用。
func TestPlayerInfoPreservesSession(t *testing.T) {
	te := newTestEnv(t, nil)
	rec := te.newRecorder(tupleOf("test", "cookie-player-info"), te.option())
	rec.media.SetIndex("#EXTM3U\n")
	sock := media.SockInfo{LocalIP: "192.0.2.1", LocalPort: 8080, PeerIP: "198.51.100.1", PeerPort: 54321, Identifier: "hls-cookie-test"}
	p := NewPlayer(te.Env, media.MediaInfo{MediaTuple: tupleOf("test", "cookie-player-info"), Schema: schemaHLS}, sock)
	p.SetMedia(rec.media)
	p.AddByteUsage(1)
	players := rec.media.Source().Players()
	if len(players) != 1 || players[0].Sock != sock {
		t.Fatalf("播放列表 %+v，期望连接信息 %+v", players, sock)
	}
}

// TestPlayerHoldsNoConnection 改写自上游门禁用例 test_hls_cookie_data 的第一项：播放会话可以比 HTTP 连接活得久，
// 但不能因此拖住连接不关。Go 版的会话只保存连接信息的值拷贝；这里检查会话类型的每个字段都不是网络连接，
// 防止以后有人把连接存进会话里。
func TestPlayerHoldsNoConnection(t *testing.T) {
	connType := reflect.TypeFor[net.Conn]()
	pt := reflect.TypeFor[Player]()
	for i := range pt.NumField() {
		f := pt.Field(i)
		if f.Type.Implements(connType) || reflect.PointerTo(f.Type).Implements(connType) {
			t.Errorf("Player.%s 是网络连接，会拖住连接的生命周期", f.Name)
		}
	}
}
