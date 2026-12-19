package conformance

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/internal/mpegps"
	"github.com/gowvp/go-zlmediakit/internal/rtpserver/rtptest"
	"github.com/gowvp/go-zlmediakit/tools/mediadiff/probe"
	"github.com/pion/rtp"
	pion "github.com/pion/webrtc/v4"
)

const (
	// rtcQuiet 为最后一包留出转发时间，只在连续无包时结束接收。
	rtcQuiet = time.Second
	// rtcPacketLimit 防止对端不停发包导致测试无限等待，样片最多输出约一百个包。
	rtcPacketLimit = 200
	// rtcFragment 是单个 PS 分片的负载上限，和 GB28181 测试台的默认值一致。
	rtcFragment = rtptest.DefaultMTU
)

// rtcInput 定义一条有限的 PS 输入，mixed 表示在音频之前交织 H264。
type rtcInput struct {
	name         string
	codec        int
	video, audio string
	mixed        bool
}

// TestWebRTCTracks 在 H265、纯音频及双轨源上验证单播和合播。两个接收端只比较发出顺序，不比较两条轨道之间的网络到达先后。
func TestWebRTCTracks(t *testing.T) {
	for _, v := range []rtcInput{
		{"h265", mpegps.StreamH265, pion.MimeTypeH265, "", false},
		{"pcmu", mpegps.StreamG711U, "", pion.MimeTypePCMU, false},
		{"opus", mpegps.StreamOpus, "", pion.MimeTypeOpus, false},
		{"avPCMU", mpegps.StreamG711U, pion.MimeTypeH264, pion.MimeTypePCMU, true},
		{"avOpus", mpegps.StreamOpus, pion.MimeTypeH264, pion.MimeTypeOpus, true},
	} {
		t.Run(v.name, func(t *testing.T) {
			c := rtcCase(t, nil, hlsOverlay("rtc", "externIP", "127.0.0.1"), hlsOverlay("general", "wait_add_track_ms", "0"), hlsOverlay("rtp_proxy", "timeoutSec", "45"))
			port := rtpOpen(c, "port", "0", "stream_id", "rtc18")
			v.publish(t, rtpUDPConn(t, port))
			hlsWaitOnline(t, c, "rtsp", "rtc18", true)
			if v.mixed {
				rtcReadTracks(t, c, "", v.audio)
				rtcReadTracks(t, c, v.video, "")
			}
			rtcReadTracks(t, c, v.video, v.audio)
		})
	}
}

// rtcPSWriter 让音视频共用一套 PS 复用器和 RTP 序号，避免用客户端模拟服务端转码。
type rtcPSWriter struct {
	mux  *mpegps.Muxer
	conn net.Conn
	seq  uint16
}

// packets 用 ffprobe 取出样片的完整压缩帧，G711U 采用固定的 20 毫秒静音包。
func (v rtcInput) packets(t *testing.T) ([]probe.Packet, int) {
	t.Helper()
	switch v.codec {
	case mpegps.StreamG711U:
		packets := make([]probe.Packet, 65)
		for i := range packets {
			b := make([]byte, 160)
			for k := range b {
				b[k] = 0xff
			}
			packets[i].Data = b
		}
		return packets, 1800
	case mpegps.StreamH265:
		return rtcProbePackets(t, "h265_640x360_25.h265"), 3600
	default:
		return rtcProbePackets(t, "opus_48000.opus"), 1800
	}
}

// rtcProbePackets 按输入文件的实际帧边界读取媒体负载，不依赖本机编码器版本。
func rtcProbePackets(t *testing.T, name string) []probe.Packet {
	t.Helper()
	m, err := probe.Run(t.Context(), filepath.Join("..", "testdata", "media", name), probe.Options{ShowData: true})
	if err != nil {
		t.Fatal(err)
	}
	return m.Packets
}

// publish 按 90 kHz 时间戳先后交织 15 fps 视频和 20 ms 音频，复杂度与输入包数成正比。
func (v rtcInput) publish(t *testing.T, conn net.Conn) {
	t.Helper()
	w := rtcPSWriter{mux: mpegps.NewMuxer(), conn: conn}
	var video []probe.Packet
	var vid int
	var err error
	if v.mixed {
		vid, err = w.mux.AddStream(mpegps.StreamH264)
		if err != nil {
			t.Fatal(err)
		}
		video = rtcProbePackets(t, "h264_320x240_15.h264")
	}
	sid, err := w.mux.AddStream(v.codec)
	if err != nil {
		t.Fatal(err)
	}
	units, step := v.packets(t)
	j := 0
	for i, u := range units {
		stamp := i * step
		for j < len(video) && j*6000 <= stamp {
			w.push(t, vid, j*6000, video[j].Data)
			j++
		}
		w.push(t, sid, stamp, u.Data)
	}
}

// push 将一个接入单元切成连续的 RTP 包，只有末包置位 marker，模拟真实 UDP 推流。
func (w *rtcPSWriter) push(t *testing.T, stream, stamp int, data []byte) {
	t.Helper()
	flags := 0
	if stamp == 0 {
		flags = mpegps.FlagIDR
	}
	b, err := w.mux.Input(stream, flags, int64(stamp), int64(stamp), data)
	if err != nil {
		t.Fatal(err)
	}
	for off := 0; off < len(b); off += rtcFragment {
		end := min(off+rtcFragment, len(b))
		w.seq++
		p := rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 96, Marker: end == len(b), SSRC: 0x987, Timestamp: uint32(stamp), SequenceNumber: w.seq}, Payload: b[off:end]}
		buf, err := p.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		if _, err = w.conn.Write(buf); err != nil {
			t.Fatal(err)
		}
	}
}

// rtcReadTracks 先收齐所有协商轨道，再按声明顺序记录，协商成功却不发包也会超时失败。
func rtcReadTracks(t *testing.T, c *harness.Case, video, audio string) {
	t.Helper()
	pc, offer := rtcPeer(t, video, audio)
	ch := make(chan *pion.TrackRemote, 2)
	pc.OnTrack(func(tr *pion.TrackRemote, _ *pion.RTPReceiver) { ch <- tr })
	ans, err := rtcOffer(c.Server(), offer)
	if err != nil {
		t.Fatal(err)
	}
	raw, ok := ans["sdp"].(string)
	if !ok {
		t.Fatal(ans)
	}
	rtcAnswerDoc(t, c, ans, false)
	if err := pc.SetRemoteDescription(pion.SessionDescription{Type: pion.SDPTypeAnswer, SDP: raw}); err != nil {
		t.Fatal(err)
	}
	rtcReadSelected(t, c, ch, pc, []string{video, audio})
	if err := pc.Close(); err != nil {
		t.Fatal(err)
	}
}

// rtcTrackPackets 校验连续序号并保留每包的相对时间戳、结束位、长度和摘要。SSRC、序号起点和时钟起点按约定排除。
func rtcTrackPackets(t *testing.T, tr *pion.TrackRemote) []string {
	t.Helper()
	var rows []string
	var start uint32
	var seq uint16
	for range rtcPacketLimit {
		if err := tr.SetReadDeadline(time.Now().Add(rtcQuiet)); err != nil {
			t.Fatal(err)
		}
		p, _, err := tr.ReadRTP()
		if errors.Is(err, os.ErrDeadlineExceeded) && len(rows) > 0 {
			return rows
		}
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) == 0 {
			start = p.Timestamp
			seq = p.SequenceNumber
		}
		if p.SequenceNumber != seq {
			t.Fatalf("序号应为 %d，实际 %d", seq, p.SequenceNumber)
		}
		seq++
		rows = append(rows, fmt.Sprintf("%d %t %d %x", p.Timestamp-start, p.Marker, len(p.Payload), sha256.Sum256(p.Payload)))
	}
	t.Fatal("输出超过有限样本的包数上限")
	return nil
}

// rtcReadSelected 按声明的音视频顺序写入金样，网络到达顺序可以不同。
func rtcReadSelected(t *testing.T, c *harness.Case, ch <-chan *pion.TrackRemote, pc *pion.PeerConnection, want []string) {
	t.Helper()
	tracks := map[string]*pion.TrackRemote{}
	for _, mime := range want {
		if mime == "" {
			continue
		}
		select {
		case tr := <-ch:
			tracks[tr.Codec().MimeType] = tr
		case <-time.After(rtcDeadline):
			t.Fatal("媒体没有送达", pc.ConnectionState())
		}
	}
	for _, mime := range want {
		if mime == "" {
			continue
		}
		tr := tracks[mime]
		if tr == nil {
			t.Fatal("缺少轨道", mime)
		}
		packets := rtcTrackPackets(t, tr)
		c.Doc("packets", func(harness.Server) (any, error) { return map[string]any{"mime": mime, "packets": packets}, nil })
	}
}
