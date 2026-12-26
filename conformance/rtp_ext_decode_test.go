package conformance

import (
	"bytes"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

// TestRTPExtPlayback 直接从关闭直通的实际播放器取包。畸形包和丢片后仍要收到最后两帧，且每一帧都可解码。
func TestRTPExtPlayback(t *testing.T) {
	harness.RequireFFmpeg(t)
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "在小 MTU 下推拉 JPEG 和 AV1，核对分片恢复", Start: harness.StartOptions{
		ExtraOverlays: []harness.ConfigOverlay{
			hlsOverlay("rtsp", "directProxy", "0"), hlsOverlay("rtsp", "lowLatency", "1"),
			hlsOverlay("protocol", "add_mute_audio", "0"), hlsOverlay("protocol", "modify_stamp", "0"),
			hlsOverlay("rtp", "videoMtuSize", strconv.Itoa(extMTU)),
		},
	}})
	for _, s := range extSamples() {
		if s.name != "jpeg" && s.name != "av1" {
			continue
		}
		valid := "normal"
		if s.name == "av1" {
			valid = "split"
		}
		for _, mode := range []string{valid, "loss", "malformed"} {
			c.Doc(s.name+"_"+mode, func(srv harness.Server) (any, error) {
				capture := s.capture(t, harness.ServerAddr(srv, srv.Ports().RTSP), mode)
				return s.decodePlayback(t, mode, capture.Packets), nil
			})
		}
	}
}

// decodePlayback 复用接收端解包器，每组最多 70 包。时间戳取自实收包，验出错误插帧、漏帧和无法恢复的残帧。
func (s extSample) decodePlayback(t *testing.T, mode string, packets []rtpCapPacket) string {
	decode := rtp.NewAV1Decoder().Input
	if s.name == "jpeg" {
		decode = rtp.NewJPEGDecoder().Input
	}
	var stream []byte
	var stamps []uint64
	for i, p := range packets {
		if p.SeqDiff != i {
			t.Fatalf("%s/%s 第 %d 包序号增量 %d", s.name, mode, i, p.SeqDiff)
		}
		pkt := s.packet(t, rtpDepInput{Seq: uint16(p.SeqDiff), TS: uint32(p.TSDiff), Marker: p.Marker, Payload: p.Payload})
		for _, frame := range decode(pkt) {
			if s.name == "av1" {
				// RTP 不带时间分隔符，裸 OBU 码流用它标出时间单元边界。
				stream = append(stream, 0x12, 0)
			}
			stream = append(stream, frame.Payload()...)
			stamps = append(stamps, frame.DTS)
		}
	}
	want := []uint64{0, 40, 80, 120, 160}
	if mode == "loss" || mode == "malformed" {
		want = []uint64{0, 40, 120, 160}
	}
	if mode == "malformed" && s.name == "av1" {
		want = []uint64{0, 120, 160}
	}
	if !slices.Equal(stamps, want) || len(packets) <= len(want) {
		t.Fatalf("%s/%s %d 包，实收帧时间 %v，期望分片帧 %v", s.name, mode, len(packets), stamps, want)
	}
	t.Logf("%s/%s %d 包，帧时间 %v ms", s.name, mode, len(packets), stamps)
	return s.probePlayback(t, stream, len(stamps))
}

// probePlayback 只交给 ffprobe 实际收到的帧，验证解码数量和分辨率，不从源文件补帧。
func (s extSample) probePlayback(t *testing.T, stream []byte, count int) string {
	format, codec := "mjpeg", "mjpeg"
	if s.name == "av1" {
		format, codec = "obu", "av1"
	}
	cmd := exec.CommandContext(t.Context(), "ffprobe", "-v", "error", "-f", format, "-i", "pipe:0", "-count_frames", "-show_entries", "stream=codec_name,width,height,nb_read_frames", "-of", "csv=p=0")
	cmd.Stdin = bytes.NewReader(stream)
	out, err := cmd.CombinedOutput()
	got := strings.TrimSpace(string(out))
	want := fmt.Sprintf("%s,96,64,%d", codec, count)
	if err != nil || got != want {
		t.Fatalf("ffprobe %v，期望 %s，实际 %s", err, want, got)
	}
	return got
}
