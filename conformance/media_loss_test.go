package conformance

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
	"github.com/pion/interceptor"
	"github.com/pion/rtp"
	pion "github.com/pion/webrtc/v4"
)

const (
	// lossStream 是各用例使用的流名；每个子用例独占一台服务，不会重名。
	lossStream = "loss"
	// lossFirstSeq、lossLastSeq 是推流的起止序号，丢包区间落在中间，保证首尾都收到，期望数不受边界影响。
	lossFirstSeq = 1
	lossLastSeq  = 63
	// lossTailFrom 是缺口之后补发的尾部起点：前面的包发完后停顿一段时间，再发尾部，触发排序缓存放弃等待缺口。
	lossTailFrom = lossLastSeq - 2
	// lossHeadLast 是先发的头部终点：缺口之前的所有包（SPS、PPS、首个 IDR 和后续预测帧），发完流才会登记。
	lossHeadLast = lossGapFrom - 1
	// FLV 标签的固定尺寸与取值：文件头 9 字节、每个标签前后各有 4 字节的 PreviousTagSize、标签头 11 字节。
	lossFLVHeaderSize    = 9
	lossFLVPrevTagSize   = 4
	lossFLVTagHeaderSize = 11
	lossFLVTagVideo      = 9
	// lossFLVKeyFrameAVC 是视频标签首字节：高 4 位 1 表示关键帧，低 4 位 7 表示 AVC。
	lossFLVKeyFrameAVC = 0x17
	// lossFLVAVCNalu 表示 AVC 包类型为 NALU（0 是序列头，不是画面）。
	lossFLVAVCNalu = 1
	// lossLiveSchemas 是停推前已注册的协议数，包括 RTSP、fMP4、RTMP 和 TS。
	lossLiveSchemas = 4
	// lossPacketGap 用逐包发送绕开 Go 版突发推流偶发不上线的问题，根因由 ZLM-153 跟踪。
	lossPacketGap = 2 * time.Millisecond
	// lossTailPause 比官方版和 Go 版的排序等待上限（1 秒、3 秒重传窗口）都长，是推流端的刺激节奏，不是等结果。
	lossTailPause = 3500 * time.Millisecond
	// lossGapFrom、lossGapTo 是被丢弃的序号闭区间，共 6 个包，占 60 个的 10%。
	lossGapFrom = 10
	lossGapTo   = 15
	// lossKeyFrames 是等待的关键帧数：开头和最后各一个 IDR。最后的 IDR 到齐，说明前面所有包都已经处理完。
	lossKeyFrames = 2
	// lossAudioPackets 是 RTSP 上游音频包数，音频不丢包。
	lossAudioPackets = 40
	// lossPollTimeout 覆盖官方版在缺包后等待重传的时间（rtc.nackMaxMS 默认 3 秒）再加推流和处理耗时。
	lossPollTimeout = 20 * time.Second
	// lossPollInterval 是轮询接口的间隔，是否到齐由接口内容判断。
	lossPollInterval = 100 * time.Millisecond
	// lossVideoType、lossAudioType 是 getMediaInfo 轨道里 codec_type 的取值。
	lossVideoType = 0
	lossAudioType = 1
)

// lossRTCStart 让服务把本机回环地址作为 ICE 候选，并让首条轨道立刻登记，不等待另一路轨道。
func lossRTCStart() harness.StartOptions {
	return harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{
		hlsOverlay("rtc", "externIP", "127.0.0.1"), hlsOverlay("general", "wait_add_track_ms", "0"),
	}}
}

// lossTrack 从 getMediaInfo 或 getMediaList 的轨道数组里取出某类轨道，没有时返回 nil。
func lossTrack(tracks []any, codecType int) map[string]any {
	for _, raw := range tracks {
		if tr, ok := raw.(map[string]any); ok && tr["codec_type"] == float64(codecType) {
			return tr
		}
	}
	return nil
}

// lossMediaTracks 查某个协议下这路流的轨道。info 为真用 getMediaInfo（带 loss 字段，会消耗区间统计），
// 否则用 getMediaList（官方版里一般不带 loss，不消耗统计，用来等数据到齐）。流不存在时返回 nil。
func lossMediaTracks(t *testing.T, srv harness.Server, info bool, schema string) []any {
	t.Helper()
	kv := []string{"schema", schema, "vhost", "__defaultVhost__", "app", "live", "stream", lossStream}
	if info {
		res := shellAPI(t, srv, "getMediaInfo", kv...)
		tracks, _ := res["tracks"].([]any)
		return tracks
	}
	res := shellAPI(t, srv, "getMediaList", kv...)
	list, _ := res["data"].([]any)
	if len(list) == 0 {
		return nil
	}
	item, _ := list[0].(map[string]any)
	tracks, _ := item["tracks"].([]any)
	return tracks
}

// lossWaitKeyFrames 轮询到视频关键帧数达到 want，期间不调用 getMediaInfo，避免提前消耗区间统计。
// 缺包后解码器会丢弃后续预测帧直到下一个关键帧，所以用最后一个 IDR 作为「全部到齐」的标志，而不是总帧数。
func lossWaitKeyFrames(t *testing.T, srv harness.Server, schema string, want int) {
	t.Helper()
	deadline := time.Now().Add(lossPollTimeout)
	for {
		if tr := lossTrack(lossMediaTracks(t, srv, false, schema), lossVideoType); tr != nil {
			if keys, _ := tr["key_frames"].(float64); int(keys) >= want {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("%v 内视频关键帧数没有到 %d：%v", lossPollTimeout, want, lossMediaTracks(t, srv, false, schema))
		}
		time.Sleep(lossPollInterval) // 轮询间隔，不是等结果：是否到齐由关键帧数判断，上面有总时限
	}
}

// lossOnline 用 isMediaOnline 查流是否在线。这个接口只看流是否登记，不读轨道，也就不会消耗区间丢包统计。
func lossOnline(t *testing.T, srv harness.Server) bool {
	t.Helper()
	res := shellAPI(t, srv, "isMediaOnline", "schema", "rtmp", "vhost", "__defaultVhost__", "app", "live", "stream", lossStream)
	online, _ := res["online"].(bool)
	return online
}

// lossWaitOnline 轮询到流的在线状态等于 want，在线状态由 isMediaOnline 返回，不会消耗区间丢包统计。
func lossWaitOnline(t *testing.T, srv harness.Server, want bool) {
	t.Helper()
	deadline := time.Now().Add(lossPollTimeout)
	for lossOnline(t, srv) != want {
		if time.Now().After(deadline) {
			t.Fatalf("%v 内流在线状态没有变成 %v", lossPollTimeout, want)
		}
		time.Sleep(lossPollInterval) // 轮询间隔，不是等结果：在线状态由接口内容判断，上面有总时限
	}
}

// lossFLVKeyFrames 用 HTTP-FLV 播放这路流并统计收到的视频关键帧数。播放端只读流，不会碰丢包统计，
// 又能确认推流端发出的最后一个关键帧已经走完整条处理链路。读取在用例结束时取消。
func lossFLVKeyFrames(t *testing.T, srv harness.Server) *atomic.Int32 {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.HTTPBaseURL()+"/live/"+lossStream+".live.flv", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatal("HTTP-FLV 播放失败", resp.StatusCode)
	}
	count := &atomic.Int32{}
	go func() {
		defer resp.Body.Close() //nolint:errcheck // 尽力清理：只读响应体，用例结束时连接会被取消
		lossReadFLV(resp.Body, count)
	}()
	return count
}

// lossReadFLV 逐个读 FLV 标签，遇到 H264 的关键帧数据标签就计数；读到错误或结束就返回。
func lossReadFLV(r io.Reader, count *atomic.Int32) {
	if _, err := io.CopyN(io.Discard, r, lossFLVHeaderSize+lossFLVPrevTagSize); err != nil {
		return
	}
	head := make([]byte, lossFLVTagHeaderSize)
	for {
		if _, err := io.ReadFull(r, head); err != nil {
			return
		}
		size := int64(head[1])<<16 | int64(head[2])<<8 | int64(head[3])
		body := make([]byte, size)
		if _, err := io.ReadFull(r, body); err != nil {
			return
		}
		if head[0] == lossFLVTagVideo && size >= 2 && body[0] == lossFLVKeyFrameAVC && body[1] == lossFLVAVCNalu {
			count.Add(1)
		}
		if _, err := io.CopyN(io.Discard, r, lossFLVPrevTagSize); err != nil {
			return
		}
	}
}

// lossPush 推完整条视频，并等到最后一个关键帧到达服务端。先发缺口之前的包让流登记，
// 再挂上 HTTP-FLV 播放端，之后发剩下的包；播放端数到 lossKeyFrames 个关键帧才算全部处理完。
func lossPush(t *testing.T, srv harness.Server, track *pion.TrackLocalStaticRTP, gap bool) {
	t.Helper()
	lossSendVideo(t, track, gap, lossFirstSeq, lossHeadLast)
	lossWaitOnline(t, srv, true)
	keys := lossFLVKeyFrames(t, srv)
	lossSendVideo(t, track, gap, lossHeadLast+1, lossLastSeq)
	deadline := time.Now().Add(lossPollTimeout)
	for int(keys.Load()) < lossKeyFrames {
		if time.Now().After(deadline) {
			t.Fatalf("%v 内 HTTP-FLV 关键帧数没有到 %d：%d", lossPollTimeout, lossKeyFrames, keys.Load())
		}
		time.Sleep(lossPollInterval) // 轮询间隔，不是等结果：是否到齐由关键帧数判断，上面有总时限
	}
}

// lossValue 取一条轨道的 loss 字段；字段不存在时返回 "absent"，用来区分「没有统计」和「统计为 0」。
func lossValue(tracks []any, codecType int) any {
	tr := lossTrack(tracks, codecType)
	if tr == nil {
		return "noTrack"
	}
	v, ok := tr["loss"]
	if !ok {
		return "absent"
	}
	return v
}

// lossVideoNAL 按序号选 NAL：1 是 SPS，2 是 PPS，3 和最后一个是 IDR，其余是预测帧。
func lossVideoNAL(seq int) []byte {
	switch seq {
	case 1:
		return w.H264SPS()
	case 2:
		return w.H264PPS()
	case 3, lossTailFrom:
		return w.H264IDR()
	}
	return w.H264P()
}

// lossSendVideo 向 WHIP 推流轨道写入序号 [from, to] 的 H264 包，gap 为真时跳过 [lossGapFrom, lossGapTo]。
// 有缺口时，缺口之后先发到尾部之前，停顿 lossTailPause 再发尾部：排序缓存只在新包到来时才判断是否放弃等待，
// 所以尾部的第一个包会让缺口被确认丢失，之后的关键帧才能被统计到。
func lossSendVideo(t *testing.T, track *pion.TrackLocalStaticRTP, gap bool, from, to int) {
	t.Helper()
	for seq := from; seq <= to; seq++ {
		if gap && seq >= lossGapFrom && seq <= lossGapTo {
			continue
		}
		if gap && seq == lossTailFrom {
			time.Sleep(lossTailPause)
		}
		pkt := &rtp.Packet{Header: rtp.Header{Version: 2, Marker: seq >= 3, SequenceNumber: uint16(seq), Timestamp: uint32(max(seq-3, 0)) * 3000}, Payload: lossVideoNAL(seq)}
		if err := track.WriteRTP(pkt); err != nil {
			t.Fatal(err)
		}
		time.Sleep(lossPacketGap) // 推流节奏，不是等结果：逐包发送，避免一次突发里的包在接收端被重排
	}
}

// lossPeer 创建只含一路 H264 发送轨道的 Pion 连接，用例结束时关闭。
// 不建数据通道：官方版不会应答 SCTP，带数据通道的握手永远等不到。
func lossPeer(t *testing.T, name string) (*pion.PeerConnection, *pion.TrackLocalStaticRTP) {
	t.Helper()
	var se pion.SettingEngine
	se.SetIncludeLoopbackCandidate(true)
	se.SetNetworkTypes([]pion.NetworkType{pion.NetworkTypeUDP4})
	pc, err := pion.NewAPI(pion.WithSettingEngine(se), pion.WithInterceptorRegistry(&interceptor.Registry{})).NewPeerConnection(pion.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pc.Close() }) // 尽力清理：用例里可能已主动关闭
	track, err := pion.NewTrackLocalStaticRTP(pion.RTPCodecCapability{MimeType: pion.MimeTypeH264, ClockRate: 90000}, "video", name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pc.AddTrack(track); err != nil {
		t.Fatal(err)
	}
	return pc, track
}

// lossPublisher 通过 WHIP 创建只含一路 H264 的推流连接，等 DTLS 连通后返回。
func lossPublisher(t *testing.T, srv harness.Server, name string) (*pion.PeerConnection, *pion.TrackLocalStaticRTP) {
	t.Helper()
	pc, track := lossPeer(t, name)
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
		t.Fatal(code, answer, loc)
	}
	if err := pc.SetRemoteDescription(pion.SessionDescription{Type: pion.SDPTypeAnswer, SDP: answer}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-connected:
	case <-time.After(rtcDeadline):
		t.Fatal("等待握手超时")
	}
	return pc, track
}

// TestMediaInfoLossWebRTC 用真实 WHIP 推流在视频上制造 10% 的序号缺口，核对 getMediaInfo 的区间丢包率：
// 第一次查询得到整数百分比，紧接着第二次区间内没有新包，应回到 -1。
func TestMediaInfoLossWebRTC(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Name: "TestMediaInfoLossWebRTC", Mutates: "WHIP 推流并查询丢包率", Start: lossRTCStart()})
	c.Doc("loss", func(srv harness.Server) (any, error) {
		_, track := lossPublisher(t, srv, lossStream)
		lossPush(t, srv, track, true)
		out := map[string]any{}
		out["first"] = lossValue(lossMediaTracks(t, srv, true, "rtsp"), lossVideoType)
		out["second"] = lossValue(lossMediaTracks(t, srv, true, "rtsp"), lossVideoType)
		return out, nil
	})
}

// TestMediaInfoLossWebRTCReconnect 先推一路有缺口的流并查询，断开后再推一路完整的流，第二次的丢包率必须从零开始。
func TestMediaInfoLossWebRTCReconnect(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Name: "TestMediaInfoLossWebRTCReconnect", Mutates: "WHIP 推流、断开、再推流并查询丢包率", Start: lossRTCStart()})
	c.Doc("loss", func(srv harness.Server) (any, error) {
		out := map[string]any{}
		pc, track := lossPublisher(t, srv, lossStream)
		lossPush(t, srv, track, true)
		out["lossy"] = lossValue(lossMediaTracks(t, srv, true, "rtsp"), lossVideoType)
		if err := pc.Close(); err != nil {
			t.Fatal(err)
		}
		lossWaitOnline(t, srv, false)
		_, track = lossPublisher(t, srv, lossStream)
		lossPush(t, srv, track, false)
		out["clean"] = lossValue(lossMediaTracks(t, srv, true, "rtsp"), lossVideoType)
		return out, nil
	})
}

// lossUpstream 是测试自己的 RTSP 摄像头：TCP 交织，一路 H264 加一路 AAC，视频丢掉固定序号，音频不丢。
type lossUpstream struct {
	ln   net.Listener
	mu   sync.Mutex
	conn []net.Conn
	// plan 按连接序号（从 1 起）决定这次连接缺哪一路的包。
	plan func(n int) lossPlan
	// served 是已经收到 PLAY 并发完包的连接数。
	served atomic.Int32
	// release 非空时，第一条连接发完包后保持不动，直到它被关闭才断开，用来制造代理重连；done 在用例结束时关闭。
	release chan struct{}
	done    chan struct{}
}

// lossPlan 说明一次上游连接里视频、音频分别是否缺 [lossGapFrom, lossGapTo] 的包。
type lossPlan struct{ videoGap, audioGap bool }

// lossSDP 声明 H264 视频和 AAC 音频，参数取自真实素材。
func lossSDP() string {
	sprop := base64.StdEncoding.EncodeToString(w.H264SPS()) + "," + base64.StdEncoding.EncodeToString(w.H264PPS())
	return "v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=cam\r\nc=IN IP4 0.0.0.0\r\nt=0 0\r\na=control:*\r\n" +
		"m=video 0 RTP/AVP 96\r\na=rtpmap:96 H264/90000\r\na=fmtp:96 packetization-mode=1;sprop-parameter-sets=" + sprop + "\r\na=control:trackID=0\r\n" +
		"m=audio 0 RTP/AVP 97\r\na=rtpmap:97 mpeg4-generic/44100/1\r\na=fmtp:97 streamtype=5;mode=AAC-hbr;config=1208;sizelength=13;indexlength=3;indexdeltalength=3\r\na=control:trackID=1\r\n"
}

// lossRTP 拼一个 RTP 包，pt 是负载类型，ssrc 区分两路。
func lossRTP(pt uint8, marker bool, seq uint16, stamp, ssrc uint32, payload []byte) []byte {
	head := make([]byte, 12, 12+len(payload))
	head[0], head[1] = 0x80, pt
	if marker {
		head[1] |= 0x80
	}
	binary.BigEndian.PutUint16(head[2:], seq)
	binary.BigEndian.PutUint32(head[4:], stamp)
	binary.BigEndian.PutUint32(head[8:], ssrc)
	return append(head, payload...)
}

// lossFrame 加上 TCP 交织前缀。
func lossFrame(ch byte, pkt []byte) []byte {
	out := []byte{'$', ch, byte(len(pkt) >> 8), byte(len(pkt))}
	return append(out, pkt...)
}

// lossAAC 把一帧假的 AAC 数据封成 AAC-hbr 的 RTP 负载：AU 头长度 16 位，加一个 13 位大小的 AU 头。
func lossAAC() []byte {
	data := []byte{0x21, 0x10, 0x04, 0x60, 0x8c, 0x1c}
	hdr := []byte{0x00, 0x10, byte(len(data) >> 5), byte(len(data) << 3)}
	return append(hdr, data...)
}

// readRequest 读出一个 RTSP 请求的请求行和 CSeq，读到连接结束时返回错误。
func readRequest(r *textproto.Reader) (line, cseq string, err error) {
	if line, err = r.ReadLine(); err != nil {
		return "", "", err
	}
	for {
		h, err := r.ReadLine()
		if err != nil {
			return "", "", err
		}
		if h == "" {
			return line, cseq, nil
		}
		if k, v, ok := strings.Cut(h, ":"); ok && strings.EqualFold(k, "CSeq") {
			cseq = strings.TrimSpace(v)
		}
	}
}

// lossReply 按请求方法给出响应的附加头和正文。
func lossReply(method, line string) (body, extra string) {
	switch method {
	case "OPTIONS":
		extra = "Public: OPTIONS, DESCRIBE, SETUP, PLAY, TEARDOWN\r\n"
	case "DESCRIBE":
		body = lossSDP()
		extra = "Content-Type: application/sdp\r\nContent-Base: rtsp://upstream/live/cam/\r\nContent-Length: " + strconv.Itoa(len(body)) + "\r\n"
	case "SETUP":
		ch := "0-1"
		if strings.Contains(line, "trackID=1") {
			ch = "2-3"
		}
		extra = "Session: 12345678\r\nTransport: RTP/AVP/TCP;unicast;interleaved=" + ch + "\r\n"
	case "PLAY":
		extra = "Session: 12345678\r\nRTP-Info: url=trackID=0;seq=1,url=trackID=1;seq=1\r\n"
	}
	return body, extra
}

// serve 处理一条 RTSP 连接：回答 OPTIONS、DESCRIBE、SETUP、PLAY，PLAY 之后一次性写出全部 RTP 包，再保持连接直到对端断开。
func (u *lossUpstream) serve(c net.Conn) {
	defer c.Close() // 尽力清理：连接结束就回收
	r := textproto.NewReader(bufio.NewReader(c))
	for {
		line, cseq, err := readRequest(r)
		if err != nil {
			return
		}
		method, _, _ := strings.Cut(line, " ")
		body, extra := lossReply(method, line)
		if _, err := fmt.Fprintf(c, "RTSP/1.0 200 OK\r\nCSeq: %s\r\n%s\r\n%s", cseq, extra, body); err != nil {
			return
		}
		if method == "PLAY" && u.stream(c) && u.release != nil {
			select {
			case <-u.release:
				return
			case <-u.done:
				return
			}
		}
		if method == "TEARDOWN" {
			return
		}
	}
}

// stream 在 PLAY 之后发出固定的包，按本次连接的计划让视频或音频缺 [lossGapFrom, lossGapTo]；返回这是否是第一条连接。
func (u *lossUpstream) stream(c net.Conn) bool {
	n := int(u.served.Add(1))
	plan := u.plan(n)
	var buf []byte
	for seq := lossFirstSeq; seq <= lossLastSeq; seq++ {
		if plan.videoGap && seq >= lossGapFrom && seq <= lossGapTo {
			continue
		}
		payload := lossVideoNAL(seq)
		buf = append(buf, lossFrame(0, lossRTP(96, seq >= 3, uint16(seq), uint32(max(seq-3, 0))*3000, 0x11111111, payload))...)
	}
	for i := range lossAudioPackets {
		if plan.audioGap && i+1 >= lossGapFrom && i+1 <= lossGapTo {
			continue
		}
		buf = append(buf, lossFrame(2, lossRTP(97, true, uint16(i+1), uint32(i)*1024, 0x22222222, lossAAC()))...)
	}
	_, _ = c.Write(buf) // 尽力清理：写失败说明对端已断开，后面的读会退出
	return n == 1
}

// startLossUpstream 监听本机随机端口，每个连接一个协程。
func startLossUpstream(t *testing.T, plan func(n int) lossPlan) *lossUpstream {
	t.Helper()
	ln, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	u := &lossUpstream{ln: ln, plan: plan, done: make(chan struct{})}
	t.Cleanup(func() {
		close(u.done)
		_ = ln.Close() // 尽力清理：回收测试监听端口
		u.mu.Lock()
		defer u.mu.Unlock()
		for _, c := range u.conn {
			_ = c.Close() // 尽力清理：回收残留连接
		}
	})
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			u.mu.Lock()
			u.conn = append(u.conn, c)
			u.mu.Unlock()
			go u.serve(c)
		}
	}()
	return u
}

// lossProxyURL 返回被测服务拉流用的上游地址：官方版跑在容器里，要通过宿主别名访问。
func lossProxyURL(srv harness.Server, u *lossUpstream) string {
	name := "127.0.0.1"
	if srv.Target() == harness.TargetOracle {
		name = "host.docker.internal"
	}
	return "rtsp://" + net.JoinHostPort(name, strconv.Itoa(u.ln.Addr().(*net.TCPAddr).Port)) + "/live/cam"
}

// lossAddProxy 通过 addStreamProxy 让被测服务拉上游的 RTSP，TCP 方式，不重试。
func lossAddProxy(t *testing.T, srv harness.Server, raw string, extra ...string) {
	t.Helper()
	q := url.Values{"secret": {srv.Secret()}, "vhost": {"__defaultVhost__"}, "app": {"live"}, "stream": {lossStream}, "url": {raw}, "rtp_type": {"0"}, "retry_count": {"0"}}
	for i := 0; i+1 < len(extra); i += 2 {
		q.Set(extra[i], extra[i+1])
	}
	ctx, cancel := context.WithTimeout(t.Context(), lossPollTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.HTTPBaseURL()+"/index/api/addStreamProxy?"+q.Encode(), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close() // 尽力清理：结果由轮询媒体列表确认
}

// TestMediaInfoLossRTSPProxy 用测试自己的 RTSP 摄像头（视频 10% 序号缺口、音频完整）经 addStreamProxy 接入，
// 官方版 RTSP 拉流代理按轨道返回累计丢包比例（0 到 1，不是百分数），反复查询结果不变；其他协议的代理没有统计时仍是 -1。
func TestMediaInfoLossRTSPProxy(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Name: "TestMediaInfoLossRTSPProxy", Mutates: "拉流代理并查询丢包率"})
	c.Doc("loss", func(srv harness.Server) (any, error) {
		up := startLossUpstream(t, func(int) lossPlan { return lossPlan{videoGap: true} })
		lossAddProxy(t, srv, lossProxyURL(srv, up))
		lossWaitKeyFrames(t, srv, "rtmp", lossKeyFrames)
		out := map[string]any{}
		for _, schema := range []string{"rtmp", "rtsp"} {
			tracks := lossMediaTracks(t, srv, true, schema)
			out[schema] = map[string]any{"video": lossValue(tracks, lossVideoType), "audio": lossValue(tracks, lossAudioType)}
		}
		again := lossMediaTracks(t, srv, true, "rtmp")
		out["rtmpAgain"] = map[string]any{"video": lossValue(again, lossVideoType), "audio": lossValue(again, lossAudioType)}
		return out, nil
	})
}

// lossListTracks 用 getMediaList 查 rtsp 协议下的轨道。stream 为空时不带流名过滤，返回列表里同名流的轨道；没有时返回 nil。
func lossListTracks(t *testing.T, srv harness.Server, stream string) []any {
	t.Helper()
	kv := []string{"schema", "rtsp", "vhost", "__defaultVhost__", "app", "live"}
	if stream != "" {
		kv = append(kv, "stream", stream)
	}
	list, _ := shellAPI(t, srv, "getMediaList", kv...)["data"].([]any)
	for _, raw := range list {
		if item, _ := raw.(map[string]any); item["stream"] == lossStream {
			tracks, _ := item["tracks"].([]any)
			return tracks
		}
	}
	return nil
}

// lossKind 把 loss 字段归类成「number」或原样的 absent、noTrack，用来只比较字段是否存在。
func lossKind(v any) any {
	if _, ok := v.(float64); ok {
		return "number"
	}
	return v
}

// lossPair 把视频和音频轨道的 loss 字段放在一起，方便整体比较。
func lossPair(tracks []any) map[string]any {
	return map[string]any{"video": lossValue(tracks, lossVideoType), "audio": lossValue(tracks, lossAudioType)}
}

// lossHookEvents 取出 on_stream_changed 收到的两条通知（注册、注销），记下各自视频轨道里的 loss 字段。
// 这里只关心视频轨道的 loss 字段；通知里的轨道内容、hls 注册位置由 TestStreamChangedWHIPRegist 核对。
func lossHookEvents(t *testing.T, h *harness.HookServer) map[string]any {
	t.Helper()
	calls, err := h.WaitFor(whipChanged, 2, rtcDeadline)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]any{}
	for _, call := range calls[:2] {
		var obj map[string]any
		if err := json.Unmarshal(call.Body, &obj); err != nil {
			t.Fatal(err)
		}
		tracks, _ := obj["tracks"].([]any)
		out[fmt.Sprint("regist=", obj["regist"])] = map[string]any{"video": lossValue(tracks, lossVideoType)}
	}
	return out
}

// TestMediaInfoLossWebRTCViews 在同一路带缺口的 WHIP 流上，按「单条 getMediaList、多条 getMediaList、getMediaInfo」的顺序查询，
// 核对列表是否带 loss 字段、列表查询是否会消耗区间统计（后面的 getMediaInfo 看到的值），以及 on_stream_changed 通知里的 loss 字段。
func TestMediaInfoLossWebRTCViews(t *testing.T) {
	for _, tc := range []struct{ name, stream string }{{"single", lossStream}, {"multi", ""}} {
		t.Run(tc.name, func(t *testing.T) {
			h := harness.StartHookServer(t)
			start := lossRTCStart()
			start.Hook, start.HookNames = h, []string{"on_stream_changed"}
			// 单独观察 RTSP 首包通知，默认多协议通知见 TestMediaInfoLossWebRTCDefault。
			start.ExtraOverlays = append(start.ExtraOverlays, hlsOverlay("hook", "stream_changed_schemas", "rtsp"))
			c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Name: "TestMediaInfoLossWebRTCViews_" + tc.name, Mutates: "WHIP 推流并按不同接口查询丢包率", Start: start})
			c.Doc("loss", func(srv harness.Server) (any, error) {
				pc, track := lossPublisher(t, srv, lossStream)
				lossPush(t, srv, track, true)
				out := map[string]any{"list": lossPair(lossListTracks(t, srv, tc.stream))}
				out["info1"] = lossPair(lossMediaTracks(t, srv, true, "rtsp"))
				out["info2"] = lossPair(lossMediaTracks(t, srv, true, "rtsp"))
				if err := pc.Close(); err != nil {
					t.Fatal(err)
				}
				lossWaitOnline(t, srv, false)
				out["hook"] = lossHookEvents(t, h)
				return out, nil
			})
		})
	}
}

// TestMediaInfoLossRTSPProxyAudio 上游只有音频缺 6/40 个包、视频完整：音频轨道的累计丢包比例单独上升，视频仍是 0，
// 核对按轨道类型分别统计，而不是只看视频。
func TestMediaInfoLossRTSPProxyAudio(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Name: "TestMediaInfoLossRTSPProxyAudio", Mutates: "拉流代理并查询音频丢包率"})
	c.Doc("loss", func(srv harness.Server) (any, error) {
		up := startLossUpstream(t, func(int) lossPlan { return lossPlan{audioGap: true} })
		lossAddProxy(t, srv, lossProxyURL(srv, up))
		lossWaitKeyFrames(t, srv, "rtmp", lossKeyFrames)
		out := map[string]any{}
		for _, schema := range []string{"rtmp", "rtsp"} {
			out[schema] = lossPair(lossMediaTracks(t, srv, true, schema))
		}
		return out, nil
	})
}

// TestMediaInfoLossRTSPProxyReconnect 上游第一次连接视频缺包，查询后主动断开，代理按 retry_count=-1 重连；
// 第二次连接完整，重连后的统计必须只反映新连接，不能沿用上一次的丢包。
func TestMediaInfoLossRTSPProxyReconnect(t *testing.T) {
	h := harness.StartHookServer(t)
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Name: "TestMediaInfoLossRTSPProxyReconnect", Mutates: "拉流代理断线重连后查询丢包率", Start: harness.StartOptions{
		Hook: h, HookNames: []string{"on_stream_changed"},
		ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("hook", "stream_changed_schemas", "rtsp")},
	}})
	c.Doc("loss", func(srv harness.Server) (any, error) {
		up := startLossUpstream(t, func(n int) lossPlan { return lossPlan{videoGap: n == 1} })
		up.release = make(chan struct{})
		lossAddProxy(t, srv, lossProxyURL(srv, up), "retry_count", "-1")
		lossWaitKeyFrames(t, srv, "rtmp", lossKeyFrames)
		out := map[string]any{"lossy": lossPair(lossMediaTracks(t, srv, true, "rtmp"))}
		close(up.release)
		deadline := time.Now().Add(lossPollTimeout)
		for up.served.Load() < 2 {
			if time.Now().After(deadline) {
				t.Fatalf("%v 内代理没有重连上游", lossPollTimeout)
			}
			time.Sleep(lossPollInterval) // 轮询间隔，不是等结果：重连次数由上游计数判断，上面有总时限
		}
		lossWaitKeyFrames(t, srv, "rtmp", lossKeyFrames)
		out["clean"] = lossPair(lossMediaTracks(t, srv, true, "rtmp"))
		out["hook"] = lossRegistEvents(t, h, 3)
		return out, nil
	})
}

// lossRegistEvents 取出前 n 条 on_stream_changed 通知，按到达顺序排列；注册通知只记 loss 字段是否存在、是不是数字：
// 官方在注册当时读累计值（此时上游的缺口还没到），Go 版的通知在稍后生成，数值不同，详见 docs/deviations.md。
func lossRegistEvents(t *testing.T, h *harness.HookServer, n int) []any {
	t.Helper()
	calls, err := h.WaitFor(whipChanged, n, rtcDeadline)
	if err != nil {
		t.Fatal(err)
	}
	var out []any
	for _, call := range calls[:n] {
		var obj map[string]any
		if err := json.Unmarshal(call.Body, &obj); err != nil {
			t.Fatal(err)
		}
		tracks, _ := obj["tracks"].([]any)
		if obj["regist"] == true {
			out = append(out, map[string]any{"video": lossKind(lossValue(tracks, lossVideoType)), "audio": lossKind(lossValue(tracks, lossAudioType))})
		} else {
			out = append(out, "unregist")
		}
	}
	return out
}

// TestMediaInfoLossWebRTCDefault 保留默认的通知协议范围，核对多个注册通知消费区间之后的真实丢包率。
func TestMediaInfoLossWebRTCDefault(t *testing.T) {
	h := harness.StartHookServer(t)
	start := lossRTCStart()
	start.Hook, start.HookNames = h, []string{"on_stream_changed"}
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Name: "TestMediaInfoLossWebRTCDefault", Mutates: "WHIP 推流并查询多协议注册后的丢包率", Start: start})
	c.Doc("loss", func(srv harness.Server) (any, error) {
		pc, track := lossPublisher(t, srv, lossStream)
		lossPush(t, srv, track, true)
		out := map[string]any{"info1": lossPair(lossMediaTracks(t, srv, true, "rtsp"))}
		out["info2"] = lossPair(lossMediaTracks(t, srv, true, "rtsp"))
		out["hook"] = lossRegistrations(t, h, lossLiveSchemas)
		return out, pc.Close()
	})
}

// lossRegistrations 按协议核对注册时的视频丢包率，避免 HTTP 到达顺序影响结果。
// 停推后才注册的 HLS 不在本轮查询前消费区间。RTSP 在首包登记、其余协议在轨道就绪后登记，由 TestStreamChangedWHIPRegist 核对。
func lossRegistrations(t *testing.T, h *harness.HookServer, count int) map[string]any {
	t.Helper()
	calls, err := h.WaitFor(whipChanged, count, rtcDeadline)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]any{}
	for _, call := range calls {
		var obj map[string]any
		if err := json.Unmarshal(call.Body, &obj); err != nil {
			t.Fatal(err)
		}
		schema, _ := obj["schema"].(string)
		if obj["regist"] != true {
			t.Fatalf("%s 未收到注册通知", schema)
		}
		tracks, _ := obj["tracks"].([]any)
		out[schema] = lossValue(tracks, lossVideoType)
	}
	return out
}

// TestMediaInfoLossWebRTCFiltered 单独开启不同注册阶段的通知，核对同一时刻只有首次读取会得到新的区间。
func TestMediaInfoLossWebRTCFiltered(t *testing.T) {
	for _, schemas := range []string{"ts", "fmp4", "rtmp", "ts/rtmp", "fmp4/ts", "rtsp/ts"} {
		t.Run(strings.ReplaceAll(schemas, "/", "_"), func(t *testing.T) {
			h := harness.StartHookServer(t)
			start := lossRTCStart()
			start.Hook, start.HookNames = h, []string{"on_stream_changed"}
			start.ExtraOverlays = append(start.ExtraOverlays, hlsOverlay("hook", "stream_changed_schemas", schemas))
			name := "TestMediaInfoLossWebRTCFiltered_" + strings.ReplaceAll(schemas, "/", "_")
			c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Name: name, Mutates: "WHIP 按协议筛选通知后查询丢包率", Start: start})
			c.Doc("loss", func(srv harness.Server) (any, error) {
				pc, track := lossPublisher(t, srv, lossStream)
				lossPush(t, srv, track, true)
				out := map[string]any{"info1": lossPair(lossMediaTracks(t, srv, true, "rtsp"))}
				out["info2"] = lossPair(lossMediaTracks(t, srv, true, "rtsp"))
				out["hook"] = lossRegistrations(t, h, strings.Count(schemas, "/")+1)
				return out, pc.Close()
			})
		})
	}
}
