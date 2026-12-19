package conformance

import (
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// TestRTPSenderReturn 验证同一条外发连接收到的反向 PS 包会发布为独立媒体流，停止外发会同步撤销。
func TestRTPSenderReturn(t *testing.T) {
	for _, network := range []string{"UDP", "TCP"} {
		t.Run(network, func(t *testing.T) {
			t.Parallel()
			c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "外发连接接收反向 PS 流并注销"})
			tcp := network == "TCP"
			pkts := rtpPackets(t, 1)
			src := senderSource(t, c, "sender", pkts[:senderPrime], false)
			port := senderStart(t, c, senderAPI("startSendRtpPassive", "is_udp", senderFlag(!tcp), "ssrc", "12345", "recv_stream_id", "back"))
			peer := senderDial(t, port, tcp)
			if !tcp {
				if _, err := peer.Write([]byte("hello")); err != nil {
					t.Fatal(err)
				}
			}
			senderFeed(t, src, pkts[senderPrime:])
			senderRead(t, peer, tcp, 96)
			rtpSend(t, peer, rtpPackets(t, 99), tcp)
			senderWaitReturn(t, c, true)
			rtpHTTP(c, senderAPI("stopSendRtp"))
			senderWaitReturn(t, c, false)
		})
	}
}

// senderWaitReturn 轮询真实媒体注册表，金样只记录最终状态，避免调度时间影响轮询次数。
func senderWaitReturn(t *testing.T, c *harness.Case, want bool) {
	kv := []string{"schema", "rtsp", "vhost", "__defaultVhost__", "app", "rtp", "stream", "back"}
	deadline := time.After(senderWait)
	for {
		if rtpQuery(t, c, "isMediaOnline", kv...)["online"] == want {
			rtpHTTP(c, harness.API("isMediaOnline", kv...))
			return
		}
		select {
		case <-deadline:
			t.Fatalf("反向流没有变为 online=%t", want)
		case <-time.After(rtpPollInterval):
		}
	}
}
