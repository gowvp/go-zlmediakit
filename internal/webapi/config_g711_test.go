package webapi

import (
	"bytes"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/pion/rtp"
)

const (
	// 一帧是 8 kHz 单声道 G711 的 20 毫秒数据，每个样本占一个字节。
	g711FrameBytes = 160
	// g711Silence 用固定的 A 律静音样本核对负载，防止把填充也计入音频。
	g711Silence = 0xd5
	// 一次发 400 毫秒，足够检查三包时长为 100 毫秒的输出。
	g711FrameCount = 20
	// 外发走音频 ES，直接核对 G711 采样，不把 PS 头当作音频。
	g711Query = "/index/api/startSendRtp?vhost=__defaultVhost__&app=live&stream=audio&is_udp=1&type=0&only_audio=1&pt=8&dst_url=127.0.0.1"
)

// TestConfigG711Duration 在同一条音频流启动四个发送器，最后才送帧。
// 这样既能检查零值和反向切换，也能确认存量发送器不会套用最后一次设置。
func TestConfigG711Duration(t *testing.T) {
	reg := media.NewRegistry(nil)
	e := startAPI(t, "[general]\nlisten_ip=127.0.0.1\n", func(o *Options) { o.Media = reg })
	mux := g711Source(t, reg)
	const key = "rtp_proxy.rtp_g711_dur_ms"
	want := []int{160, 160, 800, 160}
	var receivers []net.PacketConn
	for i, ms := range []int{0, 20, 100, 20} {
		got := e.apiJSON(t, fmt.Sprintf("/index/api/setServerConfig?%s=%d", key, ms))
		if got["code"] != float64(0) || got["changed"] != float64(1) {
			t.Fatalf("设置 %d 毫秒失败 %v", ms, got)
		}
		conn, err := net.ListenPacket("udp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		receivers = append(receivers, conn)

		got = e.apiJSON(t, fmt.Sprintf("%s&dst_port=%d&ssrc=%d", g711Query, conn.LocalAddr().(*net.UDPAddr).Port, i+1))
		if got["code"] != float64(0) {
			t.Fatalf("启动外发失败 %v", got)
		}
	}
	for i := range g711FrameCount {
		f := media.Frame{Codec: media.CodecG711A, DTS: uint64(i * 20), Data: bytes.Repeat([]byte{g711Silence}, g711FrameBytes)}
		if ok, err := mux.Sink().InputFrame(f); err != nil || !ok {
			t.Fatalf("音频帧 %d 被拒绝 %v", i, err)
		}
	}
	for i, conn := range receivers {
		checkG711Packets(t, conn, uint32(i+1), want[i])
	}
}

// g711Source 用已有测试来源挂上音频调度器，外发仍由 HTTP 接口发现并订阅这条流。
func g711Source(t *testing.T, reg *media.Registry) *media.Muxer {
	t.Helper()
	src := media.NewSource(media.SchemaRTMP, media.MediaTuple{App: "live", Stream: "audio"}, false, nil)
	cfg := media.MuxerConfig{Sink: media.SinkConfig{WaitTrackReady: waitLimit, UnreadyFrameCache: g711FrameCount}}
	mux := media.NewMuxer(src.Tuple(), media.ProtocolOption{EnableAudio: true, MaxTrack: 1}, nil, cfg, media.MuxerEvents{})
	t.Cleanup(mux.Close)
	audio, err := media.NewG711Track(media.CodecG711A, nil)
	if err != nil || !mux.Sink().AddTrack(audio) {
		t.Fatalf("添加音轨失败 %v", err)
	}
	if err := mux.Sink().AddTrackCompleted(); err != nil {
		t.Fatal(err)
	}
	src.SetOrigin(&ffmpegOrigin{apiOrigin: apiOrigin{typ: media.OriginRTMPPush}, mux: mux})
	if err := reg.Register(src); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Unregister(src) })
	return mux
}

// checkG711Packets 连收三个真实 UDP 包，8 kHz 时钟下时间戳增量应等于样本数。
func checkG711Packets(t *testing.T, conn net.PacketConn, ssrc uint32, want int) {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(waitLimit)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 2048)
	var prev rtp.Header
	for i := range 3 {
		n, _, err := conn.ReadFrom(buf)
		if err != nil {
			t.Fatalf("SSRC %d，第 %d 包 %v", ssrc, i+1, err)
		}
		var pkt rtp.Packet
		if err := pkt.Unmarshal(buf[:n]); err != nil {
			t.Fatal(err)
		}
		if pkt.SSRC != ssrc || pkt.PayloadType != 8 || !bytes.Equal(pkt.Payload, bytes.Repeat([]byte{g711Silence}, want)) {
			t.Fatalf("实收 SSRC=%d PT=%d 长度=%d，预期 SSRC=%d PT=8 静音样本=%d", pkt.SSRC, pkt.PayloadType, len(pkt.Payload), ssrc, want)
		}
		if i != 0 && (pkt.SequenceNumber-prev.SequenceNumber != 1 || pkt.Timestamp-prev.Timestamp != uint32(want)) {
			t.Fatalf("SSRC %d，序号增量 %d，时间戳增量 %d，预期 1、%d", ssrc, pkt.SequenceNumber-prev.SequenceNumber, pkt.Timestamp-prev.Timestamp, want)
		}
		t.Logf("SSRC=%d 序号=%d 时间戳=%d 样本=%d", ssrc, pkt.SequenceNumber, pkt.Timestamp, len(pkt.Payload))
		prev = pkt.Header
	}
}
