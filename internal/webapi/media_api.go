package webapi

import (
	"net"
	"strconv"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/netx"
)

// 流与会话管理类接口用到的固定文字，和官方版逐字一致（包括错误信息）。
const (
	msgStreamNotFound = "can not find the stream"
	msgTargetNotFound = "can not find the target"

	// 必填参数列表的原文：getMediaPlayerList 和 addProbe 在逗号后多一个空格，缺参数时 msg 照抄，所以要分开写。
	argsMedia       = `"schema","vhost","app","stream"`
	argsMediaSpaced = `"schema", "vhost", "app", "stream"`
	argsProbe       = `"vhost", "app", "stream", "probe_ms"`
)

// registerMediaAPIs 登记流与会话管理类接口。
func (a *API) registerMediaAPIs() {
	a.register("/index/api/getMediaList", (*call).getMediaList)
	a.register("/index/api/isMediaOnline", (*call).isMediaOnline)
	a.register("/index/api/getMediaPlayerList", (*call).getMediaPlayerList)
	a.register("/index/api/getMediaInfo", (*call).getMediaInfo)
	a.register("/index/api/close_stream", (*call).closeStream)
	a.register("/index/api/close_streams", (*call).closeStreams)
	a.register("/index/api/getAllSession", (*call).getAllSession)
	a.register("/index/api/kick_session", (*call).kickSession)
	a.register("/index/api/kick_sessions", (*call).kickSessions)
	a.register("/index/api/addProbe", (*call).addProbe)
}

// notFound 构造「找不到流」的 -500 异常。
func notFound(msg string) error { return &apiError{code: codeNotFound, msg: msg} }

// findStream 取出 schema、vhost、app、stream 四个参数并精确查找流；四个参数缺任何一个返回 -300，找不到返回 -500。
// spaced 为真时缺参数的提示用带空格的原文（getMediaPlayerList 的写法）。
func (c *call) findStream(spaced bool) (*media.Source, error) {
	text := argsMedia
	if spaced {
		text = argsMediaSpaced
	}
	if err := c.require(text); err != nil {
		return nil, err
	}
	src := c.api.opts.Media.Find(c.Value("schema"), c.Value("vhost"), c.Value("app"), c.Value("stream"))
	if src == nil {
		return nil, notFound(msgStreamNotFound)
	}
	return src, nil
}

// filtered 按 schema、vhost、app、stream 四个可选参数筛选流，参数为空表示不限。
func (c *call) filtered() []*media.Source {
	return c.api.opts.Media.List(c.Value("schema"), c.Value("vhost"), c.Value("app"), c.Value("stream"))
}

// getMediaList 列出流。只命中一条时输出丢包率（官方版在流所属线程里生成这一条，所以有 loss），
// 命中多条不带；一条都没有时不输出 data。
func (c *call) getMediaList() error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	list := c.filtered()
	if len(list) == 0 {
		return nil
	}
	data := make([]any, 0, len(list))
	for _, src := range list {
		data = append(data, src.JSON(len(list) == 1))
	}
	c.val["data"] = data
	return nil
}

// isMediaOnline 回复流是否在线。
func (c *call) isMediaOnline() error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	if err := c.require(argsMedia); err != nil {
		return err
	}
	c.val["online"] = c.api.opts.Media.Find(c.Value("schema"), c.Value("vhost"), c.Value("app"), c.Value("stream")) != nil
	return nil
}

// getMediaPlayerList 列出观看某路流的会话，data 总是数组（没人观看时是空数组）。
func (c *call) getMediaPlayerList() error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	src, err := c.findStream(true)
	if err != nil {
		return err
	}
	data := []any{}
	for _, p := range src.Players() {
		item := sockFields(p.Sock.PeerIP, int(p.Sock.PeerPort), p.Sock.LocalIP, int(p.Sock.LocalPort), p.Sock.Identifier)
		item["typeid"] = p.TypeID
		data = append(data, item)
	}
	c.val["data"] = data
	return nil
}

// getMediaInfo 回复一路流的详细信息：响应体就是流对象本身加 code，总是带丢包率。
func (c *call) getMediaInfo() error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	src, err := c.findStream(false)
	if err != nil {
		return err
	}
	c.val = src.JSON(true)
	c.val["code"] = codeSuccess
	return nil
}

// closeStream 关闭一路流：force 缺省或不是真值时，有人观看就不关；关闭是否成功由来源决定。
func (c *call) closeStream() error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	src, err := c.findStream(false)
	if err != nil {
		return err
	}
	if src.Close(config.Bool(c.Value("force"))) {
		c.val["result"], c.val["msg"], c.val["code"] = 0, "success", codeSuccess
		return nil
	}
	c.val["result"], c.val["msg"], c.val["code"] = -1, "close failed", codeOtherFailed
	return nil
}

// closeStreams 批量关闭：命中的流都在后台关闭，count_closed 和官方版一样对每个命中的流都计一次，不看关闭是否成功。
func (c *call) closeStreams() error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	list := c.filtered()
	force := config.Bool(c.Value("force"))
	for _, src := range list {
		go src.Close(force)
	}
	c.val["count_hit"] = len(list)
	c.val["count_closed"] = len(list)
	return nil
}

// sockFields 按官方 fillSockInfo 生成连接信息对象。
func sockFields(peerIP string, peerPort int, localIP string, localPort int, identifier string) map[string]any {
	return map[string]any{
		"peer_ip": peerIP, "peer_port": peerPort, "local_ip": localIP, "local_port": localPort, "identifier": identifier,
	}
}

// matchSession 判断会话是否符合 local_port（0 表示不限）和 peer_ip（空表示不限）两个条件。
func matchSession(s netx.SessionInfo, localPort uint16, peerIP string) bool {
	if localPort != 0 && int(localPort) != s.LocalPort {
		return false
	}
	return peerIP == "" || peerIP == s.PeerIP
}

// sessionsMatched 返回符合 local_port、peer_ip 条件的会话，按创建顺序。
// local_port 按官方版转成 16 位无符号数：写不出数字是 0（不限），负数回绕，超过 65535 也是 0。
func (c *call) sessionsMatched() []netx.SessionInfo {
	port := config.Uint16(c.Value("local_port"))
	peer := c.Value("peer_ip")
	var out []netx.SessionInfo
	for _, s := range c.api.opts.Sessions.List() {
		if matchSession(s, port, peer) {
			out = append(out, s)
		}
	}
	return out
}

// getAllSession 列出会话，没有会话时不输出 data。
func (c *call) getAllSession() error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	list := c.sessionsMatched()
	if len(list) == 0 {
		return nil
	}
	data := make([]any, 0, len(list))
	for _, s := range list {
		item := sockFields(s.PeerIP, s.PeerPort, s.LocalIP, s.LocalPort, s.ID)
		item["id"] = s.ID
		item["type"] = string(s.Proto)
		item["typeid"] = s.Kind
		data = append(data, item)
	}
	c.val["data"] = data
	return nil
}

// kickSession 踢掉指定 id 的会话；找不到（含重复踢）回 -1。
func (c *call) kickSession() error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	if err := c.require(`"id"`); err != nil {
		return err
	}
	if !c.api.opts.Sessions.Kick(c.Value("id")) {
		return &apiError{code: codeOtherFailed, msg: msgTargetNotFound}
	}
	return nil
}

// isCaller 判断会话是不是发起当前请求的这条连接：对端地址相同就是同一条。
func (c *call) isCaller(s netx.SessionInfo) bool {
	host, port, err := net.SplitHostPort(c.r.RemoteAddr)
	return err == nil && host == s.PeerIP && port == strconv.Itoa(s.PeerPort)
}

// kickSessions 批量踢会话，跳过发起请求的这条连接；count_hit 是真正被踢的个数。
func (c *call) kickSessions() error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	hit := 0
	for _, s := range c.sessionsMatched() {
		if !c.isCaller(s) && c.api.opts.Sessions.Kick(s.ID) {
			hit++
		}
	}
	c.val["count_hit"] = hit
	return nil
}

// addProbe 抓 probe_ms 毫秒内流过的帧并回复；没有帧时不输出 data。来源不支持或探测失败回 -400。
// 探测期间连接保持，客户端断开（请求被取消）时探测随之结束。
func (c *call) addProbe() error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	if err := c.require(argsProbe); err != nil {
		return err
	}
	src := c.api.opts.Media.FindAny(c.Value("vhost"), c.Value("app"), c.Value("stream"))
	if src == nil {
		return notFound(msgStreamNotFound)
	}
	frames, err := src.Probe(c.r.Context(), config.Uint32(c.Value("probe_ms")))
	if err != nil {
		return err
	}
	if len(frames) == 0 {
		return nil
	}
	data := make([]any, 0, len(frames))
	for _, f := range frames {
		data = append(data, map[string]any{
			"codec": f.Codec.Name(), "track_type": f.Codec.TrackType().String(),
			"dts": f.DTS, "pts": f.PTS, "recv_stamp": f.RecvStamp, "frame_size": f.FrameSize,
			"index": f.Index, "key_frame": f.KeyFrame, "config_frame": f.ConfigFrame,
		})
	}
	c.val["data"] = data
	return nil
}
