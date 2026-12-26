package rtmpmedia

import (
	"log/slog"
	"net"
	"slices"
	"strconv"
	"sync"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// pullPeerPrefix 保留官方 RTMP 播放器在来源连接标识里使用的类型名。
const pullPeerPrefix = "mediakit::RtmpPlayerImp-"

// 让 Stream 同时是全局媒体源表里这一路 rtmp 流的来源：getMediaList、getMediaInfo 看到的来源类型、
// 连接地址、轨道和录制状态，以及 close_streams 的关闭，都通过下面这些方法取。
var (
	_ media.Origin        = (*Stream)(nil)
	_ media.TrackProvider = (*Stream)(nil)
	_ media.RecordState   = (*Stream)(nil)
	_ media.LossRater     = (*Stream)(nil)
)

// sockInfo 把推流或播放连接的两端地址转成 media.SockInfo；地址缺失或写法不对时返回 nil。
// 端口解析不出来时取 0，和没有端口信息一样处理。
func sockInfo(p rtmp.Peer) *media.SockInfo {
	if p.Remote == nil || p.Local == nil {
		return nil
	}
	peerIP, peerPort, err := net.SplitHostPort(p.Remote.String())
	if err != nil {
		return nil
	}
	localIP, localPort, err := net.SplitHostPort(p.Local.String())
	if err != nil {
		return nil
	}
	return &media.SockInfo{
		PeerIP: peerIP, PeerPort: parsePort(peerPort),
		LocalIP: localIP, LocalPort: parsePort(localPort),
		Identifier: p.ID,
	}
}

// SetPullPeer 在第一帧登记前记录真实上游地址，每次连接分配新编号，便于客户端区分断线重连。
func (p *Publisher) SetPullPeer(peer rtmp.Peer) {
	s := p.stream
	sock := sockInfo(peer)
	s.reg.mu.Lock()
	defer s.reg.mu.Unlock()
	if sock != nil {
		s.reg.pullID++
		sock.Identifier = pullPeerPrefix + strconv.FormatUint(s.reg.pullID, 10)
	}
	s.sock = sock
}

// SetLossRate 绑定拉流端的丢包率统计。每次重连换新的拉流端，由代理在建好输出后重新绑定；传 nil 表示没有统计。
func (p *Publisher) SetLossRate(rate func(media.TrackType) float32) {
	if rate == nil {
		p.stream.loss.Store(nil)
		return
	}
	p.stream.loss.Store(&rate)
}

// LossRate 实现 media.LossRater：有拉流端统计就返回它的值，没有统计（推流、点播、其他协议的代理）时是 -1，和官方一致。
func (s *Stream) LossRate(t media.TrackType) float32 {
	if fn := s.loss.Load(); fn != nil {
		return (*fn)(t)
	}
	return -1
}

// SnapshotOnChange 直推在释放解包锁后登记，回调可以立即读取首帧状态，避免被后续音视频包覆盖。
func (s *Stream) SnapshotOnChange() bool { return s.Type() == media.OriginRTMPPush }

// RegistLoss 官方直推在所属线程登记，轨道均带 loss。拉流代理仍只在绑定丢包统计时上报。
func (s *Stream) RegistLoss() bool { return s.Type() == media.OriginRTMPPush || s.loss.Load() != nil }

// RegistLossRate 实现 media.RegistLossRater：代理的注册通知直接读拉流端当前的累计值。
func (s *Stream) RegistLossRate(t media.TrackType, _ string) float32 { return s.LossRate(t) }

// parsePort 把端口文字转成数字，不是合法端口时返回 0。
func parsePort(s string) uint16 {
	n, err := strconv.ParseUint(s, 10, 16)
	if err != nil {
		return 0
	}
	return uint16(n)
}

// convertsToOtherProtocols 判断这一路推流的选项是否开了转成别的协议（HLS、MP4、RTSP、TS、fMP4 任意一种）。
// 开了的话，即使轨道已经识别完、播放端走原包直通，也要继续解复用：轨道的帧数、码率、GOP 统计和后面的转协议输出
// 都靠它，官方版在 MultiMediaSourceMuxer 启用时同样继续解复用。RTMP 自己不算，它就是这一路推流本身。
func convertsToOtherProtocols(o media.ProtocolOption) bool {
	return o.EnableHLS || o.EnableHLSFMP4 || o.EnableMP4 || o.EnableRTSP || o.EnableTS || o.EnableFMP4
}

// Type 实现 media.Origin：按实际创建入口区分拉流与推流。
func (s *Stream) Type() media.OriginType {
	if s.playback != nil {
		return media.OriginMP4VOD
	}
	if s.pullURL != "" {
		return media.OriginPull
	}
	return media.OriginRTMPPush
}

// URL 返回真实上游地址。发布回调替换流名时保留原推流地址，避免把派生地址当成来源。
func (s *Stream) URL() string {
	if s.option.StreamReplace != "" && s.Type() == media.OriginRTMPPush {
		return media.MediaInfo{Schema: media.SchemaRTMP, MediaTuple: s.tuple}.URL()
	}
	return s.pullURL
}

// Sock 实现 media.Origin：返回当前推流连接的两端地址；流在等待续推、没有连接时返回上一个连接的地址。
func (s *Stream) Sock() *media.SockInfo {
	s.reg.mu.Lock()
	defer s.reg.mu.Unlock()
	return s.sock
}

// TrackPlayer 把实际播放的网络会话登记在 RTMP 输出的媒体源上（官方版 RTMP 和 HTTP-FLV 观看者都在 rtmp 协议下），
// 内部订阅没有连接信息，不登记。返回注销函数；没有全局媒体源表时没有地方登记，返回 nil。
func (s *Stream) TrackPlayer(peer rtmp.Peer, kind string) func() {
	sock := sockInfo(peer)
	if sock == nil || s.mediaSrc == nil {
		return nil
	}
	return s.mediaSrc.AttachPlayer(media.Player{Sock: *sock, TypeID: kind})
}

// Close 实现 media.Origin：关闭这一路流。先让推流连接以「主动关闭」结束（不触发断线续推），再把流注销，
// 这样连接已经断开、流正在等续推的时候也能被立即关掉。重复调用没有副作用。
func (s *Stream) Close() bool {
	s.reg.mu.Lock()
	closeConn := s.peerClose
	s.reg.mu.Unlock()
	if closeConn != nil {
		closeConn()
	}
	s.reg.drop(s)
	return true
}

// IsRecording 读取共享转协议器当前的输出，FFmpeg 回推可以在流登记后再开启录制。
// 没有接入转协议器的直通流沿用初始 HLS 选项。
func (s *Stream) IsRecording(kind media.RecordKind) bool {
	if s.outputs == nil {
		return kind == media.RecordHLS && s.option.EnableHLS
	}
	switch kind {
	case media.RecordHLS:
		return s.outputs.IsRecording(media.OutputHLS)
	case media.RecordMP4:
		return s.outputs.IsRecording(media.OutputMP4)
	default:
		return false
	}
}

// streamTrack 让 API 持有的轨道始终能读到当前统计。编码类型创建时就已确定，其他操作与本流的解包互斥。
type streamTrack struct {
	media.Track
	mu      *sync.Mutex
	waitAAC bool
}

// Index 透传只读的轨道编号，让补出的静音轨和对应的帧使用同一索引。
func (t streamTrack) Index() int { return media.TrackIndex(t.Track) }

// Ready 在配置写入完成后再检查就绪状态，避免读取不完整的参数。
func (t streamTrack) Ready() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.Track.Ready()
}

// Info 读取同一次写入后的帧数和轨道参数，查询时不用持有登记表的锁。
func (t streamTrack) Info() media.TrackInfo {
	t.mu.Lock()
	defer t.mu.Unlock()
	info := t.Track.Info()
	// 官方转协议轨道收到带 ADTS 的首帧才就绪，解包器单独收到的 AAC 配置不能提前显示。
	if t.waitAAC && info.Frames == 0 {
		info.Ready, info.SampleRate, info.Channels = false, 0, 0
	}
	return info
}

// PlaybackConfig 在解包锁内复制编码参数，确保播放描述不会混用两次发布的配置。
func (t streamTrack) PlaybackConfig() (media.TrackInfo, int, [][]byte) {
	t.mu.Lock()
	defer t.mu.Unlock()
	var params [][]byte
	switch tr := t.Track.(type) {
	case *media.H264Track:
		params = [][]byte{slices.Clone(tr.SPS()), slices.Clone(tr.PPS())}
	case *media.H265Track:
		params = [][]byte{slices.Clone(tr.VPS()), slices.Clone(tr.SPS()), slices.Clone(tr.PPS())}
	case *media.AACTrack:
		params = [][]byte{slices.Clone(tr.Config())}
	}
	return t.Track.Info(), trackBitRate(t.Track), params
}

// Input 保留轨道的写入行为，防止调用方绕过推流端的锁更新统计。
func (t streamTrack) Input(f media.Frame) ([]media.Frame, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.Track.Input(f)
}

// Tracks 实现 media.TrackProvider：返回这一路流识别出的轨道（含补出来的静音 AAC），音频在前、视频在后
// （和官方版 getMediaInfo 的顺序一致）。ready 为真时只返回已就绪的轨道。
func (s *Stream) Tracks(ready bool) []media.Track {
	s.mu.Lock()
	tracks := slices.Clone(s.tracks)
	if s.mute != nil {
		tracks = append(tracks, s.mute.Track())
	} else if s.outputs != nil {
		// 转协议时静音音轨由复用器的 Sink 补出，查询结果里也要有，和官方一致。
		if mt := s.outputs.Sink().MuteTrack(); mt != nil {
			tracks = append(tracks, mt)
		}
	}
	s.mu.Unlock()
	var audio, video []media.Track
	for _, track := range tracks {
		t := streamTrack{Track: track, mu: &s.trackMu}
		t.waitAAC = s.outputs != nil && s.Type() == media.OriginRTMPPush && track.Codec() == media.CodecAAC && t.Index() == int(media.TrackAudio)
		if ready && !t.Ready() {
			continue
		}
		if t.Codec().TrackType() == media.TrackAudio {
			audio = append(audio, t)
		} else {
			video = append(video, t)
		}
	}
	return append(audio, video...)
}

// PlaybackTracks 实现 rtsp.playbackProvider：直推按官方视频优先编号，拉流代理保持音频优先。
// 查询 API 的 Tracks 始终维持音频、视频顺序。
func (s *Stream) PlaybackTracks(ready bool) []media.Track {
	tracks := s.Tracks(ready)
	if s.Type() == media.OriginRTMPPush {
		slices.Reverse(tracks)
	}
	return tracks
}

// addMuteAudioLocked 在轨道全部识别完时，给有视频、没有音频的流补一路静音 AAC：推流选项里 enable_audio 和 add_mute_audio
// 都开着才补，和官方 MediaSink 宣布全部就绪时的做法一致；调用方须持有 s.mu。
func (s *Stream) addMuteAudioLocked() {
	if !s.option.EnableAudio || !s.option.AddMuteAudio {
		return
	}
	hasAudio, hasVideo := false, false
	for _, t := range s.tracks {
		if t.Codec().TrackType() == media.TrackAudio {
			hasAudio = true
		} else {
			hasVideo = true
		}
	}
	if hasAudio || !hasVideo {
		return
	}
	m, err := media.NewMuteAudio()
	if err != nil {
		slog.Warn("创建静音音轨失败", "key", s.key, "err", err)
		return
	}
	s.mute = m
}

// Seek 把各协议的进度控制交给同一个文件读取器，普通直播源不支持。
func (s *Stream) Seek(stamp uint32) bool { return s.playback != nil && s.playback.Seek(stamp) }

// SetSpeed 调整实际读取样本的速度，让各个播放端共享播放时钟。
func (s *Stream) SetSpeed(speed float32) bool { return s.playback != nil && s.playback.SetSpeed(speed) }

// Pause 通过发布时绑定的文件播放器暂停共享时钟，直播源没有这个能力。
func (s *Stream) Pause(paused bool) bool {
	return s.playback != nil && s.playback.Pause(paused)
}
