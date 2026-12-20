package webrtc

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/tlsconf"
	pion "github.com/pion/webrtc/v4"
)

const (
	// keeperRetry 限制远端不可用时的重连频率，避免忙循环。
	keeperRetry = time.Second
	// keeperPing 定期确认远端仍能收发控制帧。
	keeperPing = 15 * time.Second
)

// keeper 让一个协程独占远端连接，删除和心跳共用其生命周期。
type keeper struct {
	rooms    *RoomManager
	calls    map[string]*inboundCall
	sock     media.SockInfo
	ice      []pion.ICEServer
	endpoint string
	id       string
	ready    chan struct{}
	err      error
	stop     context.CancelFunc
	remove   chan chan error
	done     chan struct{}
	online   bool
}

// transactionID 生成官方信令要求的 32 个字符，避免重连后的迟到应答误配。
func transactionID() string {
	var b [16]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// AddKeeper 按地址复用注册，所有并发添加者等待同一次注册完成。
func (m *RoomManager) AddKeeper(ctx context.Context, key, id string, secure bool) error {
	m.mu.Lock()
	k := m.keepers[key]
	if k == nil {
		scheme := "ws"
		if secure {
			scheme = "wss"
		}
		endpoint := url.URL{Scheme: scheme, Host: key, Path: signalPath}
		run, stop := context.WithCancel(m.ctx)
		k = &keeper{rooms: m, calls: make(map[string]*inboundCall), endpoint: endpoint.String(), id: id, ready: make(chan struct{}), stop: stop, remove: make(chan chan error), done: make(chan struct{})}
		m.keepers[key] = k
		go m.keep(run, key, k)
	}
	ready := k.ready
	m.mu.Unlock()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-ready:
		return k.err
	case <-k.done:
		if k.err != nil {
			return k.err
		}
		return errors.New("room_key not exist")
	}
}

// DeleteKeeper 先摘索引再向远端注销，防止旧任务的清理误删后续注册。
func (m *RoomManager) DeleteKeeper(ctx context.Context, key string) error {
	m.mu.Lock()
	k := m.keepers[key]
	delete(m.keepers, key)
	m.mu.Unlock()
	if k == nil {
		return errors.New("room_key not exist")
	}
	defer k.stop()
	reply := make(chan error, 1)
	select {
	case <-k.done:
		return k.err
	case <-ctx.Done():
		return ctx.Err()
	case k.remove <- reply:
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-reply:
		return err
	}
}

// 允许超长：同一循环管理注册结果、重连和退出，确保每次上线只通知一批等待者。
// keep 首次失败时直接回复错误，成功后才在掉线时尝试恢复，离线期间列表不显示该连接。
func (m *RoomManager) keep(ctx context.Context, key string, k *keeper) {
	defer close(k.done)
	defer k.stop()
	for first := true; ; first = false {
		conn, err := k.connect(ctx)
		m.mu.Lock()
		k.online = err == nil
		if first || err == nil {
			if first {
				k.err = err
			}
			if err != nil && m.keepers[key] == k {
				delete(m.keepers, key)
			}
			close(k.ready)
		}
		m.mu.Unlock()
		if err != nil && first {
			return
		}
		if err == nil {
			err = k.watch(ctx, conn)
			_ = conn.CloseNow() // 尽力清理：退出保活后释放旧连接
			m.mu.Lock()
			k.online = false
			k.ready = make(chan struct{})
			m.mu.Unlock()
			if err == nil {
				return
			}
		}
		slog.Debug("保活连接已中断", "err", err)
		select {
		case <-ctx.Done():
			return
		case reply := <-k.remove:
			reply <- nil
			return
		case <-time.After(keeperRetry):
		}
	}
}

// connect 只有收到了注册应答才把连接交给保活循环。
func (k *keeper) connect(ctx context.Context) (*websocket.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, signalTimeout)
	defer cancel()
	var options websocket.DialOptions
	if strings.HasPrefix(k.endpoint, "wss://") {
		options.HTTPClient = &http.Client{Transport: &http.Transport{TLSClientConfig: tlsconf.ClientConfig()}}
	}
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(g httptrace.GotConnInfo) {
		if a, ok := g.Conn.RemoteAddr().(*net.TCPAddr); ok {
			k.sock.PeerIP, k.sock.PeerPort = a.IP.String(), uint16(a.Port)
		}
		if a, ok := g.Conn.LocalAddr().(*net.TCPAddr); ok {
			k.sock.LocalIP, k.sock.LocalPort = a.IP.String(), uint16(a.Port)
		}
	}})
	conn, _, err := websocket.Dial(ctx, k.endpoint, &options)
	if err != nil {
		return nil, err
	}
	conn.SetReadLimit(signalLimit)
	if err = k.exchange(ctx, conn, "register"); err != nil {
		_ = conn.CloseNow() // 尽力清理：注册没有成功
		return nil, err
	}
	return conn, nil
}

// exchange 忽略其他事务的应答，只有匹配的方法和事务号才能决定注册结果。
func (k *keeper) exchange(ctx context.Context, conn *websocket.Conn, method string) error {
	tx := transactionID()
	if err := sendSignal(ctx, conn, map[string]any{"method": method, "class": "request", "transaction_id": tx, "room_id": k.id}); err != nil {
		return err
	}
	for {
		var msg map[string]any
		if err := wsjson.Read(ctx, conn, &msg); err != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return errors.New("recv response timeout")
			}
			return err
		}
		if msg["transaction_id"] != tx || msg["method"] != method {
			continue
		}
		switch msg["class"] {
		case "accept":
			servers, ok := msg["ice_servers"].([]any)
			if !ok {
				return errors.New(`illegal "ice_servers" point`)
			}
			if len(servers) == 0 {
				return errors.New(`no ice server found in "ice_servers" point`)
			}
			k.ice = peerServers(servers[0])
			return nil
		case "reject":
			return fmt.Errorf("%s refuses by server, reason: %v", method, msg["reason"])
		}
	}
}

// watch 保持一个读取者处理心跳应答和对端断开，注销时复用该读取者以免竞争 WebSocket 读锁。
func (k *keeper) watch(ctx context.Context, conn *websocket.Conn) error {
	ctx, cancel := context.WithCancel(ctx)
	var calls sync.WaitGroup
	defer calls.Wait()
	defer cancel()
	frames := make(chan map[string]any)
	go readKeeper(ctx, conn, frames)
	tick := time.NewTicker(keeperPing)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case reply := <-k.remove:
			err := k.unregister(ctx, conn, frames)
			cancel()
			calls.Wait()
			reply <- err
			return nil
		case msg, ok := <-frames:
			if !ok {
				return errors.New("信令对端断开")
			}
			k.dispatch(ctx, conn, msg, &calls)
		case <-tick.C:
			deadline, stop := context.WithTimeout(ctx, signalTimeout)
			err := conn.Ping(deadline)
			stop()
			if err != nil {
				return err
			}
		}
	}
}

// readKeeper 持续消费控制帧，退出时关闭通道，让保活循环立即发现断线。
func readKeeper(ctx context.Context, conn *websocket.Conn, frames chan<- map[string]any) {
	defer close(frames)
	for {
		var msg map[string]any
		if err := wsjson.Read(ctx, conn, &msg); err != nil {
			slog.Debug("保活读取结束", "err", err)
			return
		}
		select {
		case frames <- msg:
		case <-ctx.Done():
			return
		}
	}
}

// unregister 等待远端确认再响应删除接口，避免随后立即重加遇到残留房间。
func (k *keeper) unregister(ctx context.Context, conn *websocket.Conn, frames <-chan map[string]any) error {
	ctx, cancel := context.WithTimeout(ctx, signalTimeout)
	defer cancel()
	tx := transactionID()
	if err := sendSignal(ctx, conn, map[string]any{"method": "unregister", "class": "request", "transaction_id": tx, "room_id": k.id}); err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return errors.New("recv response timeout")
		case msg, ok := <-frames:
			if !ok {
				return errors.New("信令对端断开")
			}
			if msg["transaction_id"] != tx || msg["method"] != "unregister" {
				continue
			}
			if msg["class"] == "accept" {
				return nil
			}
			if msg["class"] == "reject" {
				return fmt.Errorf("unregister refuses by server, reason: %v", msg["reason"])
			}
		}
	}
}

// ListKeepers 只返回已经注册成功的任务，空列表由 API 省略 data 字段。
func (m *RoomManager) ListKeepers() []map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []map[string]any
	for key, k := range m.keepers {
		if k.online {
			guests := []map[string]string{}
			for guest, call := range k.calls {
				if call.transport != "" {
					guests = append(guests, map[string]string{"guest_id": guest, "transport_identifier": call.transport})
				}
			}
			out = append(out, map[string]any{"room_id": k.id, "room_key": key, "guests": guests, "tours": []any{}})
		}
	}
	slices.SortFunc(out, func(a, b map[string]any) int { return strings.Compare(b["room_key"].(string), a["room_key"].(string)) })
	return out
}
