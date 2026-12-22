package conformance

import (
	"fmt"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
	"github.com/pion/rtp"
	pion "github.com/pion/webrtc/v4"
)

const (
	// burstFirstPackets 是首批连续发出的 RTP 包数：SPS、PPS、IDR 各一个，后面是预测帧。
	burstFirstPackets = 9
	// burstIDRSeq 是首批包里 IDR 的序号，从它开始带 marker 位。
	burstIDRSeq = 3
	// burstOnlineWait 是首批包发完后等待流上线的时限。
	burstOnlineWait = 8 * time.Second
	// burstPollInterval 是轮询在线状态的间隔，是否上线由接口内容判断。
	burstPollInterval = 50 * time.Millisecond
	// burstRounds 是每个用例反复建流的轮数。回环上首批包偶发乱序，单轮失败概率只有约 4% 到 9%，
	// 轮数取 30 时，修复前的实现每次运行约 60% 的概率失败（Go 版连跑 10 次实测 6 次失败），所以黑盒只是概率性保护；
	// 确定性保护在 internal/webrtc 的单元用例（TestPushInputReordersFirstBurst、TestPushInputCopiesBufferedPackets）。
	burstRounds = 30
)

// burstNAL 按序号选首批包的 NAL：1 是 SPS，2 是 PPS，3 是 IDR，其余是预测帧。
func burstNAL(seq int) []byte {
	switch seq {
	case 1:
		return w.H264SPS()
	case 2:
		return w.H264PPS()
	case burstIDRSeq:
		return w.H264IDR()
	}
	return w.H264P()
}

// burstSend 连续写出首批 RTP 包；gap 大于 0 时包与包之间按它隔开，等于 0 就是不停顿的突发。
func burstSend(t *testing.T, track *pion.TrackLocalStaticRTP, gap time.Duration) {
	t.Helper()
	for seq := 1; seq <= burstFirstPackets; seq++ {
		pkt := &rtp.Packet{Header: rtp.Header{Version: 2, Marker: seq >= burstIDRSeq, SequenceNumber: uint16(seq), Timestamp: uint32(max(seq-burstIDRSeq, 0)) * 3000}, Payload: burstNAL(seq)}
		if err := track.WriteRTP(pkt); err != nil {
			t.Fatal(err)
		}
		if gap > 0 {
			time.Sleep(gap) // 按指定节奏发包，不是等结果
		}
	}
}

// burstOnline 轮询 isMediaOnline，直到流上线或超过时限，返回是否上线。
func burstOnline(t *testing.T, srv harness.Server, name string) bool {
	t.Helper()
	for deadline := time.Now().Add(burstOnlineWait); time.Now().Before(deadline); time.Sleep(burstPollInterval) {
		res := shellAPI(t, srv, "isMediaOnline", "schema", "rtmp", "vhost", "__defaultVhost__", "app", "live", "stream", name)
		if online, _ := res["online"].(bool); online {
			return true
		}
	}
	return false
}

// TestWHIPBurstOnline 用 WHIP 反复建流，首批 9 个 RTP 包（SPS、PPS、IDR 和 6 个预测帧）连续发出，
// 核对每一轮都能在 8 秒内查到流上线。回环上首批包会偶发乱序到达（最先到的不是 SPS），
// 官方版 30 轮全部上线；逐包间隔 2 毫秒作为对照，两端都应全部上线。
func TestWHIPBurstOnline(t *testing.T) {
	for _, tc := range []struct {
		name string
		gap  time.Duration
	}{{"burst", 0}, {"gap2ms", 2 * time.Millisecond}} {
		t.Run(tc.name, func(t *testing.T) {
			c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Name: "TestWHIPBurstOnline_" + tc.name, Mutates: "WHIP 反复推流并查询在线状态", Start: lossRTCStart()})
			c.Doc("上线", func(srv harness.Server) (any, error) {
				online := 0
				for i := range burstRounds {
					name := fmt.Sprintf("burst%d", i)
					pc, track := lossPublisher(t, srv, name)
					burstSend(t, track, tc.gap)
					if burstOnline(t, srv, name) {
						online++
					}
					if err := pc.Close(); err != nil {
						return nil, err
					}
				}
				return map[string]any{"rounds": burstRounds, "online": online}, nil
			})
		})
	}
}
