package conformance

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
	"github.com/gowvp/go-zlmediakit/internal/rtsp"
)

const (
	// proxyDirectGoldenDir 是拉流代理直通用例的金样目录。
	proxyDirectGoldenDir = "../testdata/golden/rtsp/proxy_direct"
	// proxyDirectIdle 是读不到新包就认为这一批结束的空闲时间。
	proxyDirectIdle = 800 * time.Millisecond
	// proxyDirectVideoSSRC 和 proxyDirectAudioSSRC 是上游两条轨道的同步源，直通时应原样到达播放端。
	proxyDirectVideoSSRC = 0x0badcafe
	proxyDirectAudioSSRC = 0x0badbeef
	// proxyDirectFeedInterval 是预热阶段相邻两帧的发送间隔。
	proxyDirectFeedInterval = 40 * time.Millisecond
	// proxyDirectBatchFrames 是播放端接入后再发送的视频帧数。
	proxyDirectBatchFrames = 5
)

// proxyDirectCase 描述一组配置：rtsp.directProxy 的取值和上游推流的 SDP。
type proxyDirectCase struct {
	name     string
	direct   string
	audioPT  int
	audioSDP string
	// audio 生成一个音频包的负载，index 从 0 起。
	audio func(index int) []byte
	// audioStep 是相邻两个音频包的时间戳间隔。
	audioStep uint32
}

// proxyDirectCapture 是金样内容：播放端从代理流上看到的 SDP 和两条轨道的 RTP 包。
type proxyDirectCapture struct {
	SDP    string              `json:"sdp"`
	Tracks []proxyDirectTrack  `json:"tracks"`
	Source []proxyDirectSource `json:"source"`
}

// proxyDirectSource 记录上游发送的包数，方便核对播放端收到的是它的哪一部分。
type proxyDirectSource struct {
	PT      int `json:"pt"`
	Packets int `json:"packets"`
}

// proxyDirectTrack 是一条轨道在播放端收到的包。同步源是否保持用布尔值记录，因为转封装时它是随机的。
type proxyDirectTrack struct {
	Control string              `json:"control"`
	Packets []proxyDirectPacket `json:"packets"`
}

// proxyDirectPacket 是播放端收到的一个 RTP 包。序号和时间戳按本轨道第一个包取差值，因为转封装时起点随机。
type proxyDirectPacket struct {
	PT       int    `json:"pt"`
	Marker   bool   `json:"marker"`
	SeqDiff  int    `json:"seq_diff"`
	TSDiff   int64  `json:"ts_diff"`
	KeepSSRC bool   `json:"keep_ssrc"`
	Payload  string `json:"payload"`
}

// proxyDirectCases 返回直通和转封装两组配置。直通组带上游原样转发的 G.711 音频，转封装组用 AAC，
// 因为转封装路径目前只认 H.264、H.265 和 AAC，不属于本用例要验证的范围。
func proxyDirectCases() []proxyDirectCase {
	au := func(i int) []byte { return rtpDepAAC(rtpDepNAL([]byte{byte(0x20 + i)}, 90)) }
	g711 := func(i int) []byte { return rtpDepNAL([]byte{byte(i)}, 160) }
	return []proxyDirectCase{
		{name: "direct", direct: "1", audioPT: 8, audioSDP: "m=audio 0 RTP/AVP 8\r\na=rtpmap:8 PCMA/8000\r\na=control:streamid=1\r\n", audio: g711, audioStep: 160},
		{
			name: "remux", direct: "0", audioPT: 97, audioSDP: "m=audio 0 RTP/AVP 97\r\na=rtpmap:97 mpeg4-generic/8000/1\r\n" +
				"a=fmtp:97 streamtype=5;profile-level-id=1;mode=AAC-hbr;sizelength=13;indexlength=3;indexdeltalength=3;config=1588\r\na=control:streamid=1\r\n",
			audio: au, audioStep: 1024,
		},
	}
}

// proxyDirectSDP 返回上游推流用的 SDP：一路 H.264 加一路音频。
func proxyDirectSDP(c proxyDirectCase) string {
	return "v=0\r\no=- 0 0 IN IP4 0.0.0.0\r\ns=t\r\nc=IN IP4 0.0.0.0\r\nt=0 0\r\n" +
		"m=video 0 RTP/AVP 96\r\n" + rtpDepH264SDPAttrs + "a=control:streamid=0\r\n" + c.audioSDP
}

// proxyDirectPacketBytes 按指定同步源组出一个 RTP 包，不含交织前缀。
func proxyDirectPacketBytes(pt int, ssrc, ts uint32, seq uint16, marker bool, payload []byte) []byte {
	h := make([]byte, 12, 12+len(payload))
	h[0] = 0x80
	h[1] = byte(pt)
	if marker {
		h[1] |= 0x80
	}
	binary.BigEndian.PutUint16(h[2:], seq)
	binary.BigEndian.PutUint32(h[4:], ts)
	binary.BigEndian.PutUint32(h[8:], ssrc)
	return append(h, payload...)
}

// proxyDirectSender 给两条轨道各维护一套序号，按交织通道 0 和 2 发包。
type proxyDirectSender struct {
	t        *testing.T
	pub      *rtspwire.Publisher
	c        proxyDirectCase
	vSeq     uint16
	aSeq     uint16
	aIndex   int
	aBase    int // 批开始时的 aIndex，音频负载按批内序号生成，保证每次发出的包完全相同
	vFrame   int
	sentPkts map[int][][]byte
}

// video 发一帧视频：关键帧前带 SPS 和 PPS，批内第三帧（index 为 2）拆成多个 FU-A，其余用单个 NAL 包。
// index 是这一帧在本批里的序号，预热阶段随意取值，批内取 0 起的序号，保证每次发出的包完全相同。
func (s *proxyDirectSender) video(key bool, index int) {
	ts := uint32(s.vFrame) * rtpDepFrameTS
	s.vFrame++
	send := func(marker bool, payload []byte) {
		pkt := proxyDirectPacketBytes(96, proxyDirectVideoSSRC, ts, s.vSeq, marker, payload)
		s.vSeq++
		s.sentPkts[96] = append(s.sentPkts[96], pkt)
		if err := s.pub.SendInterleaved(0, pkt); err != nil {
			s.t.Error(err) // 后台协程里不能用 Fatal，写失败会让后面的断言一起失败
		}
	}
	if key {
		sps, pps := proxyDirectParamSets()
		send(false, sps)
		send(false, pps)
		send(true, rtpDepNAL([]byte{0x65, 0x88, 0x84}, 300))
		return
	}
	nal := rtpDepNAL([]byte{0x41, 0x9a, 0x24}, 120)
	if index == 2 {
		parts := rtpDepFUA(rtpDepNAL([]byte{0x41, 0x9a, 0x24}, 900), 400)
		for i, p := range parts {
			send(i == len(parts)-1, p)
		}
		return
	}
	send(true, nal)
}

// proxyDirectParamSets 返回 SDP 里 sprop-parameter-sets 对应的 SPS 和 PPS，随关键帧一起带在码流里。
func proxyDirectParamSets() (sps, pps []byte) {
	sps, err := base64.StdEncoding.DecodeString(rtpDepH264SPS)
	if err != nil {
		panic(err) // 常量，解码失败是代码错误
	}
	pps, err = base64.StdEncoding.DecodeString(rtpDepH264PPS)
	if err != nil {
		panic(err)
	}
	return sps, pps
}

// audioPackets 发 n 个音频包，时间戳按轨道步长递增。
func (s *proxyDirectSender) audioPackets(n int) {
	for range n {
		pkt := proxyDirectPacketBytes(s.c.audioPT, proxyDirectAudioSSRC, uint32(s.aIndex)*s.c.audioStep, s.aSeq, true, s.c.audio(s.aIndex-s.aBase))
		s.aSeq++
		s.aIndex++
		s.sentPkts[s.c.audioPT] = append(s.sentPkts[s.c.audioPT], pkt)
		if err := s.pub.SendInterleaved(2, pkt); err != nil {
			s.t.Error(err) // 同上
		}
	}
}

// feed 在后台按帧间隔持续发送关键帧周期的输入，让代理的拉流端能凑齐轨道并登记流。
// 返回的函数通知后台停下并等它退出，之后才能在同一连接上继续发确定的输入。
func (s *proxyDirectSender) feed(ctx context.Context) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(proxyDirectFeedInterval)
		defer tick.Stop()
		for i := 0; ; i++ {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				s.video(i%proxyDirectBatchFrames == 0, -1)
				s.audioPackets(2)
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// batch 发一组确定的输入：一个关键帧和后续帧，每帧后面穿插音频包。
func (s *proxyDirectSender) batch() {
	s.aBase = s.aIndex
	for i := range proxyDirectBatchFrames {
		s.video(i == 0, i)
		s.audioPackets(2)
	}
}

// TestRTSPProxyDirect 用同一台服务既当上游又当代理：先向它推构造好的 RTP，再让它自己拉自己，
// 对比 RTSP 播放端从代理流上看到的 SDP 和 RTP 包。rtsp.directProxy=1 时应是上游的原包，=0 时是重新打包的结果。
func TestRTSPProxyDirect(t *testing.T) {
	for _, c := range proxyDirectCases() {
		t.Run(c.name, func(t *testing.T) {
			srv := harness.StartServer(t, harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{
				{Section: "protocol", Key: "add_mute_audio", Value: "0"},
				{Section: "protocol", Key: "modify_stamp", Value: "0"},
				{Section: "rtsp", Key: "directProxy", Value: c.direct},
			}})
			checkProxyDirect(t, c, captureProxyDirect(t, srv, c))
		})
	}
}

// captureProxyDirect 完成推流、添加代理、接入播放端、再发一批包并收齐的全过程。
// 允许超长：推流、代理、播放三段共用同一批连接和计数，拆开需要传递很多状态。
func captureProxyDirect(t *testing.T, srv harness.Server, c proxyDirectCase) proxyDirectCapture {
	t.Helper()
	addr := harness.ServerAddr(srv, srv.Ports().RTSP)
	sdp := proxyDirectSDP(c)
	pub, err := rtspwire.NewPublisher(addr, "rtsp://"+addr+"/live/camera")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = pub.Close() // 尽力清理：用例结束后的连接收尾
	}()
	if !pub.Announce(sdp) || pub.SetupAll(sdp) != 2 || !pub.Record() {
		t.Fatalf("推流握手失败 %+v", pub.Steps)
	}
	s := &proxyDirectSender{t: t, pub: pub, c: c, sentPkts: map[int][][]byte{}}
	stopFeed := s.feed(t.Context())
	add := shellAPI(t, srv, "addStreamProxy", "vhost", "__defaultVhost__", "app", "live", "stream", "relay",
		"url", "rtsp://"+addr+"/live/camera", "rtp_type", "0", "retry_count", "0", "enable_hls", "0", "enable_mp4", "0")
	if add["code"] != float64(0) {
		t.Fatalf("添加代理失败 %v", add)
	}
	shellWaitFor(t, "代理 rtsp 流在线", func() bool { return proxyDirectOnline(t, srv) })
	player, err := rtspwire.NewPlayer(addr, "rtsp://"+addr+"/live/relay")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = player.Close() // 尽力清理：用例结束后的连接收尾
	}()
	relaySDP, base, err := player.Describe()
	if err != nil {
		t.Fatal(err)
	}
	channels, controls := proxyDirectSetup(t, player, base, relaySDP)
	if err := player.Play(base); err != nil {
		t.Fatal(err)
	}
	stopFeed()
	proxyDirectRead(t, player, channels)
	vFrom, aFrom := s.vSeq, s.aSeq
	s.batch()
	vTo, aTo := s.vSeq, s.aSeq
	// 官方版会把最后两个音频包留在排序缓冲里，补两个批外的包把批内的包顶出来，批外的包不比较。
	// 这是 docs/deviations.md「RTSP 拉流代理直通：音频排序缓冲」登记的差异，前提是上游包有序。
	s.audioPackets(2)
	got := proxyDirectRead(t, player, channels)
	if c.direct == "1" {
		// 直通模式核对：直通 RTSP 播放者正确计入总观众数，且流量统计（totalBytes 与 bytesSpeed）有效递增
		shellWaitFor(t, "直通拉流观众计数与流量统计有效", func() bool {
			list := shellAPI(t, srv, "getMediaList", "schema", "rtsp", "app", "live", "stream", "relay")
			data, ok := list["data"].([]any)
			if !ok || len(data) == 0 {
				return false
			}
			info := data[0].(map[string]any)
			cnt, _ := info["totalReaderCount"].(float64)
			speed, _ := info["bytesSpeed"].(float64)
			total, _ := info["totalBytes"].(float64)
			return cnt >= 1 && (speed > 0 || total > 0)
		})
		// 直通时包的序号保持原样，只留批内的包；批前遗留和批后补的包到达时机两边不同，不属于比较范围。
		got[channels[0]] = proxyDirectInRange(got[channels[0]], vFrom, vTo)
		got[channels[1]] = proxyDirectInRange(got[channels[1]], aFrom, aTo)
	}
	out := proxyDirectCapture{SDP: relaySDP, Source: []proxyDirectSource{
		{PT: 96, Packets: int(vTo - vFrom)},
		{PT: c.audioPT, Packets: int(aTo - aFrom)},
	}}
	for i, ch := range channels {
		out.Tracks = append(out.Tracks, proxyDirectTrack{Control: controls[i], Packets: proxyDirectNormalize(got[ch])})
	}
	return out
}

// proxyDirectInRange 只保留序号在 [from, to) 内的包。直通时序号和上游相同，所以能用它挑出批内的包。
func proxyDirectInRange(pkts [][]byte, from, to uint16) [][]byte {
	var out [][]byte
	for _, h := range pkts {
		if seq := binary.BigEndian.Uint16(h[2:]); seq-from < to-from {
			out = append(out, h)
		}
	}
	return out
}

// proxyDirectOnline 通过 getMediaInfo 判断代理的 rtsp 输出已有轨道。
func proxyDirectOnline(t *testing.T, srv harness.Server) bool {
	t.Helper()
	m := shellAPI(t, srv, "getMediaInfo", "schema", "rtsp", "vhost", "__defaultVhost__", "app", "live", "stream", "relay")
	tracks, _ := m["tracks"].([]any)
	return len(tracks) > 0
}

// proxyDirectSetup 逐条 SETUP 播放端要的轨道，返回各自的交织通道和 control。
func proxyDirectSetup(t *testing.T, p *rtspwire.Player, base, sdp string) ([]int, []string) {
	t.Helper()
	var channels []int
	var controls []string
	for i, tr := range rtsp.ParseSDP(sdp).AvailableTracks() {
		ch, err := p.Setup(joinControl(base, tr.Control), 2*i)
		if err != nil {
			t.Fatal(err)
		}
		channels = append(channels, ch)
		controls = append(controls, tr.Control)
	}
	if len(channels) == 0 {
		t.Fatalf("代理流没有可用轨道 %s", sdp)
	}
	return channels, controls
}

// proxyDirectRead 读到连接空闲为止，按交织通道收集 RTP 包；RTCP 在奇数通道上，不记。
func proxyDirectRead(t *testing.T, p *rtspwire.Player, channels []int) map[int][][]byte {
	t.Helper()
	got := map[int][][]byte{}
	for {
		f, err := p.ReadFrame(proxyDirectIdle)
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				return got
			}
			t.Fatal(err)
		}
		for _, ch := range channels {
			if f.Channel == ch && len(f.Data) >= 12 {
				got[ch] = append(got[ch], bytes.Clone(f.Data))
			}
		}
	}
}

// proxyDirectNormalize 把收到的包转成金样格式：序号和时间戳取差值，同步源只记是否和上游一致。
func proxyDirectNormalize(pkts [][]byte) []proxyDirectPacket {
	var out []proxyDirectPacket
	var baseSeq uint16
	var baseTS uint32
	for i, h := range pkts {
		seq := binary.BigEndian.Uint16(h[2:])
		ts := binary.BigEndian.Uint32(h[4:])
		if i == 0 {
			baseSeq, baseTS = seq, ts
		}
		ssrc := binary.BigEndian.Uint32(h[8:])
		out = append(out, proxyDirectPacket{
			PT: int(h[1] & 127), Marker: h[1]&128 != 0, SeqDiff: int(seq - baseSeq), TSDiff: int64(int32(ts - baseTS)),
			KeepSSRC: ssrc == proxyDirectVideoSSRC || ssrc == proxyDirectAudioSSRC, Payload: hex.EncodeToString(h[12:]),
		})
	}
	return out
}

// proxyRemuxSummary 是关闭直通时的比对内容：核对 SDP 轨道顺序（视频在前、音频在后）、
// 负载类型 PT（96、97）和 trackID（0、1）与官方版逐行对齐，媒体数据面核对编码集与出包情况。
type proxyRemuxSummary struct {
	Codecs        []string `json:"codecs"`
	MediaTracks   []string `json:"media_tracks"`
	TracksPlayed  int      `json:"tracks_played"`
	SSRCRewritten bool     `json:"ssrc_rewritten"`
}

// summarizeRemux 从完整抓取结果里取出转封装路径的摘要，核验 SDP 轨道顺序与 PT 编号。
func summarizeRemux(got proxyDirectCapture) proxyRemuxSummary {
	out := proxyRemuxSummary{SSRCRewritten: true}
	for _, line := range strings.Split(got.SDP, "\r\n") {
		if strings.HasPrefix(line, "m=") || strings.HasPrefix(line, "a=rtpmap:") || strings.HasPrefix(line, "a=control:trackID=") {
			out.MediaTracks = append(out.MediaTracks, line)
		}
		if rest, ok := strings.CutPrefix(line, "a=rtpmap:"); ok {
			_, name, _ := strings.Cut(rest, " ")
			out.Codecs = append(out.Codecs, name)
		}
	}
	slices.Sort(out.Codecs)
	for _, tr := range got.Tracks {
		if len(tr.Packets) > 0 {
			out.TracksPlayed++
		}
		for _, p := range tr.Packets {
			out.SSRCRewritten = out.SSRCRewritten && !p.KeepSSRC
		}
	}
	return out
}

// checkProxyDirect 录制模式写金样，否则要求和金样逐字相同。直通组逐包比较，转封装组比较摘要。
func checkProxyDirect(t *testing.T, c proxyDirectCase, capture proxyDirectCapture) {
	t.Helper()
	var got any = capture
	if c.direct == "0" {
		got = summarizeRemux(capture)
	}
	raw, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, '\n')
	path := filepath.Join(proxyDirectGoldenDir, c.name+".json")
	if os.Getenv("ZLM_RECORD") == "1" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, want) {
		t.Fatalf("与 %s 不一致\n得到:\n%s", path, raw)
	}
}
