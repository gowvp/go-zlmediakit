package conformance

import (
	"bytes"
	"encoding/binary"
	"net"
	"strconv"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/internal/mpegps"
	"github.com/gowvp/go-zlmediakit/internal/rtpserver/rtptest"
)

// voiceAPI 固定发送端身份，确认关闭的目标和继续发语音的源不是同一条流。
func voiceAPI(name string, args ...string) harness.Request {
	return harness.API(name, append([]string{"vhost", "__defaultVhost__", "app", "rtp", "stream", "voice"}, args...)...)
}

// voiceTalk 每次用明确的 SSRC 区分共享同一个目标的多个订阅。
func voiceTalk(id string) harness.Request {
	return voiceAPI("startSendRtpTalk", "recv_stream_id", "target", "ssrc", id, "type", "0", "pt", "8", "only_audio", "1")
}

// voiceSamples 不同阶段使用不同的采样值，避免把上一批残留的语音包误判成关流后收到的包。
func voiceSamples(t *testing.T, fill byte) [][]byte {
	pkts, err := rtptest.PSRTP(nil, rtptest.Options{SSRC: 88, Audio: &rtptest.Audio{Stream: mpegps.StreamG711A, FrameBytes: 160, Fill: fill, IntervalMs: 20, Count: 130}})
	if err != nil {
		t.Fatal(err)
	}
	return pkts
}

// TestRTPSenderTalkDisconnect 在目标通道被关闭后继续推送语音，核对发送失败通知和列表。
// 允许超长：两种传输必须走同一套建立、注销和重新订阅流程，才能对照关闭的时机。
func TestRTPSenderTalkDisconnect(t *testing.T) {
	for _, network := range []string{"TCP", "UDP"} {
		t.Run(network, func(t *testing.T) {
			t.Parallel()
			h := harness.StartHookServer(t)
			c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "关闭目标通道后继续发送语音", Start: harness.StartOptions{Hook: h, HookNames: []string{"on_send_rtp_stopped"}}})
			tcp := network == "TCP"
			pkts := voiceSamples(t, 0x59)
			src := senderSource(t, c, "voice", pkts[:20], false)
			target := senderSource(t, c, "target", rtpPackets(t, 89)[:senderPrime], tcp)
			port := senderStart(t, c, voiceTalk("12345"))
			if !tcp {
				senderStart(t, c, voiceTalk("12346"))
			}
			rtpSend(t, src, pkts[20:50], false)
			senderPacket(t, target, tcp, 8)
			rtpHTTP(c, harness.API("closeRtpServer", "stream_id", "target"))
			rtpWaitInfo(t, c, "target", false)
			if tcp {
				if err := target.Close(); err != nil {
					t.Fatal(err)
				}
				rtpSend(t, src, voiceSamples(t, 0x35)[50:90], false)
				senderObserveHook(c, 1)
			} else {
				checkVoiceUDP(t, c, h, src, target)
			}
			rtpHTTP(c, voiceAPI("listRtpSender"))
			rtpHTTP(c, voiceTalk("12347"))
			rtpHTTP(c, voiceAPI("stopSendRtp"))
			if !tcp {
				res := rtpQuery(t, c, "openRtpServer", "stream_id", "again", "port", strconv.Itoa(port))
				if res["code"] != float64(0) {
					t.Fatalf("最后一个发送端关停后无法重新使用目标端口 %v", res)
				}
			}
		})
	}
}

// checkVoiceUDP 校验收流下线后两路仍在发包，停止其中一路不应打断另一条。
func checkVoiceUDP(t *testing.T, c *harness.Case, h *harness.HookServer, src, target net.Conn) {
	rtpSend(t, src, voiceSamples(t, 0x35)[50:90], false)
	expectVoice(t, target, 0x35, 2)
	rtpHTTP(c, voiceAPI("stopSendRtp", "ssrc", "12345"))
	rtpSend(t, src, voiceSamples(t, 0x75)[90:], false)
	expectVoice(t, target, 0x75, 1)
	if calls, err := h.WaitFor(senderHook, 1, rtpNegativeWindow); err == nil {
		t.Fatalf("关闭 UDP 收流误报 %v", calls)
	}
}

// expectVoice 每轮每路最多 8 个新包与 8 个缓存包，两个发送者只读 32 个包即可判断结果。
func expectVoice(t *testing.T, target net.Conn, fill byte, count int) {
	seen := make(map[uint32]bool)
	for range 32 {
		p := senderPacket(t, target, false, 8)
		id := binary.BigEndian.Uint32(p[8:])
		if bytes.Equal(p[12:], bytes.Repeat([]byte{fill}, 800)) {
			if id != 12346 && (id != 12345 || count == 1) {
				t.Fatalf("非预期发送者 %d", id)
			}
			seen[id] = true
			if len(seen) == count {
				return
			}
		}
	}
	t.Fatalf("未收到新语音包 %v", seen)
}
