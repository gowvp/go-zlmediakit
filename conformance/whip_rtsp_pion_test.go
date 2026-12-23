package conformance

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/pion/interceptor"
	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	pion "github.com/pion/webrtc/v4"
)

const (
	// whipPionTick 是 Pion 推流端每轮发送的间隔，一轮发一帧视频和三个 20ms 的音频包。
	whipPionTick = time.Second / 15
	// whipPionPayloadSize 给 RTP 与加密头留出空间，避免样片的大帧在网络层分片。
	whipPionPayloadSize = 1100
	// whipPionDescribeRepeat、whipPionDescribeWorkers 是并发 DESCRIBE 的次数和并发数，用来确认同一个 WHIP 源可同时被多个播放端读取。
	whipPionDescribeRepeat  = 5
	whipPionDescribeWorkers = 4
)

// whipPionOpusFrame 是一帧 20ms 的 CELT 静音 Opus 数据，足以让 Opus 轨道被注册。
var whipPionOpusFrame = []byte{0xf8, 0xff, 0xfe}

// whipPionConnection 只注册要发送的编码和默认拦截器，让 offer 带上浏览器常用的 RTP 头扩展。
func whipPionConnection(t *testing.T) *pion.PeerConnection {
	t.Helper()
	var me pion.MediaEngine
	// 只注册推流用到的两种编码，避免 offer 里的备选编码让官方版选到推流端并不发送的编码。
	for _, c := range []struct {
		capab pion.RTPCodecParameters
		kind  pion.RTPCodecType
	}{
		{pion.RTPCodecParameters{RTPCodecCapability: pion.RTPCodecCapability{MimeType: pion.MimeTypeH264, ClockRate: 90000, SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f", RTCPFeedback: []pion.RTCPFeedback{{Type: "transport-cc"}}}, PayloadType: 102}, pion.RTPCodecTypeVideo},
		{pion.RTPCodecParameters{RTPCodecCapability: pion.RTPCodecCapability{MimeType: pion.MimeTypeOpus, ClockRate: 48000, Channels: 2, SDPFmtpLine: "minptime=10;useinbandfec=1", RTCPFeedback: []pion.RTCPFeedback{{Type: "transport-cc"}}}, PayloadType: 111}, pion.RTPCodecTypeAudio},
	} {
		if err := me.RegisterCodec(c.capab, c.kind); err != nil {
			t.Fatal(err)
		}
	}
	reg := &interceptor.Registry{}
	if err := pion.RegisterDefaultInterceptors(&me, reg); err != nil {
		t.Fatal(err)
	}
	var se pion.SettingEngine
	se.SetIncludeLoopbackCandidate(true)
	se.SetNetworkTypes([]pion.NetworkType{pion.NetworkTypeUDP4})
	pc, err := pion.NewAPI(pion.WithSettingEngine(se), pion.WithMediaEngine(&me), pion.WithInterceptorRegistry(reg)).NewPeerConnection(pion.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := pc.Close(); err != nil {
			t.Error(err)
		}
	})
	return pc
}

// whipPionPeer 按 kinds 依次加入 H.264 视频和 Opus 音频，让同类型轨道的顺序能直接从用例名读出来。
func whipPionPeer(t *testing.T, kinds string) (*pion.PeerConnection, []*pion.TrackLocalStaticRTP) {
	t.Helper()
	pc := whipPionConnection(t)
	var tracks []*pion.TrackLocalStaticRTP
	for i, k := range kinds {
		capab := pion.RTPCodecCapability{MimeType: pion.MimeTypeH264, ClockRate: 90000}
		if k == 'a' {
			capab = pion.RTPCodecCapability{MimeType: pion.MimeTypeOpus, ClockRate: 48000, Channels: 2}
		}
		track, err := pion.NewTrackLocalStaticRTP(capab, fmt.Sprintf("%c%d", k, i), "pion")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pc.AddTrack(track); err != nil {
			t.Fatal(err)
		}
		tracks = append(tracks, track)
	}
	return pc, tracks
}

// whipPionConnect 发 WHIP 请求并等连接建立，返回 offer 里对外可见的 extmap 数量（用来证明 offer 确实带了扩展）。
func whipPionConnect(t *testing.T, srv harness.Server, name string, pc *pion.PeerConnection) int {
	t.Helper()
	connected := make(chan struct{})
	var once sync.Once
	pc.OnConnectionStateChange(func(s pion.PeerConnectionState) {
		if s == pion.PeerConnectionStateConnected {
			once.Do(func() { close(connected) })
		}
	})
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := pc.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	code, answer, loc := whipRequest(t, srv.HTTPBaseURL()+whipURL+name, offer.SDP)
	if code != 201 || loc == "" {
		t.Fatal(code, answer)
	}
	if err := pc.SetRemoteDescription(pion.SessionDescription{Type: pion.SDPTypeAnswer, SDP: answer}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-connected:
	case <-time.After(rtcDeadline):
		t.Fatal("等待连接超时")
	}
	return strings.Count(offer.SDP, "a=extmap:")
}

// whipPionSDPFrame 给只检查 SDP 的用例提供注册轨道所需的最小码流，前 10 帧重发 SPS/PPS 确保先发视频轨立即就绪。
func whipPionSDPFrame(n uint32) [][]byte {
	if n < 10 || n%15 == 0 {
		return [][]byte{{0x67, 0x64, 0, 0x0c, 0xac, 0xd9, 0x41, 0x41, 0xfb, 1, 0x10, 0, 0, 3, 0, 0x10, 0, 0, 3, 1, 0xe0, 0xf1, 0x42, 0x99, 0x60}, {0x68, 0xeb, 0xe3, 0xcb, 0x22, 0xc0}, {0x65, 0x80, 0x80}}
	}
	return [][]byte{{0x41, 0x80, 0x80}}
}

// whipPionSend 按轨道顺序发送 H.264 和 Opus，视频由用例选择，单轮耗时与分片总数成正比。
func whipPionSend(t *testing.T, kinds string, tracks []*pion.TrackLocalStaticRTP, frame func(uint32) [][]byte) (stop func()) {
	t.Helper()
	return whipPionSendEdit(t, kinds, tracks, frame, nil)
}

// whipPionSendEdit 和 whipPionSend 一样发送，edit 不为空时在每个包发出前修改它，参数是轨道序号和包。
func whipPionSendEdit(t *testing.T, kinds string, tracks []*pion.TrackLocalStaticRTP, frame func(uint32) [][]byte, edit func(int, *rtp.Packet)) (stop func()) {
	t.Helper()
	quit, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(whipPionTick)
		defer tick.Stop()
		seq := make([]uint16, len(tracks))
		for n := uint32(0); ; n++ {
			select {
			case <-quit:
				return
			case <-tick.C:
			}
			video := frame(n)
			for i, track := range tracks {
				for _, pkt := range whipPionPackets(kinds[i] == 'a', n, &seq[i], video) {
					if edit != nil {
						edit(i, pkt)
					}
					if err := track.WriteRTP(pkt); err != nil && !errClosedPipe(err) {
						t.Error(err)
						return
					}
				}
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() { close(quit) })
		<-done
	}
}

// errClosedPipe 判断发送时连接是否已被关闭，关闭后的写入失败属于正常收尾。
func errClosedPipe(err error) bool {
	return err == io.ErrClosedPipe || strings.Contains(err.Error(), "closed")
}

// whipPionPackets 按媒体时钟生成第 n 轮的 RTP 包，视频同帧的分片共用时间戳，音频每包递增 20 毫秒。
func whipPionPackets(audio bool, n uint32, seq *uint16, video [][]byte) []*rtp.Packet {
	payloads := video
	if audio {
		payloads = [][]byte{whipPionOpusFrame, whipPionOpusFrame, whipPionOpusFrame}
	}
	var out []*rtp.Packet
	for i, p := range payloads {
		*seq++
		ts := n * 6000
		if audio {
			ts = (n*3 + uint32(i)) * 960
		}
		out = append(out, &rtp.Packet{Header: rtp.Header{Version: 2, Marker: i == len(payloads)-1 || audio, SequenceNumber: *seq, Timestamp: ts}, Payload: p})
	}
	return out
}

// whipPionDescribe 发一次 DESCRIBE，出错时返回错误而不是让用例失败，便于在 goroutine 里使用。
func whipPionDescribe(srv harness.Server, name string) ([]string, error) {
	addr := harness.ServerAddr(srv, srv.Ports().RTSP)
	conn, err := net.DialTimeout("tcp", addr, whipRTSPWait)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = conn.Close() // 尽力清理：只发了一次请求
	}()
	if err := conn.SetDeadline(time.Now().Add(whipRTSPWait)); err != nil {
		return nil, err
	}
	if _, err := fmt.Fprintf(conn, "DESCRIBE rtsp://%s/live/%s RTSP/1.0\r\nCSeq: 1\r\nAccept: application/sdp\r\n\r\n", addr, name); err != nil {
		return nil, err
	}
	body, err := whipPionReadBody(bufio.NewReader(conn))
	if err != nil {
		return nil, err
	}
	var media []string
	for line := range strings.SplitSeq(string(body), "\r\n") {
		if strings.HasPrefix(line, "m=") || len(media) > 0 && line != "" {
			media = append(media, line)
		}
	}
	return sortExtmapRuns(media), nil
}

// whipPionReadBody 读完 RTSP 响应头，再按 Content-Length 读出正文。
func whipPionReadBody(r *bufio.Reader) ([]byte, error) {
	length := 0
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		line = strings.TrimSpace(line)
		if line == "" {
			break
		}
		if k, v, ok := strings.Cut(line, ":"); ok && strings.EqualFold(k, "Content-Length") {
			if _, err := fmt.Sscanf(strings.TrimSpace(v), "%d", &length); err != nil {
				return nil, err
			}
		}
	}
	body := make([]byte, length)
	_, err := io.ReadFull(r, body)
	return body, err
}

// sortExtmapRuns 把连续的 a=extmap 行按文本排序。官方版用无序容器保存同名属性，
// 同一份 SDP 里 extmap 行的先后每次启动都可能不同，只比较集合，其余行的顺序仍严格比较。
func sortExtmapRuns(lines []string) []string {
	out := slices.Clone(lines)
	for i := 0; i < len(out); {
		if !strings.HasPrefix(out[i], "a=extmap:") {
			i++
			continue
		}
		j := i
		for j < len(out) && strings.HasPrefix(out[j], "a=extmap:") {
			j++
		}
		slices.Sort(out[i:j])
		i = j
	}
	return out
}

// whipPionDescribeAll 让多个客户端同时反复 DESCRIBE，返回全部结果是否逐行一致和第一份结果。
func whipPionDescribeAll(t *testing.T, srv harness.Server, name string) (bool, []string) {
	t.Helper()
	results := make([][]string, whipPionDescribeWorkers*whipPionDescribeRepeat)
	errs := make([]error, len(results))
	var wg sync.WaitGroup
	for w := range whipPionDescribeWorkers {
		wg.Go(func() {
			for r := range whipPionDescribeRepeat {
				i := w*whipPionDescribeRepeat + r
				results[i], errs[i] = whipPionDescribe(srv, name)
			}
		})
	}
	wg.Wait()
	same := true
	for i := range results {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		same = same && reflect.DeepEqual(results[i], results[0])
	}
	return same, results[0]
}

// whipPionRun 用 Pion 按 kinds 的轨道顺序推 WHIP，等 RTSP 在线后并发 DESCRIBE，推流关闭后确认源被回收。
func whipPionRun(t *testing.T, srv harness.Server, name, kinds string) (any, error) {
	pc, tracks := whipPionPeer(t, kinds)
	extmaps := whipPionConnect(t, srv, name, pc)
	stop := whipPionSend(t, kinds, tracks, whipPionSDPFrame)
	defer stop()
	whipRTSPOnline(t, srv, name, true)
	same, media := whipPionDescribeAll(t, srv, name)
	stop()
	if err := pc.Close(); err != nil {
		t.Fatal(err)
	}
	whipRTSPOnline(t, srv, name, false)
	after, err := whipPionDescribe(srv, name)
	if err != nil {
		t.Fatal(err)
	}
	return map[string]any{"offerHasExtmap": extmaps > 0, "describeConsistent": same, "media": media, "afterStop": after}, nil
}

// TestWHIPRTSPPion 用带 RTP 头扩展的真实 Pion offer 推 WHIP，核对 RTSP DESCRIBE 的媒体段：
// 视频音频各一路时 extmap 与 rtpmap、control 的写法；同类型出现多个媒体段时只对外列出最后一个，序号按所有启用段计数。
// 每个场景还同时做 20 次并发 DESCRIBE，必须逐行一致；推流关闭后源被回收，再次 DESCRIBE 没有媒体段。
func TestWHIPRTSPPion(t *testing.T) {
	for _, tc := range []struct{ name, kinds string }{{"va", "va"}, {"vva", "vva"}, {"vaa", "vaa"}} {
		t.Run(tc.name, func(t *testing.T) {
			c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Name: "TestWHIPRTSPPion_" + tc.name, Mutates: "WHIP 推流后用 RTSP DESCRIBE", Start: harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("rtc", "externIP", "127.0.0.1"), hlsOverlay("general", "maxStreamWaitMS", "500")}}})
			c.Doc("DESCRIBE 结果", func(srv harness.Server) (any, error) { return whipPionRun(t, srv, "whip_pion_"+tc.name, tc.kinds) })
		})
	}
}

// TestWHIPRTSPMultiAudio 在相同的双音轨协商下实际解码，独立于只检查 SDP 的用例，缺少工具时仍能验证信令。
func TestWHIPRTSPMultiAudio(t *testing.T) {
	harness.RequireFFmpeg(t)
	const name, kinds = "whip_pion_vaa", "vaa"
	srv := harness.StartServer(t, harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("rtc", "externIP", "127.0.0.1"), hlsOverlay("general", "maxStreamWaitMS", "500")}})
	frames := rtcProbePackets(t, "h264_slices_320x240_15.h264")
	pay := &codecs.H264Payloader{DisableStapA: true}
	pc, tracks := whipPionPeer(t, kinds)
	whipPionConnect(t, srv, name, pc)
	stop := whipPionSend(t, kinds, tracks, func(n uint32) [][]byte {
		return pay.Payload(whipPionPayloadSize, frames[int(n)%len(frames)].Data)
	})
	defer stop()
	whipRTSPOnline(t, srv, name, true)
	// 官方版曾在双音轨下无法解码，详见 docs/deviations.md。两端都实际读取，Go 版须解出双轨。
	play := whipRTSPDecode(t, srv, name)
	t.Logf("双音轨输入的播放结果 %+v", play)
	want := []whipRTSPStream{
		{Type: "video", Codec: "h264", Width: 320, Height: 240},
		{Type: "audio", Codec: "opus", SampleRate: 48000, Channels: 2},
	}
	if srv.Target() == harness.TargetGo && (!play.VideoOK || !play.AudioOK || !slices.Equal(play.Streams, want)) {
		t.Fatalf("双音轨输入应能解出 H.264 和 Opus，实测 %+v", play)
	}
	stop()
	if err := pc.Close(); err != nil {
		t.Fatal(err)
	}
	whipRTSPOnline(t, srv, name, false)
}
