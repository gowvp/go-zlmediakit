package webapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/netx"
)

// apiOrigin 是测试用的流来源：记录关闭次数，可按需提供观看者和抓帧能力。
type apiOrigin struct {
	typ     media.OriginType
	closed  atomic.Int32
	closeOK bool
	players []media.Player
	frames  []media.FrameInfo
	probe   bool
}

// Type 返回来源类型。
func (o *apiOrigin) Type() media.OriginType { return o.typ }

// URL 返回空串，让流用自己的地址。
func (o *apiOrigin) URL() string { return "" }

// Sock 没有连接信息。
func (o *apiOrigin) Sock() *media.SockInfo { return nil }

// Close 记录关闭次数，返回预设的结果。
func (o *apiOrigin) Close() bool { o.closed.Add(1); return o.closeOK }

// probeOrigin 在 apiOrigin 之上额外实现抓帧和观看者列表。
type probeOrigin struct{ *apiOrigin }

// Players 返回预设的观看者。
func (o probeOrigin) Players() []media.Player { return o.players }

// Probe 直接返回预设的帧；ms 为 1234 时模拟探测被取消。
func (o probeOrigin) Probe(ctx context.Context, ms uint32) ([]media.FrameInfo, error) {
	if ms == 1234 {
		return nil, errors.New("probe canceled")
	}
	return o.frames, ctx.Err()
}

// mediaEnv 是带注册表和会话表的接口测试环境。
type mediaEnv struct {
	*testEnv
	reg  *media.Registry
	sess *netx.Registry
}

// startMediaAPI 起一个带空注册表和空会话表的接口服务。
func startMediaAPI(t *testing.T) *mediaEnv {
	t.Helper()
	m := &mediaEnv{reg: media.NewRegistry(nil), sess: netx.NewRegistry()}
	m.testEnv = startAPI(t, "", func(o *Options) { o.Media = m.reg; o.Sessions = m.sess })
	return m
}

// streamPair 是注册好的流和它的来源。
type streamPair struct {
	src *media.Source
	o   *apiOrigin
}

// add 注册一路流并返回它的来源，方便测试后续检查关闭次数。
func (m *mediaEnv) add(t *testing.T, schema, app, stream string, ok bool) streamPair {
	t.Helper()
	src := media.NewSource(schema, media.MediaTuple{Vhost: media.DefaultVhost, App: app, Stream: stream}, false, nil)
	o := &apiOrigin{typ: media.OriginRTMPPush, closeOK: ok}
	src.SetOrigin(o)
	if err := m.reg.Register(src); err != nil {
		t.Fatal(err)
	}
	return streamPair{src, o}
}

// addSrc 注册一路流，只返回流本身。
func (m *mediaEnv) addSrc(t *testing.T, schema, app, stream string, ok bool) *media.Source {
	t.Helper()
	return m.add(t, schema, app, stream, ok).src
}

// addOrigin 注册一路流，只返回它的来源。
func (m *mediaEnv) addOrigin(t *testing.T, schema, app, stream string, ok bool) *apiOrigin {
	t.Helper()
	return m.add(t, schema, app, stream, ok).o
}

// dataLen 返回响应 data 数组的长度；没有 data 时是 -1。
func dataLen(m map[string]any) int {
	d, ok := m["data"].([]any)
	if !ok {
		return -1
	}
	return len(d)
}

// TestGetMediaListFilters 按协议、vhost、app、stream 过滤，空参数是通配；没有流时不输出 data；注销后不再出现。
func TestGetMediaListFilters(t *testing.T) {
	e := startMediaAPI(t)
	if m := e.apiJSON(t, "/index/api/getMediaList"); m["code"] != float64(0) || dataLen(m) != -1 {
		t.Fatalf("空注册表应只有 code: %v", m)
	}
	rtmp := e.addSrc(t, "rtmp", "live", "a", true)
	e.add(t, "rtsp", "live", "a", true)
	e.add(t, "rtmp", "other", "b", true)
	cases := map[string]int{
		"": 3, "?schema=rtmp": 2, "?app=live": 2, "?stream=b": 1, "?schema=rtsp&app=live&stream=a": 1,
		"?vhost=" + media.DefaultVhost: 3, "?vhost=nope": -1, "?app=%E4%B8%AD%E6%96%87": -1,
	}
	for q, want := range cases {
		if got := dataLen(e.apiJSON(t, "/index/api/getMediaList"+q)); got != want {
			t.Errorf("getMediaList%s 得到 %d 条，期望 %d", q, got, want)
		}
	}
	first := e.apiJSON(t, "/index/api/getMediaList?schema=rtmp&stream=a")["data"].([]any)[0].(map[string]any)
	if first["schema"] != "rtmp" || first["app"] != "live" || first["stream"] != "a" || first["originTypeStr"] != "rtmp_push" {
		t.Errorf("流的字段不对: %v", first)
	}
	rtmp.Unregister()
	if got := dataLen(e.apiJSON(t, "/index/api/getMediaList?schema=rtmp&app=live")); got != -1 {
		t.Errorf("注销后不应再出现，得到 %d 条", got)
	}
}

// TestMediaOnlineInfoPlayers isMediaOnline、getMediaInfo、getMediaPlayerList 的有流、无流和注销后三种状态。
func TestMediaOnlineInfoPlayers(t *testing.T) {
	e := startMediaAPI(t)
	q := "?schema=rtmp&vhost=" + media.DefaultVhost + "&app=live&stream=a"
	if m := e.apiJSON(t, "/index/api/isMediaOnline"+q); m["online"] != false || m["code"] != float64(0) {
		t.Errorf("没流应离线: %v", m)
	}
	src := e.addSrc(t, "rtmp", "live", "a", true)
	if m := e.apiJSON(t, "/index/api/isMediaOnline"+q); m["online"] != true {
		t.Errorf("有流应在线: %v", m)
	}
	info := e.apiJSON(t, "/index/api/getMediaInfo"+q)
	if info["code"] != float64(0) || info["schema"] != "rtmp" || info["stream"] != "a" {
		t.Errorf("getMediaInfo 响应不对: %v", info)
	}
	players := e.apiJSON(t, "/index/api/getMediaPlayerList"+q)
	if players["code"] != float64(0) || dataLen(players) != 0 {
		t.Errorf("来源没有观看者列表时应是空数组: %v", players)
	}
	src.Unregister()
	for _, api := range []string{"getMediaInfo", "getMediaPlayerList"} {
		if m := e.apiJSON(t, "/index/api/"+api+q); m["code"] != float64(-500) || m["msg"] != "can not find the stream" {
			t.Errorf("%s 注销后应 -500: %v", api, m)
		}
	}
}

// TestMediaPlayerListItems 观看者按官方 fillSockInfo 的字段输出，并带 typeid。
func TestMediaPlayerListItems(t *testing.T) {
	e := startMediaAPI(t)
	pair := e.add(t, "rtmp", "live", "a", true)
	src, o := pair.src, pair.o
	src.SetOrigin(probeOrigin{o})
	o.players = []media.Player{{Sock: media.SockInfo{PeerIP: "1.2.3.4", PeerPort: 5000, LocalIP: "5.6.7.8", LocalPort: 1935, Identifier: "7-9"}, TypeID: "mediakit::RtmpSession"}}
	m := e.apiJSON(t, "/index/api/getMediaPlayerList?schema=rtmp&vhost="+media.DefaultVhost+"&app=live&stream=a")
	item := m["data"].([]any)[0].(map[string]any)
	want := map[string]any{"peer_ip": "1.2.3.4", "peer_port": float64(5000), "local_ip": "5.6.7.8", "local_port": float64(1935), "identifier": "7-9", "typeid": "mediakit::RtmpSession"}
	for k, v := range want {
		if item[k] != v {
			t.Errorf("字段 %s = %v，期望 %v", k, item[k], v)
		}
	}
}

// TestRequiredParams 每个必填参数缺失各一例：msg 照抄官方参数列表原文（getMediaPlayerList、addProbe 的逗号后有空格）。
func TestRequiredParams(t *testing.T) {
	e := startMediaAPI(t)
	four := map[string]string{"schema": "rtmp", "vhost": media.DefaultVhost, "app": "live", "stream": "a"}
	for api, text := range map[string]string{
		"getMediaInfo":       `"schema","vhost","app","stream"`,
		"isMediaOnline":      `"schema","vhost","app","stream"`,
		"close_stream":       `"schema","vhost","app","stream"`,
		"getMediaPlayerList": `"schema", "vhost", "app", "stream"`,
	} {
		for missing := range four {
			assertMissing(t, e, api, text, four, missing)
		}
	}
	probe := map[string]string{"vhost": "v", "app": "a", "stream": "s", "probe_ms": "10"}
	for missing := range probe {
		assertMissing(t, e, "addProbe", `"vhost", "app", "stream", "probe_ms"`, probe, missing)
	}
	if m := e.apiJSON(t, "/index/api/kick_session"); m["code"] != float64(-300) || m["msg"] != `Required parameter missed: "id"` {
		t.Errorf("kick_session 缺 id: %v", m)
	}
}

// assertMissing 调用接口时去掉 missing 这个参数，期望得到 -300 和参数列表原文。
func assertMissing(t *testing.T, e *mediaEnv, api, text string, params map[string]string, missing string) {
	t.Helper()
	q := "?"
	for k, v := range params {
		if k != missing {
			q += k + "=" + v + "&"
		}
	}
	m := e.apiJSON(t, "/index/api/"+api+q)
	if m["code"] != float64(-300) || m["msg"] != "Required parameter missed: "+text {
		t.Errorf("%s 缺 %s: %v", api, missing, m)
	}
}

// TestCloseStream close_stream：关闭成功、来源拒绝、有人观看时非强制不关强制关；不存在的流 -500。
func TestCloseStream(t *testing.T) {
	e := startMediaAPI(t)
	q := "?schema=rtmp&vhost=" + media.DefaultVhost + "&app=live&stream="
	ok := e.addOrigin(t, "rtmp", "live", "ok", true)
	bad := e.addOrigin(t, "rtmp", "live", "bad", false)
	busyPair := e.add(t, "rtmp", "live", "busy", true)
	busy, busyO := busyPair.src, busyPair.o
	busy.AddReader()

	if m := e.apiJSON(t, "/index/api/close_stream"+q+"ok"); m["code"] != float64(0) || m["result"] != float64(0) || m["msg"] != "success" || ok.closed.Load() != 1 {
		t.Errorf("关闭成功: %v", m)
	}
	if m := e.apiJSON(t, "/index/api/close_stream"+q+"bad"); m["code"] != float64(-1) || m["result"] != float64(-1) || m["msg"] != "close failed" || bad.closed.Load() != 1 {
		t.Errorf("来源拒绝关闭: %v", m)
	}
	if m := e.apiJSON(t, "/index/api/close_stream"+q+"busy"); m["code"] != float64(-1) || busyO.closed.Load() != 0 {
		t.Errorf("有人观看非强制不应关闭: %v", m)
	}
	for _, force := range []string{"1", "true"} {
		if m := e.apiJSON(t, "/index/api/close_stream"+q+"busy&force="+force); m["code"] != float64(0) {
			t.Errorf("force=%s 应关闭: %v", force, m)
		}
	}
	if m := e.apiJSON(t, "/index/api/close_stream"+q+"none"); m["code"] != float64(-500) || m["msg"] != "can not find the stream" {
		t.Errorf("关闭不存在的流: %v", m)
	}
}

// TestCloseStreams close_streams：命中数和关闭数相同（官方对每个命中的流都计一次），通配和重复调用都正常，
// 关闭动作在后台执行，来源的 Close 最终被调用。
func TestCloseStreams(t *testing.T) {
	e := startMediaAPI(t)
	a := e.addOrigin(t, "rtmp", "live", "a", true)
	b := e.addOrigin(t, "rtsp", "live", "a", false)
	c := e.addOrigin(t, "rtmp", "other", "c", true)

	m := e.apiJSON(t, "/index/api/close_streams?app=live")
	if m["code"] != float64(0) || m["count_hit"] != float64(2) || m["count_closed"] != float64(2) {
		t.Errorf("close_streams 应命中 2: %v", m)
	}
	waitFor(t, "后台关闭", func() bool { return a.closed.Load() == 1 && b.closed.Load() == 1 })
	if c.closed.Load() != 0 {
		t.Error("不在过滤范围内的流不应被关")
	}
	if m := e.apiJSON(t, "/index/api/close_streams?app=nothing"); m["count_hit"] != float64(0) || m["count_closed"] != float64(0) {
		t.Errorf("没命中: %v", m)
	}
}

// waitFor 轮询等条件成立，超时报错。
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(waitLimit)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("等待超时: %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// sessionRef 是登记好的会话 id 和被踢次数计数器。
type sessionRef struct {
	id     string
	kicked *atomic.Int32
	remove func() // 注销会话；这些测试用不到，留着让登记结果完整
}

// addSession 在会话表里登记一个会话，返回它的 id 和被踢次数计数器。
func (m *mediaEnv) addSession(info netx.SessionInfo) sessionRef {
	kicked := &atomic.Int32{}
	id, remove := m.sess.Add(info, 7, func() { kicked.Add(1) })
	return sessionRef{id, kicked, remove}
}

// TestGetAllSession 按创建顺序输出会话，字段和官方一致；按 local_port、peer_ip 过滤；非法端口按官方转换规则处理。
func TestGetAllSession(t *testing.T) {
	e := startMediaAPI(t)
	if m := e.apiJSON(t, "/index/api/getAllSession"); dataLen(m) != -1 {
		t.Fatalf("没有会话时不应有 data: %v", m)
	}
	s1 := e.addSession(netx.SessionInfo{Kind: "mediakit::RtmpSession", Proto: netx.TCP, LocalIP: "10.0.0.1", LocalPort: 1935, PeerIP: "1.1.1.1", PeerPort: 4000})
	e.addSession(netx.SessionInfo{Kind: "mediakit::RtpSession", Proto: netx.UDP, LocalIP: "10.0.0.1", LocalPort: 10000, PeerIP: "2.2.2.2", PeerPort: 4001})
	list := e.apiJSON(t, "/index/api/getAllSession")["data"].([]any)
	if len(list) != 2 {
		t.Fatalf("应有 2 个会话: %v", list)
	}
	first := list[0].(map[string]any)
	want := map[string]any{"id": s1.id, "identifier": s1.id, "type": "tcp", "typeid": "mediakit::RtmpSession", "local_ip": "10.0.0.1", "local_port": float64(1935), "peer_ip": "1.1.1.1", "peer_port": float64(4000)}
	for k, v := range want {
		if first[k] != v {
			t.Errorf("字段 %s = %v，期望 %v", k, first[k], v)
		}
	}
	if list[1].(map[string]any)["type"] != "udp" {
		t.Error("UDP 会话 type 应是 udp")
	}
	counts := map[string]int{
		"?local_port=1935": 1, "?peer_ip=2.2.2.2": 1, "?local_port=1935&peer_ip=2.2.2.2": -1,
		"?local_port=abc": 2, "?local_port=0": 2, "?local_port=-1": -1, "?local_port=65536": 2, "?peer_ip=%E4%B8%AD%E6%96%87": -1,
	}
	for q, n := range counts {
		if got := dataLen(e.apiJSON(t, "/index/api/getAllSession"+q)); got != n {
			t.Errorf("getAllSession%s 得到 %d，期望 %d", q, got, n)
		}
	}
}

// TestKickSession kick_session：踢一次成功，重复踢和踢不存在的 id 都是 -1 "can not find the target"。
func TestKickSession(t *testing.T) {
	e := startMediaAPI(t)
	ref := e.addSession(netx.SessionInfo{Proto: netx.TCP, PeerIP: "1.1.1.1"})
	id, kicked := ref.id, ref.kicked
	if m := e.apiJSON(t, "/index/api/kick_session?id="+id); m["code"] != float64(0) || kicked.Load() != 1 {
		t.Errorf("踢人失败: %v", m)
	}
	for _, target := range []string{id, "nope", "%E4%B8%AD%E6%96%87"} {
		if m := e.apiJSON(t, "/index/api/kick_session?id="+target); m["code"] != float64(-1) || m["msg"] != "can not find the target" {
			t.Errorf("重复或不存在 %s: %v", target, m)
		}
	}
	if kicked.Load() != 1 {
		t.Error("重复踢不应再次执行踢人动作")
	}
}

// TestKickSessions kick_sessions：按条件批量踢，跳过发起请求的这条连接，count_hit 只统计真正被踢的。
func TestKickSessions(t *testing.T) {
	e := startMediaAPI(t)
	k1 := e.addSession(netx.SessionInfo{Proto: netx.TCP, LocalPort: 1935, PeerIP: "1.1.1.1", PeerPort: 1})
	k2 := e.addSession(netx.SessionInfo{Proto: netx.TCP, LocalPort: 554, PeerIP: "1.1.1.1", PeerPort: 2})
	k3 := e.addSession(netx.SessionInfo{Proto: netx.TCP, LocalPort: 554, PeerIP: "2.2.2.2", PeerPort: 3})
	if m := e.apiJSON(t, "/index/api/kick_sessions?local_port=554&peer_ip=1.1.1.1"); m["count_hit"] != float64(1) || k2.kicked.Load() != 1 || k1.kicked.Load() != 0 {
		t.Errorf("按条件踢: %v", m)
	}
	if m := e.apiJSON(t, "/index/api/kick_sessions?local_port=9"); m["code"] != float64(0) || m["count_hit"] != float64(0) {
		t.Errorf("没命中: %v", m)
	}
	// 登记一条和发起请求的连接同地址的会话：它必须被跳过。
	self := netx.SessionInfo{Proto: netx.TCP, LocalPort: 7777}
	conn, err := net.Dial("tcp", e.base[len("http://"):])
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close() //nolint:errcheck // 尽力清理：测试读完就丢
	la := conn.LocalAddr().(*net.TCPAddr)
	self.PeerIP, self.PeerPort = la.IP.String(), la.Port
	kSelf := e.addSession(self)
	if _, err := fmt.Fprintf(conn, "GET /index/api/kick_sessions?secret=%s HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n", testSecret); err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(conn)
	if err != nil {
		t.Fatal(err)
	}
	if kSelf.kicked.Load() != 0 || k1.kicked.Load() != 1 || k3.kicked.Load() != 1 {
		t.Errorf("应跳过自己的连接并踢其余: self=%d k1=%d k3=%d\n%s", kSelf.kicked.Load(), k1.kicked.Load(), k3.kicked.Load(), body)
	}
}

// TestAddProbe addProbe：返回探测到的帧（字段名和官方一致），没有帧时不输出 data，来源不支持或探测失败是 -400，不存在的流 -500。
func TestAddProbe(t *testing.T) {
	e := startMediaAPI(t)
	q := "?vhost=" + media.DefaultVhost + "&app=live&stream=a&probe_ms="
	if m := e.apiJSON(t, "/index/api/addProbe"+q+"10"); m["code"] != float64(-500) || m["msg"] != "can not find the stream" {
		t.Errorf("没流: %v", m)
	}
	pair := e.add(t, "rtmp", "live", "a", true)
	src, o := pair.src, pair.o
	if m := e.apiJSON(t, "/index/api/addProbe"+q+"10"); m["code"] != float64(-400) {
		t.Errorf("来源不支持应 -400: %v", m)
	}
	src.SetOrigin(probeOrigin{o})
	if m := e.apiJSON(t, "/index/api/addProbe"+q+"10"); m["code"] != float64(0) || dataLen(m) != -1 {
		t.Errorf("没有帧时不输出 data: %v", m)
	}
	o.frames = []media.FrameInfo{{Codec: media.CodecH264, DTS: 40, PTS: 80, RecvStamp: 12, FrameSize: 1000, Index: 0, KeyFrame: true}}
	item := e.apiJSON(t, "/index/api/addProbe"+q+"10")["data"].([]any)[0].(map[string]any)
	want := map[string]any{
		"codec": "H264", "track_type": "video", "dts": float64(40), "pts": float64(80), "recv_stamp": float64(12),
		"frame_size": float64(1000), "index": float64(0), "key_frame": true, "config_frame": false,
	}
	for k, v := range want {
		if item[k] != v {
			t.Errorf("字段 %s = %v，期望 %v", k, item[k], v)
		}
	}
	if m := e.apiJSON(t, "/index/api/addProbe"+q+"1234"); m["code"] != float64(-400) || m["msg"] != "probe canceled" {
		t.Errorf("探测失败: %v", m)
	}
}

// TestMediaAPIConcurrent 一边并发注册、关闭，一边并发查询和踢人，-race 下不能有数据竞争。
func TestMediaAPIConcurrent(t *testing.T) {
	e := startMediaAPI(t)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			src := e.addSrc(t, "rtmp", "live", "s"+strconv.Itoa(i), true)
			e.apiJSON(t, "/index/api/getMediaList")
			e.apiJSON(t, "/index/api/close_streams?stream=s"+strconv.Itoa(i))
			e.apiJSON(t, "/index/api/getAllSession")
			e.apiJSON(t, "/index/api/kick_sessions?local_port=1")
			src.Unregister()
		}()
	}
	wg.Wait()
	if http.StatusOK != e.status(t, "/index/api/getMediaList?secret="+testSecret) {
		t.Error("并发之后服务应仍然可用")
	}
}
