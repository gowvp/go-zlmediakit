package hook

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"strings"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/media"
)

const (
	// 媒体类回调的地址配置键。
	keyOnPublish          = "hook.on_publish"
	keyOnRtpServerTimeout = "hook.on_rtp_server_timeout"
	keyOnPlay             = "hook.on_play"
	keyOnFlowReport       = "hook.on_flow_report"
	keyOnStreamChanged    = "hook.on_stream_changed"
	keyOnStreamNoneRead   = "hook.on_stream_none_reader"
	keyOnStreamNotFound   = "hook.on_stream_not_found"
	keyOnRtspRealm        = "hook.on_rtsp_realm"
	keyOnRtspAuth         = "hook.on_rtsp_auth"

	// UnAuthedRealm 是 on_rtsp_realm 失败时官方返回的固定占位符。
	UnAuthedRealm = "unAuthedRealm"

	// keyStreamChangedSchemas 是 on_stream_changed 只关心哪些协议的过滤配置，用 / 分隔。
	keyStreamChangedSchemas = "hook.stream_changed_schemas"

	// keyOriginURL 非空表示开启了集群：on_stream_not_found 和 on_stream_none_reader 不再发送。
	keyOriginURL = "cluster.origin_url"

	// keyFlowThreshold 是流量上报的阈值，单位 KB。
	keyFlowThreshold = "general.flowThreshold"

	// edgeServerParam 是边缘节点回源时附在地址里的标记：源站收到带它的请求，流不存在就立即让边缘节点失败。
	edgeServerParam = "edge=1"

	// closeKey 是 on_stream_not_found、on_stream_none_reader 响应里决定是否关闭的字段。
	closeKey = "close"
)

// Session 是触发回调的客户端会话：对端地址和会话 id，对应请求体里的 ip、port、id。
type Session struct {
	IP   string
	Port int
	ID   string
}

// SessionFrom 把连接信息转成 Session；没有连接信息时返回零值。
func SessionFrom(si *media.SockInfo) Session {
	if si == nil {
		return Session{}
	}
	return Session{IP: si.PeerIP, Port: int(si.PeerPort), ID: si.Identifier}
}

// mediaBody 生成回调请求体的公共部分：schema、protocol（没设置时取 schema）、vhost、app、stream、params。
func mediaBody(info media.MediaInfo) map[string]any {
	protocol := info.Protocol
	if protocol == "" {
		protocol = info.Schema
	}
	return map[string]any{
		"schema": info.Schema, "protocol": protocol,
		"vhost": info.Vhost, "app": info.App, "stream": info.Stream, "params": info.Params,
	}
}

// sessionBody 在公共部分上加会话的 ip、port、id。
func sessionBody(info media.MediaInfo, s Session) map[string]any {
	body := mediaBody(info)
	body["ip"], body["port"], body["id"] = s.IP, s.Port, s.ID
	return body
}

// tupleBody 生成只有 schema 和 vhost、app、stream、params 的请求体（流注销、无人观看用）。
func tupleBody(schema string, t media.MediaTuple) map[string]any {
	return map[string]any{"schema": schema, "vhost": t.Vhost, "app": t.App, "stream": t.Stream, "params": t.Params}
}

// Publish 发送 on_publish 做推流鉴权。放行时返回转协议选项：默认来自配置，Hook 响应里的字段逐项覆盖；
// 总开关关闭或地址为空时直接放行，选项为默认。拒绝时返回的错误文字原样交给推流端；失败时选项为默认。
// 同步等待响应，调用方要在会话自己的 goroutine 里调用。
func (c *Client) Publish(ctx context.Context, info media.MediaInfo, origin media.OriginType, s Session) (media.ProtocolOption, error) {
	opt := media.NewProtocolOption(c.cfg.Snapshot())
	if !c.Enabled(keyOnPublish) {
		return opt, nil
	}
	body := sessionBody(info, s)
	body["originType"] = int(origin)
	body["originTypeStr"] = origin.String()
	obj, err := c.postAwait(ctx, c.cfg.Snapshot().Get(keyOnPublish), body)
	if err != nil {
		return opt, err
	}
	opt.Load(responseStrings(obj))
	return opt, nil
}

// Play 发送 on_play 做播放鉴权。返回 nil 表示放行；总开关关闭或地址为空时直接放行。
func (c *Client) Play(ctx context.Context, info media.MediaInfo, s Session) error {
	if !c.Enabled(keyOnPlay) {
		return nil
	}
	_, err := c.postAwait(ctx, c.cfg.Snapshot().Get(keyOnPlay), sessionBody(info, s))
	return err
}

// FlowThresholdReached 判断累计流量是否达到上报阈值（general.flowThreshold，单位 KB）。
// 各协议会话在断开时先用它判断，达到了才调用 FlowReport。
func (c *Client) FlowThresholdReached(totalBytes uint64) bool {
	return totalBytes >= uint64(c.cfg.Snapshot().Uint32(keyFlowThreshold))*1024
}

// FlowReport 发送 on_flow_report：一个会话结束时的流量统计。duration 单位秒，isPlayer 区分播放端和推流端。
// 不看响应，失败只记日志。
func (c *Client) FlowReport(ctx context.Context, info media.MediaInfo, s Session, totalBytes, duration uint64, isPlayer bool) {
	if !c.Enabled(keyOnFlowReport) {
		return
	}
	body := sessionBody(info, s)
	body["totalBytes"], body["duration"], body["player"] = totalBytes, duration, isPlayer
	c.report(ctx, c.cfg.Snapshot().Get(keyOnFlowReport), body)
}

// StreamChanged 发送 on_stream_changed：流注册时带整份流对象，注销时只带名字；
// 只发送 hook.stream_changed_schemas 里列出的协议（列表为空表示全部）。不看响应，失败只记日志。
func (c *Client) StreamChanged(ctx context.Context, regist bool, src *media.Source) {
	if send := c.prepareStreamChanged(regist, src); send != nil {
		send(ctx)
	}
}

// prepareStreamChanged 在事件发生的这一刻生成通知内容（轨道、丢包率等都取当时的值），
// 返回负责发送的函数；被过滤或总开关关闭时返回 nil。官方也是在事件线程里生成内容、再异步发送，
// 所以注册通知里的轨道状态是注册那一刻的，而不是请求发出时的。
func (c *Client) prepareStreamChanged(regist bool, src *media.Source) func(context.Context) {
	snap := c.cfg.Snapshot()
	if !StreamChangedAllowed(snap, src.Schema()) || !c.Enabled(keyOnStreamChanged) {
		return nil
	}
	var body map[string]any
	if regist {
		// 国标推流和 WebRTC 推流的注册通知来自收流线程，和单流查询一样带上丢包率。
		body = src.RegistJSON()
		// 官方的 RTSP 注册通知仍使用 RTMP 推流地址。只处理回退到输出地址的情况，保留显式来源。
		if src.Schema() == media.SchemaRTSP && src.OriginType() == media.OriginRTMPPush && body["originUrl"] == src.URL() {
			body["originUrl"] = media.MediaInfo{Schema: media.SchemaRTMP, MediaTuple: src.Tuple()}.URL()
		}
	} else {
		body = tupleBody(src.Schema(), src.Tuple())
	}
	body["regist"] = regist
	url := snap.Get(keyOnStreamChanged)
	return func(ctx context.Context) { c.report(ctx, url, body) }
}

// StreamChangedAllowed 供通知发送端和推流统计共用，避免被过滤的通知提前消费丢包区间。
func StreamChangedAllowed(snap *config.Snapshot, schema string) bool {
	return schemaAllowed(snap.Get(keyStreamChangedSchemas), schema)
}

// schemaAllowed 判断协议是否在过滤列表里：列表按 / 分隔，每项去掉首尾空白，空项忽略，没有任何有效项表示全部放行。
func schemaAllowed(list, schema string) bool {
	listed := false
	for item := range strings.SplitSeq(list, "/") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		listed = true
		if item == schema {
			return true
		}
	}
	return !listed
}

// clustered 返回是否开启了集群（cluster.origin_url 里有至少一个有效地址）。
func (c *Client) clustered() bool {
	for u := range strings.SplitSeq(c.cfg.Snapshot().Get(keyOriginURL), ";") {
		if strings.TrimSpace(u) != "" {
			return true
		}
	}
	return false
}

// StreamNoneReader 发送 on_stream_none_reader，返回调用方是否应该立即关闭这路流。
// autoClose 是这路流的 protocol.auto_close：为真时关流由上层负责，这里永远返回 false（官方版此时也不处理响应）。
// 开启集群时不发 Hook：来源是拉流且 autoClose 为假就关闭（边缘节点没人看就不再回源）。
func (c *Client) StreamNoneReader(ctx context.Context, src *media.Source, autoClose bool) (closeNow bool) {
	if c.clustered() {
		return !autoClose && src.OriginType() == media.OriginPull
	}
	if !c.Enabled(keyOnStreamNoneRead) {
		return false
	}
	obj, err := c.Post(ctx, c.cfg.Snapshot().Get(keyOnStreamNoneRead), tupleBody(src.Schema(), src.Tuple()))
	if err != nil {
		slog.Warn("on_stream_none_reader 回调失败", "stream", src.URL(), "err", err.Error())
		return false
	}
	return !autoClose && asBool(obj[closeKey])
}

// StreamNotFound 发送 on_stream_not_found，返回是否应该立即关闭播放：
// 请求地址带 edge=1（边缘节点回源）时不发 Hook，直接关；开启集群时不发 Hook；
// 否则按响应里的 close 决定。Hook 失败时不关，让播放继续等流出现。
func (c *Client) StreamNotFound(ctx context.Context, info media.MediaInfo, s Session) (closePlayer bool) {
	if c.clustered() {
		return false
	}
	if strings.HasPrefix(info.Params, edgeServerParam) {
		return true
	}
	if !c.Enabled(keyOnStreamNotFound) {
		return false
	}
	obj, err := c.Post(ctx, c.cfg.Snapshot().Get(keyOnStreamNotFound), sessionBody(info, s))
	if err != nil {
		slog.Warn("on_stream_not_found 回调失败", "stream", info.URL(), "err", err.Error())
		return false
	}
	return asBool(obj[closeKey])
}

// BindMedia 把流注册、注销（on_stream_changed）和先播后推找不到流（on_stream_not_found）接到 Hook 上，
// 返回取消订阅的函数。事件由注册表同步发布，所以这里每条通知各起一个协程去发请求，不阻塞注册表；
// 同一条流的通知按事件先后写出请求（见 streamOrder），不同的流并发，都不等接收端应答。
// 来源允许在事件里立刻生成内容的（WebRTC 推流），内容取事件发生那一刻的轨道状态；
// 其余来源在协程里生成，避免在持锁的事件调用方里读状态而死锁。
func (c *Client) BindMedia(ctx context.Context, reg *media.Registry) (stop func()) {
	order := newStreamOrder(streamOrderWait)
	stopChanged := reg.Changed.Subscribe(func(e media.ChangedEvent) {
		send := func(ctx context.Context) { c.StreamChanged(ctx, e.Regist, e.Source) }
		if e.Source.SnapshotOnChange() {
			if send = c.prepareStreamChanged(e.Regist, e.Source); send == nil {
				return
			}
		}
		ticket := order.enter(streamKeyOf(e.Source))
		go func() {
			defer ticket.release()
			ticket.wait(ctx)
			send(onFirstSent(ctx, ticket.release))
		}()
	})
	stopNotFound := reg.NotFound.Subscribe(func(e media.NotFoundEvent) {
		go func() {
			if c.StreamNotFound(ctx, e.Info, SessionFrom(e.Sock)) && e.Reject != nil {
				e.Reject()
			}
		}()
	})
	return func() { stopChanged(); stopNotFound() }
}

// responseStrings 把 Hook 响应对象转成「键到字符串」的表，用来覆盖转协议选项：
// null 的字段忽略（有的平台会传 null 想表示不修改）；对象和数组转不成字符串，也忽略。
func responseStrings(obj map[string]any) map[string]string {
	out := make(map[string]string, len(obj))
	for k, v := range obj {
		if s, ok := jsonString(v); ok {
			out[k] = s
		} else if v != nil {
			slog.Warn("Hook 响应字段不能转成字符串，已忽略", "key", k)
		}
	}
	return out
}

// jsonString 按 jsoncpp 的 asString 规则把 JSON 值转成字符串：字符串原样，布尔是 true/false，
// 整数是十进制，带小数或指数的数按 17 位有效数字输出（并保证带小数点）；null、对象、数组返回 false。
func jsonString(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case bool:
		return strconv.FormatBool(x), true
	case json.Number:
		return numberString(x), true
	}
	return "", false
}

// numberString 把 JSON 数字转成字符串：能放进 64 位整数的按整数输出，其余按浮点输出。
func numberString(n json.Number) string {
	if i, err := strconv.ParseInt(string(n), 10, 64); err == nil {
		return strconv.FormatInt(i, 10)
	}
	if u, err := strconv.ParseUint(string(n), 10, 64); err == nil {
		return strconv.FormatUint(u, 10)
	}
	f, err := n.Float64()
	if err != nil {
		return string(n)
	}
	s := strconv.FormatFloat(f, 'g', 17, 64)
	if !strings.ContainsAny(s, ".eEnN") {
		s += ".0"
	}
	return s
}

// asBool 按 jsoncpp 的 asBool 规则取布尔：布尔原样，数字非零为真，null 和缺失为假；
// 字符串、对象、数组在官方版里会抛异常，效果等同于假。
func asBool(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case json.Number:
		f, err := x.Float64()
		return err == nil && f != 0
	}
	return false
}

// RtspRealm 发送 on_rtsp_realm 请求。未启用返回空串；请求失败返回 UnAuthedRealm；成功返回 realm 字符串。
func (c *Client) RtspRealm(ctx context.Context, info media.MediaInfo, s Session) string {
	if !c.Enabled(keyOnRtspRealm) {
		return ""
	}
	url := c.cfg.Snapshot().Get(keyOnRtspRealm)
	body := sessionBody(info, s)
	obj, err := c.postAwait(ctx, url, body)
	if err != nil {
		return UnAuthedRealm
	}
	if r, ok := jsonString(obj["realm"]); ok {
		return r
	}
	return ""
}

// RtspAuthResult 是 on_rtsp_auth 的响应结果。
type RtspAuthResult struct {
	Encrypted bool
	Passwd    string
}

// makeRandStr 生成随机字母数字串，取密码失败时让校验走密码不匹配的路径。
// crypto/rand.Read 保证填满缓冲区，无法获取随机数时进程会终止。
func makeRandStr(n int) string {
	const letters = "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"
	b := make([]byte, n)
	rand.Read(b)
	for i := range b {
		b[i] = letters[int(b[i])%len(letters)]
	}
	return string(b)
}

// RtspAuth 发送 on_rtsp_auth 请求。若 realm 为 UnAuthedRealm 或未启用或请求失败，对齐官方版返回 12 位随机错误密码；成功返回密码与是否加密。
// 允许超长参数：包含 RTSP 鉴权必需的流信息、会话标识、领域、用户名及是否必须明文密码标识。
func (c *Client) RtspAuth(ctx context.Context, info media.MediaInfo, s Session, realm, username string, mustNoEncrypt bool) (RtspAuthResult, error) {
	failRes := RtspAuthResult{Encrypted: false, Passwd: makeRandStr(12)}
	if realm == UnAuthedRealm || !c.Enabled(keyOnRtspAuth) {
		return failRes, errors.New("rtsp: 鉴权失败")
	}
	url := c.cfg.Snapshot().Get(keyOnRtspAuth)
	body := sessionBody(info, s)
	body["user_name"] = username
	body["must_no_encrypt"] = mustNoEncrypt
	body["realm"] = realm
	obj, err := c.postAwait(ctx, url, body)
	if err != nil {
		return failRes, err
	}
	pwd, ok := jsonString(obj["passwd"])
	if !ok {
		pwd = ""
	}
	return RtspAuthResult{
		Encrypted: asBool(obj["encrypted"]),
		Passwd:    pwd,
	}, nil
}
