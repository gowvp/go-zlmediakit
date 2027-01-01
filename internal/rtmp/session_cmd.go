package rtmp

import (
	"errors"
	"slices"
	"strings"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/ring"
	"github.com/gowvp/go-zlmediakit/internal/version"
)

// 回复里出现的固定文字，原样保留官方版的写法（包括中文）。
const (
	msgBadPublishURL = "rtmp推流url非法"
	fmsVersion       = "FMS/3,0,1,123"
	fmsCapabilities  = 31.0
	clientID         = "0"

	// amf3Skip 是 AMF3 命令和数据消息开头要跳过的字节数：官方版把它当成起始位置而不是 AMF3 标志，照旧。
	amf3Skip = 3
)

// packetItem 是播放订阅里取出来的一条数据。
type packetItem = ring.Item[*Packet]

// fail 把需要中止会话的错误转成关闭动作；err 为 nil 时什么也不做。
func (s *session) fail(err error) {
	if err != nil {
		s.shutdown(endShutdown, err)
	}
}

// onMessage 处理非协议控制类的消息：命令、数据（元数据）、音视频；其余类型只记日志。
func (s *session) onMessage(m *message) error {
	switch m.typ {
	case TypeCmd, msgCmdAMF3:
		return s.onCommand(newAMFDecoder(m.body, startPos(m.typ == msgCmdAMF3)))
	case TypeData, msgDataAMF3:
		return s.onData(newAMFDecoder(m.body, startPos(m.typ == msgDataAMF3)))
	case TypeAudio, TypeVideo:
		return s.onMedia(m)
	}
	s.log.Warn("未处理的 RTMP 消息", "type", m.typ, "len", len(m.body))
	return nil
}

// startPos 返回解码的起始位置：AMF3 版本的消息跳过开头 3 个字节。
func startPos(amf3 bool) int {
	if amf3 {
		return amf3Skip
	}
	return 0
}

// onCommand 解出命令名，找到处理函数后再读事务 ID 并执行；不认识的命令直接忽略，连事务 ID 也不读。
func (s *session) onCommand(dec *amfDecoder) error {
	name, err := dec.loadString()
	if err != nil {
		return err
	}
	handler := s.commandHandler(name)
	if handler == nil {
		return nil
	}
	if s.reqID, err = dec.loadNumber(); err != nil {
		return err
	}
	return handler(dec)
}

// commandHandler 返回命令名对应的处理函数，不认识的命令返回 nil。
func (s *session) commandHandler(name string) func(*amfDecoder) error {
	switch name {
	case "connect":
		return s.onConnect
	case "createStream":
		return s.onCreateStream
	case "publish":
		return s.onPublish
	case "deleteStream":
		return s.onDeleteStream
	case "play":
		return s.onPlay
	case "play2":
		return s.onPlay2
	case "seek":
		return s.onSeek
	case "pause":
		return s.onPause
	case "onPlayCtrl":
		return s.onPlayCtrl
	}
	return nil
}

// sendReply 发送命令回复：回复名、最近收到的事务 ID、回复对象、状态对象。
func (s *session) sendReply(name string, reply, status any) error {
	payload := (&amfEncoder{}).encode(name, s.reqID, reply, status).bytes()
	return s.sendResponse(TypeCmd, payload)
}

// sendStatus 发送 onStatus 回复，kv 是依次排列的键、值；重复的键保留第一个。
func (s *session) sendStatus(kv ...string) error {
	status := Object{}
	for i := 0; i+1 < len(kv); i += 2 {
		if _, dup := status[kv[i]]; !dup {
			status[kv[i]] = kv[i+1]
		}
	}
	return s.sendReply("onStatus", nil, status)
}

// stringField 取对象里某个键的字符串值，键缺失或不是字符串都算错误。
func stringField(v any, key string) (string, error) {
	x, err := field(v, key)
	if err != nil {
		return "", err
	}
	return asString(x)
}

// onConnect 处理 connect：先发三条协议控制消息，再解析 tcUrl 和 app，最后回复连接成功并发 onBWDone。
func (s *session) onConnect(dec *amfDecoder) error {
	params, err := dec.loadValue()
	if err != nil {
		return err
	}
	if err := s.sendConnectControls(); err != nil {
		return err
	}
	tcURL, err := stringField(params, "tcUrl")
	if err != nil {
		return err
	}
	if tcURL == "" {
		tcURL = schemaRTMP + "://" + media.DefaultVhost + "/" + s.info.App
	} else if i := strings.LastIndexByte(tcURL, '?'); i >= 0 {
		tcURL = tcURL[:i]
	}
	if err := s.info.Parse(tcURL, s.cfg.EnableVhost); err != nil {
		return err
	}
	s.info.Schema = schemaRTMP
	if s.info.App, err = stringField(params, "app"); err != nil {
		return err
	}
	return s.replyConnect(params)
}

// sendConnectControls 发送 connect 之后固定的三条协议控制消息：块大小、确认窗口大小、对端带宽。
func (s *session) sendConnectControls() error {
	if err := s.sendChunkSize(serverChunkSize); err != nil {
		return err
	}
	if err := s.sendWindowSize(serverWindowSize); err != nil {
		return err
	}
	return s.sendPeerBandwidth(serverWindowSize)
}

// replyConnect 回复连接成功（objectEncoding 原样回显客户端发来的值），再发 onBWDone。
func (s *session) replyConnect(params any) error {
	encoding, err := field(params, "objectEncoding")
	if err != nil {
		return err
	}
	version := Object{"fmsVer": fmsVersion, "capabilities": float64(fmsCapabilities)}
	status := Object{
		"level":          "status",
		"code":           "NetConnection.Connect.Success",
		"description":    "Connection succeeded.",
		"objectEncoding": encoding,
	}
	if err := s.sendReply("_result", version, status); err != nil {
		return err
	}
	return s.sendResponse(TypeCmd, (&amfEncoder{}).encode("onBWDone", 0.0, nil).bytes())
}

// onCreateStream 回复新建的消息流 ID，固定是 1。
func (s *session) onCreateStream(*amfDecoder) error {
	return s.sendReply("_result", nil, float64(streamMedia))
}

// getStreamID 把 publish、play 命令里的流名还原成流 ID：去掉问号后的参数再接回去，
// 处理 vlc、ffplay 传来的“mp4:name”写法（还原成“name.mp4”，名字里已经带扩展名就不重复添加）。
func getStreamID(name string) string {
	id, params, hasParams := strings.Cut(name, "?")
	if ext, rest, ok := strings.Cut(id, ":"); ok {
		id = rest
		if !strings.Contains(id, ext) {
			id += "." + ext
		}
	}
	if !hasParams || params == "" {
		return id
	}
	return id + "?" + params
}

// parseStream 读出命令里的流名，更新 MediaInfo 的流和应用部分。
func (s *session) parseStream(dec *amfDecoder) error {
	if _, err := dec.loadValue(); err != nil {
		return err
	}
	name, err := dec.loadString()
	if err != nil {
		return err
	}
	s.info.Stream = getStreamID(name)
	return s.info.Parse(s.info.URL(), s.cfg.EnableVhost)
}

// onPublish 处理 publish：应用或流为空直接按鉴权失败回复，否则在后台调用 Handler 完成鉴权和流注册。
// 同一个连接上重复 publish 时回复“已在推流”并关闭连接（官方版这里会因断言失败崩溃，Go 版不照抄崩溃）。
func (s *session) onPublish(dec *amfDecoder) error {
	if err := s.parseStream(dec); err != nil {
		return err
	}
	saved := s.parser.nowStream
	if s.info.App == "" || s.info.Stream == "" {
		s.onPublishResult(true, saved, nil, errors.New(msgBadPublishURL))
		return nil
	}
	if s.publisher != nil {
		s.onPublishResult(true, saved, nil, ErrAlreadyPublishing)
		return nil
	}
	info := s.info
	go func() {
		pub, err := s.srv.handler.Publish(s.ctx, info, s.peer)
		if !s.post(func(alive bool) { s.onPublishResult(alive, saved, pub, err) }) && pub != nil {
			pub.Stop(0)
		}
	}()
	return nil
}

// onPublishResult 在主循环里处理推流鉴权和注册的结果：失败回复 BadAuth 或 BadName 并关闭连接，成功回复 Publish.Start。
// alive 为假表示会话已结束，只需要把拿到的推流权还回去。
func (s *session) onPublishResult(alive bool, saved uint32, pub Publisher, err error) {
	if !alive {
		if pub != nil {
			pub.Stop(0)
		}
		return
	}
	s.parser.nowStream = saved
	if err == nil && s.publisher != nil {
		pub.Stop(0)
		err = ErrAlreadyPublishing
	}
	switch {
	case errors.Is(err, ErrAlreadyPublishing):
		s.fail(s.sendStatus("level", "error", "code", "NetStream.Publish.BadName",
			"description", "Already publishing.", "clientid", clientID))
		s.shutdown(endShutdown, err)
	case err != nil:
		s.fail(s.sendStatus("level", "error", "code", "NetStream.Publish.BadAuth",
			"description", err.Error(), "clientid", clientID))
		s.shutdown(endShutdown, err)
	default:
		s.publisher, s.owner, s.continuePush = pub, true, pub.ContinuePush()
		s.bindTraffic(false)
		s.log.Info("RTMP 推流开始", "url", s.logURL())
		s.fail(s.sendStatus("level", "status", "code", "NetStream.Publish.Start",
			"description", "Started publishing stream.", "clientid", clientID))
		s.setSocketFlags()
	}
}

// onDeleteStream 处理 deleteStream：先停掉推流（不保留流），回复停止推流再关闭连接；播放连接发它也一样回复并关闭。
func (s *session) onDeleteStream(*amfDecoder) error {
	if s.publisher != nil {
		s.publisher.Stop(0)
		s.publisher = nil
	}
	if err := s.sendStatus("level", "status", "code", "NetStream.Unpublish.Success",
		"description", "Stop publishing."); err != nil {
		return err
	}
	return errors.New("rtmp: 停止推流")
}

// onPlay 处理 play：解析流名后开始鉴权和查找流。
func (s *session) onPlay(dec *amfDecoder) error {
	if err := s.parseStream(dec); err != nil {
		return err
	}
	return s.doPlay()
}

// onPlay2 处理 play2：不重新读流名，沿用已经解析的流。
func (s *session) onPlay2(*amfDecoder) error {
	return s.doPlay()
}

// doPlay 在后台先让 Handler 鉴权，通过后再查找流（可能要等流出现），结果回到主循环里回复。
func (s *session) doPlay() error {
	saved := s.parser.nowStream
	info := s.info
	go func() {
		err := s.srv.handler.AuthPlay(s.ctx, info, s.peer)
		s.post(func(alive bool) {
			if !alive {
				return
			}
			s.parser.nowStream = saved
			s.afterPlayAuth(info, err)
		})
	}()
	return nil
}

// afterPlayAuth 在鉴权结果出来后继续：失败直接回复 BadAuth，成功则在后台查找流。
func (s *session) afterPlayAuth(info MediaInfo, authErr error) {
	if authErr != nil {
		s.fail(s.sendPlayResponse(authErr.Error(), nil))
		return
	}
	go func() {
		src, err := s.srv.handler.FindSource(s.ctx, info, s.peer)
		s.post(func(alive bool) {
			if !alive {
				return
			}
			if err != nil {
				src = nil
			}
			s.fail(s.sendPlayResponse("", src))
		})
	}()
}

// sendPlayResponse 回复 play 的结果。鉴权失败或没找到流时回复错误状态并关闭连接；
// 成功时依次发 StreamBegin、Reset、Start、PublishNotify、元数据、配置帧，然后订阅这一路流开始转发。
func (s *session) sendPlayResponse(authErr string, src Source) error {
	ok := src != nil && authErr == ""
	if ok {
		if err := s.sendUserControl(ucStreamBegin, streamMedia); err != nil {
			return err
		}
	}
	code, desc, level := "NetStream.Play.Reset", "Resetting and playing.", "status"
	if !ok {
		level, code, desc = "error", "NetStream.Play.StreamNotFound", "No such stream."
		if authErr != "" {
			code, desc = "NetStream.Play.BadAuth", authErr
		}
	}
	if err := s.sendStatus("level", level, "code", code, "description", desc,
		"details", s.info.Stream, "clientid", clientID); err != nil {
		return err
	}
	if !ok {
		s.shutdown(endShutdown, errors.New("rtmp: 播放失败: "+desc))
		return nil
	}
	return s.startPlaying(src)
}

// startPlaying 发完开播状态后，把元数据、配置帧发给播放器，再订阅流。
func (s *session) startPlaying(src Source) error {
	s.bindTraffic(true)
	for _, st := range [][]string{
		{"level", "status", "code", "NetStream.Play.Start", "description", "Started playing.", "details", s.info.Stream, "clientid", clientID},
		{"level", "status", "code", "NetStream.Play.PublishNotify", "description", "Now published.", "details", s.info.Stream, "clientid", clientID},
	} {
		if err := s.sendStatus(st...); err != nil {
			return err
		}
	}
	sub, err := s.preparePlayHeaders(src)
	if err != nil {
		return err
	}
	s.stopPlaying()
	if sub == nil {
		if lazy, ok := src.(SessionPlaybackSource); ok {
			sub = lazy.SubscribeSessionPlayback()
		} else {
			sub = src.Subscribe()
		}
	}
	s.setPlaybackSubscription(sub)
	if tracker, ok := src.(interface{ TrackPlayer(Peer, string) func() }); ok {
		s.untrackPlayer = tracker.TrackPlayer(s.peer, s.srv.TCPOptions().Kind)
	}
	s.startPlaybackSocketMode()
	s.log.Info("RTMP 播放开始", "url", s.logURL())
	return nil
}

// preparePlayHeaders 对按需输出先原子准备历史和参数，普通来源沿用先发头再订阅的行为。
func (s *session) preparePlayHeaders(src Source) (playbackSubscription, error) {
	if p, ok := src.(SessionPlaybackSource); ok {
		if snap, prepared := p.PrepareSessionPlayback(); prepared {
			return s.sendPreparedHeaders(snap.Metadata, snap.HasMetadata, snap.Config, snap.Sub)
		}
	}
	if p, ok := src.(PlaybackPreparer); ok {
		if snap, prepared := p.PreparePlayback(); prepared {
			return s.sendPreparedHeaders(snap.Metadata, snap.HasMetadata, snap.Config, snap.Sub)
		}
	}
	meta, ok := src.MetaData()
	return nil, s.sendPlayHeaders(meta, ok, src.ConfigFrames)
}

// sendPreparedHeaders 在锁外发原子快照的头，失败仍释放已经登记的订阅。
func (s *session) sendPreparedHeaders(meta any, hasMeta bool, configs []*Packet, sub playbackSubscription) (playbackSubscription, error) {
	if err := s.sendPlayHeaders(meta, hasMeta, func(fn func(*Packet)) {
		for _, pkt := range configs {
			fn(pkt)
		}
	}); err != nil {
		sub.Close()
		return nil, err
	}
	return sub, nil
}

// setPlaybackSubscription 仅启用对应订阅的通知方式，普通外部来源仍从原通道读取。
func (s *session) setPlaybackSubscription(sub playbackSubscription) {
	s.sub = sub
	switch v := sub.(type) {
	case SessionSubscription:
		s.lazySub = v
		s.subReady = v.Ready()
	case Subscription:
		s.subC = v.C()
	}
}

// sendPlayHeaders 发送原本的元数据和编码配置顺序；调用时不持有历史和帧锁。
func (s *session) sendPlayHeaders(meta any, ok bool, configs func(func(*Packet))) error {
	if ok {
		payload := (&amfEncoder{}).encode("onMetaData", meta).bytes()
		if err := s.sendResponse(TypeData, payload); err != nil {
			return err
		}
	}
	var sendErr error
	configs(func(p *Packet) {
		if sendErr == nil {
			sendErr = s.sendMedia(p)
		}
	})
	return sendErr
}

// stopPlaying 在重新播放或会话结束时一并移除播放器信息和订阅，避免旧流仍然显示这条连接。
func (s *session) stopPlaying() {
	s.replayBeforeMerge = 0
	if s.untrackPlayer != nil {
		s.untrackPlayer()
		s.untrackPlayer = nil
	}
	if s.sub != nil {
		s.sub.Close()
		s.sub = nil
		s.subC = nil
		s.lazySub = nil
		s.subReady = nil
	}
}

// sendMedia 把一个包转发给播放器：音视频用固定的消息流和块流，数据消息沿用包里记录的。
func (s *session) sendMedia(p *Packet) error {
	if p.usesBorrowedVideo() && s.canWriteSegmented() {
		return s.sendSegmentedMedia(p)
	}
	switch p.Type {
	case TypeAudio:
		return s.sendRTMP(p.Type, streamMedia, p.PayloadBytes(), p.Timestamp, chunkAudio)
	case TypeVideo:
		return s.sendRTMP(p.Type, streamMedia, p.PayloadBytes(), p.Timestamp, chunkVideo)
	}
	return s.sendRTMP(p.Type, p.Stream, p.PayloadBytes(), p.Timestamp, int(p.ChunkID))
}

// onPlayItem 处理订阅里来的一条数据；订阅被关闭（流结束或播放器太慢被踢）时通知播放器流结束并关闭连接。
func (s *session) onPlayItem(it packetItem, ok bool) {
	if ok {
		s.fail(s.sendMedia(it.Data))
		if s.replayBeforeMerge > 0 {
			s.replayBeforeMerge--
			if s.replayBeforeMerge == 0 {
				// setMergedSocket 先 flush 当前包，再改变套接字选项。
				s.setMergedSocket(true)
			}
		}
		return
	}
	s.subC = nil
	s.subReady = nil
	s.fail(s.sendUserControl(ucStreamEOF, streamMedia))
	s.shutdown(endShutdown, errors.New("rtmp: 播放订阅已关闭: "+errText(s.sub.Err())))
}

// onLazyPlayItem 每次通知只读取一项，维持原会话 select 和合并发送顺序。
func (s *session) onLazyPlayItem() {
	it, available, closed := s.lazySub.Pull()
	if available || closed {
		s.onPlayItem(it, available)
	}
}

// onPause 处理 pause：回复暂停或恢复通知，并用 StreamEOF 或 StreamBegin 通知播放器。
func (s *session) onPause(dec *amfDecoder) error {
	if _, err := dec.loadValue(); err != nil {
		return err
	}
	paused, err := dec.loadBool()
	if err != nil {
		return err
	}
	code, desc, event := "NetStream.Unpause.Notify", "Unpaused stream.", uint16(ucStreamBegin)
	if paused {
		code, desc, event = "NetStream.Pause.Notify", "Paused stream.", ucStreamEOF
	}
	if err := s.sendStatus("level", "status", "code", code, "description", desc); err != nil {
		return err
	}
	return s.sendUserControl(event, streamMedia)
}

// onSeek 处理 seek：先回复 Seek.Notify，再读目标时间（不是数字就断开）；推流源不支持拖动，所以不做别的。
func (s *session) onSeek(dec *amfDecoder) error {
	if _, err := dec.loadValue(); err != nil {
		return err
	}
	if err := s.sendStatus("level", "status", "code", "NetStream.Seek.Notify", "description", "Seeking."); err != nil {
		return err
	}
	v, err := dec.loadValue()
	if err != nil {
		return err
	}
	_, err = asNumber(v)
	return err
}

// onPlayCtrl 处理 onPlayCtrl：读出控制类型和倍速（缺少就断开），回复 Speed.Notify 并发 StreamEOF；推流源不支持倍速。
func (s *session) onPlayCtrl(dec *amfDecoder) error {
	if _, err := dec.loadValue(); err != nil {
		return err
	}
	ctrl, err := dec.loadValue()
	if err != nil {
		return err
	}
	for _, key := range []string{"ctrlType", "speed"} {
		v, err := field(ctrl, key)
		if err != nil {
			return err
		}
		if _, err := asNumber(v); err != nil {
			return err
		}
	}
	if err := s.sendStatus("level", "status", "code", "NetStream.Speed.Notify", "description", "Speeding"); err != nil {
		return err
	}
	return s.sendUserControl(ucStreamEOF, streamMedia)
}

// onData 只接受两种元数据名称，避免把 @setDataFrame 里的其他事件当作元数据。直接发来的 onMetaData 也能更新元数据。
func (s *session) onData(dec *amfDecoder) error {
	kind, err := dec.loadLeadingString()
	if err != nil {
		return err
	}
	switch kind {
	case "@setDataFrame":
		name, err := dec.loadString()
		if err != nil {
			return err
		}
		if name != "onMetaData" && name != "@onMetaData" {
			// 断开日志要能定位被拒绝的流，只记录应用和流名，避免带出推流参数。
			return errors.New("rtmp: can only set metadata (" + s.logPath() + ")")
		}
		fallthrough
	case "onMetaData":
		meta, err := dec.loadValue()
		if err != nil {
			return err
		}
		s.pushMeta, s.metaSent = meta, false
	default:
		s.log.Debug("未知的数据消息", "name", kind)
	}
	return nil
}

// defaultMetadata 返回推流器没发元数据时使用的默认元数据。
func defaultMetadata() Object {
	return Object{"duration": 0.0, "fileSize": 0.0, "title": "Streamed by " + version.ServerName()}
}

// onMedia 处理推流的音视频包：已经取得推流权就写给媒体源（第一个包之前先设置元数据、补写之前暂存的配置帧）；
// 还没取得推流权时只暂存配置帧；播放连接发来音视频包是非法的。
func (s *session) onMedia(m *message) error {
	pkt := &Packet{Type: m.typ, Timestamp: m.timestamp, Stream: m.stream, ChunkID: m.chunkID, Payload: m.body, rawVideo: m.typ == TypeVideo}
	if s.publisher == nil {
		if s.sub != nil {
			return errors.New("rtmp: 播放器发送了音视频包")
		}
		s.holdConfig(pkt)
		s.log.Warn("推流器在推流成功之前就发送了音视频包")
		return nil
	}
	if !s.metaSent {
		s.metaSent = true
		meta := s.pushMeta
		if meta == nil {
			meta = defaultMetadata()
		}
		if err := s.publisher.SetMetaData(meta); err != nil {
			return err
		}
	}
	for _, p := range slices.Backward(s.preConfig) {
		if err := s.publisher.WritePacket(p); err != nil {
			return err
		}
	}
	s.preConfig = nil
	return s.publisher.WritePacket(pkt)
}

// holdConfig 暂存推流成功之前收到的配置帧：每种类型只保留第一个，补写时按后收到的先写的顺序，和官方版一致。
func (s *session) holdConfig(p *Packet) {
	if !p.IsConfigFrame() {
		return
	}
	if slices.ContainsFunc(s.preConfig, func(q *Packet) bool { return q.Type == p.Type }) {
		return
	}
	s.preConfig = append(s.preConfig, p)
}
