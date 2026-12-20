package webrtc

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/jsonx"
	"github.com/gowvp/go-zlmediakit/internal/netx"
	"github.com/gowvp/go-zlmediakit/internal/stat"
)

const (
	// signalTimeout 对齐官方版等待一笔信令事务的时限，也限制慢端写入。
	signalTimeout = 10 * time.Second
	// signalLimit 给带有 SDP 的呼叫留出空间，同时限制单帧内存占用。
	signalLimit = 1 << 20
	// signalPath 是 Keeper 发起握手时使用的路径。
	signalPath = "/signaling"
)

// RoomManager 在进程内共享信令连接与保活任务，锁只覆盖索引和成员关系。
type RoomManager struct {
	Media   RoomMedia
	ctx     context.Context
	cfg     *config.Config
	mu      sync.Mutex
	rooms   map[string]*room
	keepers map[string]*keeper
	seq     uint64
	order   uint64
}

// room 的两个索引共用来宾编号，任一侧退出都能直接摘掉另一侧的引用。
type room struct {
	conn          *websocket.Conn
	id            string
	localIP       string
	order         uint64
	guests, tours map[string]*room
	pending       map[string]string
}

// NewRoomManager 让监听和主动连接共用进程生命周期，关闭时无需等待远端断开。
func NewRoomManager(ctx context.Context, cfg *config.Config) *RoomManager {
	return &RoomManager{ctx: ctx, cfg: cfg, rooms: make(map[string]*room), keepers: make(map[string]*keeper)}
}

// Listen 分开绑定明文和加密端口，TLS 复用主服务支持热更新的证书配置。
func (m *RoomManager) Listen(cert *tls.Config, stats *stat.Registry) error {
	closeListeners, err := m.OpenListeners(cert, stats)
	if err != nil {
		return err
	}
	context.AfterFunc(m.ctx, closeListeners)
	return nil
}

// OpenListeners 将信令监听的关闭权交给运行器，允许切换引擎前同步释放端口。
// 允许超长：多个监听器的启动和部分失败回收需要放在一起。
func (m *RoomManager) OpenListeners(cert *tls.Config, stats *stat.Registry) (func(), error) {
	snap := m.cfg.Snapshot()
	var closers []func()
	closeListeners := sync.OnceFunc(func() {
		for _, closeListener := range closers {
			closeListener()
		}
	})
	for _, key := range []string{KeySignalingPort, KeySignalingSSLPort} {
		port := snap.Uint16(key)
		if port == 0 {
			continue
		}
		ln, err := net.Listen("tcp", net.JoinHostPort(snap.Get("general.listen_ip"), strconv.Itoa(int(port))))
		if err != nil {
			closeListeners()
			return nil, err
		}
		ln = netx.TrackListener(ln, nil, stats)
		if key == KeySignalingSSLPort {
			ln = tls.NewListener(ln, cert)
		}
		srv := &http.Server{Handler: m, ReadHeaderTimeout: signalTimeout}
		closers = append(closers, func() {
			if err := srv.Close(); err != nil {
				slog.Warn("关闭信令服务失败", "err", err)
			}
			if err := ln.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
				slog.Warn("关闭信令监听失败", "err", err)
			}
		})
		go func() {
			if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
				slog.Error("信令监听异常", "err", err)
			}
		}()
	}
	return closeListeners, nil
}

// ServeHTTP 每个连接串行处理请求，和官方版一样允许网页跨域访问独立信令端口。
func (m *RoomManager) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer conn.CloseNow() // 尽力清理：回收信令连接
	conn.SetReadLimit(signalLimit)
	peer := &room{conn: conn, guests: make(map[string]*room), tours: make(map[string]*room)}
	if addr, ok := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr); ok {
		peer.localIP = addr.IP.String()
	}
	defer m.leave(peer)
	for {
		var msg map[string]any
		if err := wsjson.Read(m.ctx, conn, &msg); err != nil {
			slog.Debug("信令连接结束", "err", err)
			return
		}
		if err := m.handle(peer, msg); err != nil {
			slog.Debug("信令转发失败", "err", err)
			return
		}
	}
}

// sendSignal 复用 API 的 JSON 编码，保证信令文本的缩进、转义和行尾一致。
func sendSignal(ctx context.Context, conn *websocket.Conn, msg map[string]any) error {
	data, err := jsonx.Marshal(msg)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, signalTimeout)
	defer cancel()
	return conn.Write(ctx, websocket.MessageText, data)
}

// handle 只在房间锁内改变状态，发送时慢连接不会阻塞其他房间。
func (m *RoomManager) handle(p *room, msg map[string]any) error {
	method, _ := msg["method"].(string)
	id, _ := msg["room_id"].(string)
	if msg["class"] != "request" || (method != "register" && method != "unregister") {
		return m.forward(p, msg, id)
	}
	reply := map[string]any{"class": "accept", "method": method, "room_id": id, "transaction_id": msg["transaction_id"]}
	var reason string
	switch {
	case method == "register":
		id, reason = m.register(p, id)
		reply["room_id"] = id
		if reason == "" {
			reply["ice_servers"] = m.iceServers(p.localIP)
		}
	case p.id == "":
		reason = "unregistered"
	case p.id != id:
		reason = fmt.Sprintf("room_id: \"%s\" not match room_id:%s", id, p.id)
	default:
		m.leave(p)
	}
	if reason != "" {
		reply["class"], reply["reason"] = "reject", reason
	}
	return sendSignal(m.ctx, p.conn, reply)
}

// register 将重名检查和占用放在同一把锁下，避免两个客户端同时取得同一名字。
func (m *RoomManager) register(p *room, id string) (string, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if id == "" {
		m.seq++
		id = fmt.Sprintf("%d_%s", m.seq, rand.Text()[:16])
	}
	if m.rooms[id] != nil || p.id != "" {
		return id, "room id conflict"
	}
	m.order++
	p.order = m.order
	p.id = id
	p.pending = make(map[string]string)
	m.rooms[id] = p
	return id, ""
}

// iceServers 只公告第一个外网地址，未配置时沿用接受连接的本机地址。
func (m *RoomManager) iceServers(ip string) []map[string]string {
	cfg := LoadSettings(m.cfg.Snapshot())
	scheme := "stun"
	if cfg.EnableTurn {
		scheme = "turn"
	}

	if ips := cfg.ResolveExternIPs(); len(ips) > 0 {
		ip = ips[0]
	}
	return []map[string]string{{"url": fmt.Sprintf("%s:%s:%d?transport=udp", scheme, ip, cfg.IcePort), "ufrag": cfg.IceUfrag, "pwd": cfg.IcePwd}}
}

// forward 呼叫只在已注册的房间之间建立联系，应答和候选必须属于这次访问。
func (m *RoomManager) forward(p *room, msg map[string]any, id string) error {
	guest, _ := msg["guest_id"].(string)
	if guest == "" || id == "" {
		return nil
	}
	dst := m.destination(p, msg, id, guest)
	if dst == nil {
		return nil
	}
	return sendSignal(m.ctx, dst.conn, msg)
}

// leave 在锁内摘除双向引用，锁外按关联数 O(n) 通知对端，重复清理不会误删同名新连接。
func (m *RoomManager) leave(p *room) {
	m.mu.Lock()
	if m.rooms[p.id] != p {
		m.mu.Unlock()
		return
	}
	delete(m.rooms, p.id)
	type notice struct {
		guest, id string
		conn      *websocket.Conn
	}
	var pending []notice
	for guest, other := range p.guests {
		delete(other.tours, guest)
		pending = append(pending, notice{guest, p.id, other.conn})
	}
	for guest, other := range p.tours {
		delete(other.guests, guest)
		delete(other.pending, guest)
		pending = append(pending, notice{guest, other.id, other.conn})
	}
	clear(p.guests)
	clear(p.pending)
	clear(p.tours)
	p.id = ""
	m.mu.Unlock()
	for _, n := range pending {
		msg := map[string]any{"class": "indication", "method": "bye", "transaction_id": transactionID(), "room_id": n.id, "guest_id": n.guest, "reason": "peer unregister"}
		if err := sendSignal(m.ctx, n.conn, msg); err != nil {
			slog.Debug("通知对端离开失败", "err", err)
		}
	}
}

// ListRooms 按官方小规模房间列表的逆注册顺序输出；按注册次序排序为 O(n log n)，成员只遍历一次。
func (m *RoomManager) ListRooms() []map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []map[string]any
	rooms := slices.Collect(maps.Values(m.rooms))
	slices.SortFunc(rooms, func(a, b *room) int { return cmp.Compare(b.order, a.order) })
	for _, p := range rooms {
		id := p.id
		guests, tours := []map[string]string{}, []map[string]string{}
		for key := range p.guests {
			guests = append(guests, map[string]string{"guest_id": key})
		}
		for key, dst := range p.tours {
			tours = append(tours, map[string]string{"guest_id": key, "room_id": dst.id})
		}
		out = append(out, map[string]any{"room_id": id, "guests": guests, "tours": tours})
	}

	return out
}

// 允许超长：事务匹配和双向关系清理放在同一个临界区，防止并发离开时误删其他呼叫。
// destination 原子维护双方的成员关系，断开与呼叫同时发生时也不会留下单边记录。
func (m *RoomManager) destination(p *room, msg map[string]any, id, guest string) *room {
	m.mu.Lock()
	defer m.mu.Unlock()
	dst := p.tours[guest]
	if id == p.id {
		dst = p.guests[guest]
	} else if dst != nil && dst.id != id {
		dst = nil
	}
	if msg["method"] == "call" {
		tx, _ := msg["transaction_id"].(string)
		if tx == "" {
			return nil
		}
		if msg["class"] == "request" {
			return m.routeCall(p, msg, id, guest)
		}
		if id != p.id || p.pending[guest] != tx || dst == nil {
			return nil
		}
		if msg["class"] == "accept" {
			delete(p.pending, guest)
			return dst
		}
		if msg["class"] != "reject" {
			return nil
		}
	} else if msg["class"] != "indication" {
		return nil
	}
	if dst != nil && (msg["method"] == "bye" || msg["class"] == "reject") {
		if id == p.id {
			delete(p.guests, guest)
			delete(p.pending, guest)
			delete(dst.tours, guest)
		} else {
			delete(p.tours, guest)
			delete(dst.guests, guest)
			delete(dst.pending, guest)
		}
	}
	return dst
}

// routeCall 在持有房间锁时登记双向索引和事务号，避免被旧应答删除新成员。
func (m *RoomManager) routeCall(p *room, msg map[string]any, id, guest string) *room {
	dst := m.rooms[id]
	if p.id == "" || dst == nil {
		msg["class"], msg["reason"] = "reject", fmt.Sprintf("room_id: \"%s\" unregistered", id)
		if p.id == "" {
			msg["reason"] = "should register first"
		}
		delete(msg, "sdp")
		return p
	}
	if dst.guests[guest] != nil || p.tours[guest] != nil {
		return nil
	}
	p.tours[guest], dst.guests[guest] = dst, p
	dst.pending[guest] = msg["transaction_id"].(string)
	return dst
}
