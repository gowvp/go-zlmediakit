package conformance

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
	"github.com/gowvp/go-zlmediakit/internal/rtsp"
)

const (
	// proxyRealGoldenDir 是真实编码器输入的直通对照金样目录。
	proxyRealGoldenDir = "../testdata/golden/rtsp/proxy_direct_real"
	// proxyRealWindow 是每个观看端在线收包的时长。
	proxyRealWindow = 2500 * time.Millisecond
	// proxyRealWait 是等流上线、下线或重新上线的总时限。
	proxyRealWait = 40 * time.Second
	// proxyRealHookQuiet 是回调计数连续这么久不变，就认为已经送达完。
	proxyRealHookQuiet = 1500 * time.Millisecond
	// proxyRealProbeTimeout 是 ffprobe 实际解码一路流的总时限。
	proxyRealProbeTimeout = 25 * time.Second
	// proxyRealNoneReaderMS 让无人观看后的自动关闭在几秒内发生，用例不用等默认的 20 秒。
	proxyRealNoneReaderMS = "6000"
	// nalSPS、nalPPS、nalIDR 是 H.264 里表示关键帧起点的 NAL 类型。
	nalSPS, nalPPS, nalIDR = 7, 8, 5
)

// proxyRealInput 是一种上游输入：用真实编码器推到服务端，再让代理拉回来。
type proxyRealInput struct {
	name string
	spec harness.StreamSpec
}

// proxyRealInputs 返回三种输入：纯 PCMA（官方可直通、Go 转封装不认识）、H.264+PCMA 和 H.264+AAC（两边转封装都认识）。
func proxyRealInputs() []proxyRealInput {
	video := harness.StreamSpec{Video: "h264", Width: 320, Height: 240, FPS: 15}
	pcma := harness.StreamSpec{Audio: "g711a"}
	vpcma := video
	vpcma.Audio = "g711a"
	vaac := video
	vaac.Audio = "aac"
	return []proxyRealInput{{"pcma", pcma}, {"h264_pcma", vpcma}, {"h264_aac", vaac}}
}

// proxyRealPacket 是观看端收到的一个 RTP 包的头字段和负载。
type proxyRealPacket struct {
	pt      int
	ssrc    uint32
	seq     uint16
	ts      uint32
	payload []byte
}

// proxyRealViewer 是一条 RTSP 观看连接：后台持续收包，按 SDP 里的编码名归类。
type proxyRealViewer struct {
	player *rtspwire.Player
	sdp    string
	codecs map[int]string // 交织通道到编码名
	mu     sync.Mutex
	pkts   map[string][]proxyRealPacket
	closed chan struct{} // 对端关闭连接后被关闭
	done   chan struct{}
}

// proxyRealPlay 连上 url，逐轨 SETUP 并 PLAY，之后在后台收包直到 Close 或对端断开。
func proxyRealPlay(t *testing.T, addr, url string) *proxyRealViewer {
	t.Helper()
	p, err := rtspwire.NewPlayer(addr, url)
	if err != nil {
		t.Fatal(err)
	}
	sdp, base, err := p.Describe()
	if err != nil {
		t.Fatal(err)
	}
	v := &proxyRealViewer{player: p, sdp: sdp, codecs: map[int]string{}, pkts: map[string][]proxyRealPacket{}, closed: make(chan struct{}), done: make(chan struct{})}
	for i, tr := range rtsp.ParseSDP(sdp).AvailableTracks() {
		ch, err := p.Setup(joinControl(base, tr.Control), 2*i)
		if err != nil {
			t.Fatal(err)
		}
		v.codecs[ch] = proxyRealCodec(tr)
	}
	if err := p.Play(base); err != nil {
		t.Fatal(err)
	}
	go v.run()
	t.Cleanup(v.Close)
	return v
}

// run 读交织帧：RTP 包按编码名存起来，连接被对端关闭时通知 closed。
func (v *proxyRealViewer) run() {
	defer close(v.done)
	for {
		f, err := v.player.ReadFrame(time.Hour)
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				close(v.closed)
			}
			return
		}
		codec, ok := v.codecs[f.Channel]
		if !ok || len(f.Data) < 12 {
			continue
		}
		h := f.Data
		v.mu.Lock()
		v.pkts[codec] = append(v.pkts[codec], proxyRealPacket{
			pt: int(h[1] & 127), ssrc: uint32(h[8])<<24 | uint32(h[9])<<16 | uint32(h[10])<<8 | uint32(h[11]),
			seq: uint16(h[2])<<8 | uint16(h[3]), ts: uint32(h[4])<<24 | uint32(h[5])<<16 | uint32(h[6])<<8 | uint32(h[7]),
			payload: bytes.Clone(h[12:]),
		})
		v.mu.Unlock()
	}
}

// Close 关闭连接并等后台收包退出，可以重复调用。
func (v *proxyRealViewer) Close() {
	_ = v.player.Close() // 尽力清理：连接可能已被对端关闭
	<-v.done
}

// packets 返回目前收到的、某个编码的包的副本。
func (v *proxyRealViewer) packets(codec string) []proxyRealPacket {
	v.mu.Lock()
	defer v.mu.Unlock()
	return slices.Clone(v.pkts[codec])
}

// isClosed 返回对端是否已经关闭了这条连接。
func (v *proxyRealViewer) isClosed() bool {
	select {
	case <-v.closed:
		return true
	default:
		return false
	}
}

// proxyRealKeyStart 判断一个 H.264 RTP 负载是不是关键帧的起点：单 NAL、STAP-A 的第一个 NAL 或 FU-A 的起始分片是 SPS、PPS 或 IDR。
func proxyRealKeyStart(payload []byte) bool {
	if len(payload) < 2 {
		return false
	}
	typ := int(payload[0] & 0x1f)
	switch typ {
	case 24:
		typ = int(payload[3] & 0x1f)
	case 28:
		if payload[1]&0x80 == 0 {
			return false
		}
		typ = int(payload[1] & 0x1f)
	}
	return typ == nalSPS || typ == nalPPS || typ == nalIDR
}

// proxyRealCodec 返回轨道的编码名：SDP 里没有 rtpmap 的静态负载类型（PCMU、PCMA）按类型号补上名字。
func proxyRealCodec(tr *rtsp.SDPTrack) string {
	switch {
	case tr.Codec != "":
		return strings.ToLower(tr.Codec)
	case tr.PT == 0:
		return "pcmu"
	case tr.PT == 8:
		return "pcma"
	}
	return fmt.Sprintf("pt%d", tr.PT)
}

// proxyRealSDPTracks 把 SDP 整理成「编码/PT/时钟/声道」列表，按 SDP 原顺序比较。
func proxyRealSDPTracks(sdp string) []string {
	var out []string
	for _, tr := range rtsp.ParseSDP(sdp).AvailableTracks() {
		out = append(out, fmt.Sprintf("%s/%d/%d/%d", proxyRealCodec(tr), tr.PT, tr.SampleRate, tr.Channels))
	}
	return out
}

// proxyRealFacts 是一个观看端在一段时间里看到的、两边应当一致的事实。
type proxyRealFacts struct {
	SDP      []string                       `json:"sdp"`
	Tracks   map[string]proxyRealTrackFacts `json:"tracks"`
	Playable bool                           `json:"playable"`
}

// proxyRealTrackFacts 记录一条轨道上的事实：包存在性、同步源是否保留、是否直通上游以及关键帧起播。
type proxyRealTrackFacts struct {
	HasPackets bool `json:"has_packets"`
	KeptSSRC   bool `json:"kept_ssrc"`
	// SameAsUpstream 表示收到的每个包都能在上游原流里找到序号、时间戳、同步源和负载都相同的包。
	SameAsUpstream bool `json:"same_as_upstream"`
	// FirstIsKey 只对视频有意义：收到的第一个包是否落在关键帧起点上。
	FirstIsKey bool `json:"first_is_key"`
}

// proxyRealSummarize 汇总一个观看端的事实；upstream 是同一时间从上游原流收到的包，用来判断直通。
func proxyRealSummarize(v *proxyRealViewer, upstream *proxyRealViewer) proxyRealFacts {
	out := proxyRealFacts{SDP: proxyRealSDPTracks(v.sdp), Tracks: map[string]proxyRealTrackFacts{}}
	for _, codec := range v.codecs {
		got := v.packets(codec)
		facts := proxyRealTrackFacts{HasPackets: len(got) > 0}
		if len(got) > 0 {
			facts.KeptSSRC, facts.SameAsUpstream = proxyRealCompare(got, upstream)
			facts.FirstIsKey = codec != "h264" || proxyRealKeyStart(got[0].payload)
		}
		out.Tracks[codec] = facts
	}
	out.Playable = len(out.Tracks) > 0
	for _, f := range out.Tracks {
		out.Playable = out.Playable && f.HasPackets
	}
	return out
}

// proxyRealCompare 比较收到的包和上游原流：同步源是否和上游任一条轨道相同，以及每个包是否都能在上游里找到完全相同的包。
func proxyRealCompare(got []proxyRealPacket, upstream *proxyRealViewer) (keptSSRC, same bool) {
	index := map[string]bool{}
	ssrcs := map[uint32]bool{}
	for _, codec := range upstream.codecs {
		for _, p := range upstream.packets(codec) {
			index[fmt.Sprintf("%d/%d/%d/%d/%x", p.pt, p.seq, p.ts, p.ssrc, p.payload)] = true
			ssrcs[p.ssrc] = true
		}
	}
	keptSSRC, same = true, true
	for _, p := range got {
		keptSSRC = keptSSRC && ssrcs[p.ssrc]
		same = same && index[fmt.Sprintf("%d/%d/%d/%d/%x", p.pt, p.seq, p.ts, p.ssrc, p.payload)]
	}
	return keptSSRC, same
}

// proxyRealProbe 用 ffprobe 真实解码一路流：返回排序后的「编码:类型:是否解出帧」，失败时返回 error 标记。
func proxyRealProbe(t *testing.T, url string, transport bool) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), proxyRealProbeTimeout)
	defer cancel()
	args := []string{"-v", "error", "-analyzeduration", "1000000", "-read_intervals", "%+2", "-count_frames", "-show_entries", "stream=codec_name,codec_type,nb_read_frames", "-of", "json"}
	if transport {
		args = append(args, "-rtsp_transport", "tcp")
	}
	raw, err := exec.CommandContext(ctx, "ffprobe", append(args, url)...).Output()
	if err != nil {
		return []string{"error"}
	}
	var res struct {
		Streams []struct {
			Name   string `json:"codec_name"`
			Type   string `json:"codec_type"`
			Frames string `json:"nb_read_frames"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatalf("ffprobe 输出不是 JSON: %v %s", err, raw)
	}
	var out []string
	for _, s := range res.Streams {
		out = append(out, fmt.Sprintf("%s:%s:%t", s.Name, s.Type, s.Frames != "" && s.Frames != "0"))
	}
	slices.Sort(out)
	return out
}

// proxyRealHookCounts 统计 Hook 接收器收到的、和代理流有关的回调次数，键是「路径[:schema:regist]」。
func proxyRealHookCounts(hs *harness.HookServer, stream string) map[string]int {
	out := map[string]int{}
	for _, r := range hs.Records() {
		var body map[string]any
		// HLS 的登记和注销要等切片，到达时机每次不同，不计入对照；HLS 是否在线和能否解码另有断言。
		if json.Unmarshal(r.Body, &body) != nil || body["stream"] != stream || body["schema"] == "hls" {
			continue
		}
		key := strings.TrimPrefix(r.Path(), "/index/hook/")
		if key == "on_stream_changed" {
			key += fmt.Sprintf(":%v:%v", body["schema"], body["regist"])
		}
		out[key]++
	}
	return out
}

// proxyRealRegistSequence 按到达顺序返回代理流在某个协议下的登记事件，格式「true」「false」。
func proxyRealRegistSequence(hs *harness.HookServer, stream, schema string) []string {
	var out []string
	for _, r := range hs.Records() {
		var body map[string]any
		if json.Unmarshal(r.Body, &body) != nil || body["stream"] != stream || body["schema"] != schema || r.Path() != "/index/hook/on_stream_changed" {
			continue
		}
		out = append(out, fmt.Sprint(body["regist"]))
	}
	return out
}

// proxyRealHooksSettled 等回调计数连续 proxyRealHookQuiet 不再变化再返回，Hook 是异步送达的，立刻统计会漏掉还在路上的回调。
func proxyRealHooksSettled(hs *harness.HookServer, stream string) map[string]int {
	last := proxyRealHookCounts(hs, stream)
	changed := time.Now()
	deadline := time.Now().Add(proxyRealWait)
	for time.Since(changed) < proxyRealHookQuiet && time.Now().Before(deadline) {
		time.Sleep(proxyRealPoll) // 轮询间隔，不是等结果：是否安静由计数变化判断，上面有总时限
		if cur := proxyRealHookCounts(hs, stream); !maps.Equal(cur, last) {
			last, changed = cur, time.Now()
		}
	}
	return last
}

// proxyRealOnline 返回某个协议下代理流此刻是否在线。
func proxyRealOnline(t *testing.T, srv harness.Server, schema, stream string) bool {
	t.Helper()
	res := shellAPI(t, srv, "isMediaOnline", "schema", schema, "vhost", "__defaultVhost__", "app", "live", "stream", stream)
	online, _ := res["online"].(bool)
	return online
}

// proxyRealTracks 返回代理流 rtsp 输出此刻在 getMediaInfo 里的轨道，格式「类型:编码」，已排序。
func proxyRealTracks(t *testing.T, srv harness.Server, stream string) []string {
	t.Helper()
	res := shellAPI(t, srv, "getMediaInfo", "schema", "rtsp", "vhost", "__defaultVhost__", "app", "live", "stream", stream)
	var out []string
	list, _ := res["tracks"].([]any)
	for _, raw := range list {
		tr := raw.(map[string]any)
		out = append(out, fmt.Sprintf("%v:%v", tr["codec_type"], tr["codec_id_name"]))
	}
	slices.Sort(out)
	return out
}

// proxyRealWaitTracks 等代理流的轨道数达到 want（want 为 0 表示等到没有轨道）。
func proxyRealWaitTracks(t *testing.T, srv harness.Server, what, stream string, want int) {
	t.Helper()
	shellWaitFor(t, what, func() bool { return len(proxyRealTracks(t, srv, stream)) == want })
}

// proxyRealNormalizeDeviations 对已登记偏差做比对放宽：拉流代理转封装（direct0）在官方版下因 ffmpeg 视频先到
// 分配视频 PT 96、音频 PT 97，Go 版按 docs/deviations.md 已获批偏差固定音频 PT 96、视频 PT 97。
func proxyRealNormalizeDeviations(name string, raw []byte) []byte {
	if !strings.HasSuffix(name, "_direct0") || os.Getenv("ZLM_TARGET") == "oracle" {
		return raw
	}
	s := string(raw)
	s = strings.ReplaceAll(s, `"h264/97/90000/1"`, `"h264/96/90000/1"`)
	s = strings.ReplaceAll(s, `"mpeg4-generic/96/44100/1"`, `"mpeg4-generic/97/44100/1"`)
	return []byte(s)
}

// proxyRealGolden 录制模式写金样，否则要求和金样逐字相同。
func proxyRealGolden(t *testing.T, name string, got any) {
	t.Helper()
	raw, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, '\n')
	path := filepath.Join(proxyRealGoldenDir, name+".json")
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
	raw = proxyRealNormalizeDeviations(name, raw)
	if !bytes.Equal(raw, want) {
		t.Fatalf("与 %s 不一致\n得到:\n%s\n期望:\n%s", path, raw, want)
	}
}
