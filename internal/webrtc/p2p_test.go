package webrtc

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/media"
	pion "github.com/pion/webrtc/v4"
)

// TestP2PAssociation 先发错误事务、房间或来宾的拒绝，只有完全匹配的响应才能结束这次呼叫。
func TestP2PAssociation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), signalTimeout)
	defer cancel()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.CloseNow() // 尽力清理：关闭测试对端
		if err := refusePeer(ctx, conn); err != nil {
			t.Error(err)
		}
	}))
	defer srv.Close()
	p, err := clientPeer(ctx, config.New().Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	if _, err := p.pc.AddTransceiverFromKind(pion.RTPCodecTypeVideo); err != nil {
		t.Fatal(err)
	}
	raw := "webrtcs" + strings.TrimPrefix(srv.URL, "https") + "/live/test?signaling_protocols=1&peer_room_id=host"
	if err := p.connectClient(raw, false); err == nil || err.Error() != "call refuses by server, reason: denied" {
		t.Fatal(err)
	}
}

// refusePeer 模拟信令对端，只回送当前请求的关联字段，不需要真实媒体即可区分拒绝原因。
func refusePeer(ctx context.Context, conn *websocket.Conn) error {
	var reg map[string]any
	if err := wsjson.Read(ctx, conn, &reg); err != nil {
		return err
	}
	reg["class"] = "accept"
	reg["ice_servers"] = []map[string]string{{"url": "stun:127.0.0.1:0?transport=udp"}}
	if err := wsjson.Write(ctx, conn, reg); err != nil {
		return err
	}
	var msg map[string]any
	if err := wsjson.Read(ctx, conn, &msg); err != nil {
		return err
	}
	delete(msg, "sdp")
	msg["class"], msg["reason"] = "reject", "stale"
	for _, key := range []string{"transaction_id", "guest_id", "room_id", "method"} {
		bad := maps.Clone(msg)
		bad[key] = "wrong"
		if err := wsjson.Write(ctx, conn, bad); err != nil {
			return err
		}
	}
	msg["reason"] = "denied"
	return wsjson.Write(ctx, conn, msg)
}

// TestP2PReject 验证迟到的拒绝不会撤销另一次呼叫，真正的拒绝必须立即移除双向成员。
func TestP2PReject(t *testing.T) {
	m := NewRoomManager(t.Context(), config.New())
	host := &room{guests: make(map[string]*room), tours: make(map[string]*room)}
	caller := &room{guests: make(map[string]*room), tours: make(map[string]*room)}
	if _, reason := m.register(host, "host"); reason != "" {
		t.Fatal(reason)
	}
	if _, reason := m.register(caller, "caller"); reason != "" {
		t.Fatal(reason)
	}
	request := map[string]any{"method": "call", "class": "request", "transaction_id": "active"}
	if m.destination(caller, request, "host", "guest") != host {
		t.Fatal("未建立呼叫")
	}
	reject := map[string]any{"method": "call", "class": "reject", "transaction_id": "old"}
	if m.destination(host, reject, "host", "guest") != nil {
		t.Error("转发了过期拒绝")
	}
	reject["transaction_id"] = "active"
	if m.destination(host, reject, "host", "guest") != caller || len(host.guests) != 0 || len(caller.tours) != 0 {
		t.Fatal("拒绝后仍有成员")
	}
}

// TestP2PTLSRequired 确认测试证书可以使用的同时，明文服务不能使 WSS 降级。
func TestP2PTLSRequired(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("不应收到明文升级") }))
	defer srv.Close()
	rooms := NewRoomManager(t.Context(), config.New())
	if err := rooms.AddKeeper(t.Context(), strings.TrimPrefix(srv.URL, "http://"), "room", true); err == nil || len(rooms.ListKeepers()) != 0 {
		t.Fatal("WSS 未校验 TLS 握手")
	}
}

// TestP2PActiveUnregister 同时发起两个真实的 ICE 和 DTLS 握手，再主动注销被叫，检查两个主叫都能及时退出。
// 允许超长：注销前的两个活跃连接和注销后的状态必须在同一个信令服务器上验证。
func TestP2PActiveUnregister(t *testing.T) {
	cfg := config.New()
	ctx, cancel := context.WithTimeout(t.Context(), signalTimeout)
	defer cancel()
	rooms := NewRoomManager(ctx, cfg)
	rooms.Media = RoomMedia{RTC: &Manager{cfg: cfg}, Registry: media.NewRegistry(func() media.RegistryConfig { return media.RegistryConfigFrom(cfg.Snapshot()) })}
	srv := httptest.NewServer(rooms)
	defer srv.Close()
	key := strings.TrimPrefix(srv.URL, "http://")
	if err := rooms.AddKeeper(ctx, key, "host", false); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var peers []*player
	for _, stream := range []string{"left", "right"} {
		p, err := clientPeer(ctx, cfg.Snapshot())
		if err != nil {
			t.Fatal(err)
		}
		defer p.close()
		tr, err := pion.NewTrackLocalStaticRTP(pion.RTPCodecCapability{MimeType: pion.MimeTypeH264, ClockRate: 90000}, "video", stream)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = p.pc.AddTrack(tr); err != nil {
			t.Fatal(err)
		}
		peers = append(peers, p)
		wg.Go(func() {
			if err := p.connectClient("webrtc://"+key+"/live/"+stream+"?signaling_protocols=1&peer_room_id=host", true); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if len(rooms.ListRooms()) != 3 || len(rooms.ListKeepers()[0]["guests"].([]map[string]string)) != 2 {
		t.Fatal(rooms.ListRooms())
	}
	if err := rooms.DeleteKeeper(ctx, key); err != nil {
		t.Fatal(err)
	}
	for _, p := range peers {
		select {
		case <-p.ctx.Done():
		case <-ctx.Done():
			t.Fatal("注销后主叫未退出")
		}
	}
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for len(rooms.ListRooms()) != 0 || len(rooms.ListKeepers()) != 0 {
		select {
		case <-tick.C:
		case <-ctx.Done():
			t.Fatal(rooms.ListRooms())
		}
	}
}

// TestP2PCredentials 核对缺失和空凭据会被拒绝，并验证首个媒体段可以覆盖会话属性。
func TestP2PCredentials(t *testing.T) {
	const header = "v=0\r\no=- 1 1 IN IP4 127.0.0.1\r\ns=-\r\nt=0 0\r\n"
	const mediaLine = "m=video 9 UDP/TLS/RTP/SAVPF 102\r\n"
	const session = "a=ice-ufrag:session\r\na=ice-pwd:password\r\n"
	for _, tc := range []struct{ raw, want string }{
		{session, ""},
		{mediaLine + "a=ice-ufrag:test\r\n", ""},
		{session + mediaLine + "a=ice-pwd:\r\n", ""},
		{session + mediaLine, "session"},
		{session + mediaLine + "a=ice-ufrag:media\r\n", "media"},
	} {
		desc, err := NormalizeOffer(header + tc.raw)
		if err != nil {
			t.Fatal(err)
		}
		user, pwd, ok := bundleCredentials(desc)
		if ok != (tc.want != "") || ok && (user != tc.want || pwd != "password") {
			t.Fatalf("ICE 凭据不符合预期，期望用户名 %q，实际 %q，有效 %t", tc.want, user, ok)
		}
	}
}
