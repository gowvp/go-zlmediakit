package webrtc

import (
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	pion "github.com/pion/webrtc/v4"
)

// TestConfigAnswerParams 走播放应答实际使用的编码选择和 fmtp 生成路径，检查切换和恢复。
// 三次都用同一份 offer，比较无源时的保留编码和码率声明，不推断发送端实际吞吐。
func TestConfigAnswerParams(t *testing.T) {
	const video = "m=video 9 UDP/TLS/RTP/SAVPF 96 97\r\nc=IN IP4 0.0.0.0\r\n" +
		"a=rtpmap:96 H264/90000\r\na=rtpmap:97 VP8/90000\r\na=sendrecv\r\n"
	offer, err := NormalizeOffer(testOfferAudio + video)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.New()
	file := filepath.Join(t.TempDir(), "config.ini")
	for _, change := range []bool{false, true, false} {
		audio, picture, params := "PCMA", "H264", ""
		values := map[string]string{
			"rtc.preferredCodecA": "PCMA,PCMU", "rtc.preferredCodecV": "H264,VP8",
			"rtc.min_bitrate": "0", "rtc.start_bitrate": "0", "rtc.max_bitrate": "0",
		}
		if change {
			values["rtc.preferredCodecA"], values["rtc.preferredCodecV"] = "PCMU,PCMA", "VP8,H264"
			values["rtc.min_bitrate"], values["rtc.start_bitrate"], values["rtc.max_bitrate"] = "300", "800", "1500"
			audio, picture = "PCMU", "VP8"
			params = "x-google-max-bitrate=1500;x-google-min-bitrate=300;x-google-start-bitrate=800"
		}
		if _, err := cfg.Update(values, nil, file); err != nil {
			t.Fatal(err)
		}
		s := LoadSettings(cfg.Snapshot())
		a := inactiveCodec(offer, offer.MediaDescriptions[0], s, false)
		v := inactiveCodec(offer, offer.MediaDescriptions[1], s, false)
		tr := playTrack{plan: v}
		if got := tr.formatParams(offer.MediaDescriptions[1], s); got != params || a.Name != audio || v.Name != picture {
			t.Fatalf("切换=%t，实际应答 %s %s %q，期望 %s %s %q", change, a.Name, v.Name, got, audio, picture, params)
		}
	}
}

// TestConfigICEInterface 让 Pion 在回环接口收集本机候选，对照不存在的网卡。
// 只遍历一次本机接口，选系统实际使用的回环名称，不假设 Linux 和 macOS 的设备同名。
func TestConfigICEInterface(t *testing.T) {
	interfaces, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	var loop string
	for _, iface := range interfaces {
		if iface.Flags&(net.FlagLoopback|net.FlagUp) == net.FlagLoopback|net.FlagUp {
			loop = iface.Name
			break
		}
	}
	if loop == "" {
		t.Fatal("未找到启用的回环网卡")
	}
	cfg := config.New()
	file := filepath.Join(t.TempDir(), "config.ini")
	for _, name := range []string{loop, "zlm-no-such-interface", loop} {
		if _, err := cfg.Update(map[string]string{"rtc.interfaces": name}, nil, file); err != nil {
			t.Fatal(err)
		}
		lines := interfaceOffer(t, cfg.Snapshot())
		candidate := strings.Contains(lines, "a=candidate:")
		if candidate != (name == loop) || candidate && !strings.Contains(lines, " 127.0.0.1 ") {
			t.Fatalf("网卡 %q 的候选不符合预期，实际有候选=%t", name, candidate)
		}
	}
}

// interfaceOffer 复用实际主动端收集候选，不连接外部 STUN 或 TURN 服务。
func interfaceOffer(t *testing.T, snap *config.Snapshot) string {
	t.Helper()
	p, err := clientPeer(t.Context(), snap)
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	pc := p.pc
	if _, err := pc.CreateDataChannel("local", nil); err != nil {
		t.Fatal(err)
	}
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	done := pion.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
		return pc.LocalDescription().SDP
	case <-time.After(feedbackTimeout):
		t.Fatal("本机候选收集超时")
	}
	return ""
}
