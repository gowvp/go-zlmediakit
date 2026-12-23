package conformance

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtsp"
	"github.com/pion/rtp"
	"github.com/pion/sdp/v3"
	pion "github.com/pion/webrtc/v4"
)

const (
	// whipRawWindow 是播放端收包的观察时长，跨过两个关键帧间隔，足以看到旧实现每 5 到 10 帧一次的时间戳跳变。
	whipRawWindow = 3 * time.Second
	// whipRawRounds 是还原推流端发包内容时生成的轮数，按每秒 15 轮算能覆盖一分钟，远长于用例。
	whipRawRounds = 900
	// whipRawMaxGap 是相邻视频包时间戳允许的最大间隔（秒）。推流端每帧间隔 1/15 秒，
	// 旧实现的跳变是 0.3 到 0.4 秒。
	whipRawMaxGap = 0.25
	// whipRawMinPackets 是每条轨道至少要收到的包数，防止没收到包时空过。
	whipRawMinPackets = 30
)

// whipRawTrack 是播放端在一条轨道上看到的事实，每项都只写结论，随机的起点不进金样。
type whipRawTrack struct {
	Kind       string   `json:"kind"`
	PT         uint8    `json:"pt"`
	Enough     bool     `json:"enough"`
	Verbatim   bool     `json:"verbatim"`
	Contiguous bool     `json:"contiguous"`
	KeepSSRC   bool     `json:"keep_ssrc"`
	SmoothTS   bool     `json:"smooth_ts"`
	Extensions []string `json:"extensions"`
}

// whipRawExpected 还原推流端一条轨道发出的全部包，按序号索引。发包内容只由轮次决定，所以能在本地重算。
func whipRawExpected(audio bool) map[uint16]*rtp.Packet {
	out := map[uint16]*rtp.Packet{}
	var seq uint16
	for n := range uint32(whipRawRounds) {
		for _, p := range whipPionPackets(audio, n, &seq, whipPionSDPFrame(n)) {
			out[p.SequenceNumber] = p
		}
	}
	return out
}

// whipRawExtension 描述包头扩展的形状：扩展类型、长度和仍然有内容的扩展编号。
// 官方会把 mid 扩展清零、保留其余扩展；扩展里的数值（传输序号、时间）每个包都不同，不比较。
func whipRawExtension(p *rtp.Packet) string {
	if !p.Extension {
		return "none"
	}
	size := 0
	for _, id := range p.GetExtensionIDs() {
		size += len(p.GetExtension(id))
	}
	return fmt.Sprintf("profile=%#x ids=%v size=%d", p.ExtensionProfile, p.GetExtensionIDs(), size)
}

// whipRawSummary 把一条轨道收到的包和推流端发出的包逐个核对。
func whipRawSummary(kind string, got []*rtp.Packet, want map[uint16]*rtp.Packet, ssrc uint32) whipRawTrack {
	out := whipRawTrack{Kind: kind, Enough: len(got) >= whipRawMinPackets, Verbatim: true, Contiguous: true, KeepSSRC: true, SmoothTS: true}
	for i, p := range got {
		w := want[p.SequenceNumber]
		out.PT = p.PayloadType
		out.Verbatim = out.Verbatim && w != nil && w.Timestamp == p.Timestamp && w.Marker == p.Marker && bytes.Equal(w.Payload, p.Payload)
		out.KeepSSRC = out.KeepSSRC && p.SSRC == ssrc
		if i > 0 {
			prev := got[i-1]
			out.Contiguous = out.Contiguous && p.SequenceNumber == prev.SequenceNumber+1
			if kind == "video" {
				gap := float64(int32(p.Timestamp-prev.Timestamp)) / 90000
				out.SmoothTS = out.SmoothTS && gap >= 0 && gap <= whipRawMaxGap
			}
		}
		if ext := whipRawExtension(p); !slices.Contains(out.Extensions, ext) {
			out.Extensions = append(out.Extensions, ext)
		}
	}
	slices.Sort(out.Extensions)
	return out
}

// whipRawSetup 逐条 SETUP 描述里的轨道，返回交织通道号到轨道类型的对应关系。
func whipRawSetup(p *rtspwire.Player, base, sdp string) (map[int]string, error) {
	kinds := map[int]string{}
	for i, tr := range rtsp.ParseSDP(sdp).AvailableTracks() {
		ch, err := p.Setup(joinControl(base, tr.Control), 2*i)
		if err != nil {
			return nil, err
		}
		kinds[ch] = "video"
		if tr.Type == media.TrackAudio {
			kinds[ch] = "audio"
		}
	}
	return kinds, nil
}

// whipRawPlay 用 TCP 交织方式播放，在观察时长内按轨道类型收集 RTP 包。
func whipRawPlay(srv harness.Server, name string) (map[string][]*rtp.Packet, error) {
	addr := harness.ServerAddr(srv, srv.Ports().RTSP)
	p, err := rtspwire.NewPlayer(addr, "rtsp://"+addr+"/live/"+name)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = p.Close() // 尽力清理：播放结束后的连接收尾
	}()
	sdp, base, err := p.Describe()
	if err != nil {
		return nil, err
	}
	kinds, err := whipRawSetup(p, base, sdp)
	if err != nil {
		return nil, err
	}
	if err := p.Play(base); err != nil {
		return nil, err
	}
	got := map[string][]*rtp.Packet{}
	for deadline := time.Now().Add(whipRawWindow); time.Now().Before(deadline); {
		f, err := p.ReadFrame(whipRTSPWait)
		if err != nil {
			return nil, err
		}
		kind, ok := kinds[f.Channel]
		if !ok {
			continue
		}
		pkt := &rtp.Packet{}
		if err := pkt.Unmarshal(f.Data); err != nil {
			return nil, err
		}
		got[kind] = append(got[kind], pkt)
	}
	return got, nil
}

// whipRawSSRC 取推流端某条轨道实际使用的同步源。
func whipRawSSRC(pc *pion.PeerConnection, track *pion.TrackLocalStaticRTP) (uint32, error) {
	for _, s := range pc.GetSenders() {
		if s.Track() == track {
			return uint32(s.GetParameters().Encodings[0].SSRC), nil
		}
	}
	return 0, errors.New("推流端没有这条轨道")
}

// whipRawEditor 给每个包加上推流端协商出的 mid 扩展，值是这条轨道的媒体段编号，和浏览器的做法一致。
func whipRawEditor(t *testing.T, pc *pion.PeerConnection) func(int, *rtp.Packet) {
	t.Helper()
	trans := pc.GetTransceivers()
	ids := make([]uint8, len(trans))
	for i, tr := range trans {
		for _, e := range tr.Sender().GetParameters().HeaderExtensions {
			if e.URI == sdp.SDESMidURI {
				ids[i] = uint8(e.ID)
			}
		}
	}
	if ids[0] == 0 {
		t.Fatal("视频轨道没有协商 mid 扩展，用例失去意义")
	}
	return func(i int, p *rtp.Packet) {
		if ids[i] == 0 {
			return
		}
		if err := p.SetExtension(ids[i], []byte(trans[i].Mid())); err != nil {
			t.Error(err)
		}
	}
}

// whipRawRun 推流、播放一段时间，再把收到的包和发出的包核对；ext 为真时推流端带 mid 扩展。
func whipRawRun(t *testing.T, srv harness.Server, name, kinds string, ext bool) (any, error) {
	pc, tracks := whipPionPeer(t, kinds)
	whipPionConnect(t, srv, name, pc)
	var edit func(int, *rtp.Packet)
	if ext {
		edit = whipRawEditor(t, pc)
	}
	stop := whipPionSendEdit(t, kinds, tracks, whipPionSDPFrame, edit)
	defer stop()
	whipRTSPOnline(t, srv, name, true)
	got, err := whipRawPlay(srv, name)
	if err != nil {
		return nil, err
	}
	ssrc, err := whipRawSSRC(pc, tracks[0])
	if err != nil {
		return nil, err
	}
	out := []whipRawTrack{whipRawSummary("video", got["video"], whipRawExpected(false), ssrc)}
	if kinds == "va" {
		if ssrc, err = whipRawSSRC(pc, tracks[1]); err != nil {
			return nil, err
		}
		out = append(out, whipRawSummary("audio", got["audio"], whipRawExpected(true), ssrc))
	}
	return out, nil
}

// TestWHIPRTSPRawRTP rtsp.directProxy=1（默认）时，WHIP 推入的 RTP 原样进入 RTSP 输出：
// 序号、时间戳、标记位、同步源和负载都和推流端发出的一样，视频时间戳没有跳变。
// 推流端带 mid 扩展（va_mid）时，mid 在转发前被清空，包长不变。
// 双音轨（vaa）只核对视频：官方会把两路音频混在同一条轨道里发，Go 版只发 SDP 公布的那一路，见 docs/deviations.md。
func TestWHIPRTSPRawRTP(t *testing.T) {
	for _, tc := range []struct {
		name, kinds string
		ext         bool
	}{{"va", "va", false}, {"vaa", "vaa", false}, {"va_mid", "va", true}} {
		t.Run(tc.name, func(t *testing.T) {
			c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Name: "TestWHIPRTSPRawRTP_" + tc.name, Mutates: "WHIP 推流后用 RTSP 收原包",
				Start: harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("rtc", "externIP", "127.0.0.1")}}})
			c.Doc("收到的包", func(srv harness.Server) (any, error) {
				return whipRawRun(t, srv, "whip_raw_"+tc.name, tc.kinds, tc.ext)
			})
		})
	}
}
