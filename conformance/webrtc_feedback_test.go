package conformance

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/pion/ice/v4"
	pion "github.com/pion/webrtc/v4"
)

// lostVideoPacket 只丢第六个视频包，让前几个包先建好接收轨道，后续包能触发 NACK。
const lostVideoPacket = 6

// lossConn 在解密之前丢弃一份 SRTP，以免接收端的防重放机制误判重发包。
type lossConn struct {
	net.PacketConn
	count int
	lost  chan uint16
}

// ReadFrom 只计动态负载类型的视频，放过 ICE、DTLS 和 RTCP。每次最多多读一个包。
func (c *lossConn) ReadFrom(b []byte) (int, net.Addr, error) {
	n, addr, err := c.PacketConn.ReadFrom(b)
	if err == nil && n >= 12 && b[0]>>6 == 2 && b[1]&127 >= 96 {
		c.count++
		if c.count == lostVideoPacket {
			c.lost <- binary.BigEndian.Uint16(b[2:4])
			return c.PacketConn.ReadFrom(b)
		}
	}
	return n, addr, err
}

// TestWebRTCRepairedGOP 在推完样本后入会，校验缓存的首段视频能在一次真实网络丢包后完整恢复。
func TestWebRTCRepairedGOP(t *testing.T) {
	c := rtcCase(t, nil, hlsOverlay("rtc", "externIP", "127.0.0.1"), hlsOverlay("general", "wait_add_track_ms", "0"))
	rtcPublisher(t, c)
	udp, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	conn := &lossConn{PacketConn: udp, lost: make(chan uint16, 1)}
	mux := ice.NewUDPMuxDefault(ice.UDPMuxParams{UDPConn: conn})
	t.Cleanup(func() {
		if err := mux.Close(); err != nil {
			t.Error(err)
		}
	})
	var se pion.SettingEngine
	se.SetIncludeLoopbackCandidate(true)
	se.SetNetworkTypes([]pion.NetworkType{pion.NetworkTypeUDP4})
	se.SetICEUDPMux(mux)
	start := time.Now()
	r := rtcConnect(t, c, pion.WithSettingEngine(se))
	select {
	case tr := <-r.track:
		t.Log("缓存首包耗时（含握手）", time.Since(start))
		hash := checkRecoveredVideo(t, tr, conn.lost)
		c.Doc("repaired-payload", func(harness.Server) (any, error) { return hash, nil })
	case <-time.After(rtcDeadline):
		t.Fatal("没有收到缓存视频", r.pc.ConnectionState())
	}
}

// checkRecoveredVideo 按序号复原前七包，要求缺包在后续包之后到达，比较恢复出的内容而非随机序号和时间。
// 允许超长：在同一条读取循环中对照丢包、重发和前七包内容，避免额外消费轨道。
func checkRecoveredVideo(t *testing.T, tr *pion.TrackRemote, lost <-chan uint16) string {
	if err := tr.SetReadDeadline(time.Now().Add(rtcDeadline)); err != nil {
		t.Fatal(err)
	}
	var payload [lostVideoPacket + 1][]byte
	var first uint16
	for i := 0; ; i++ {
		pkt, _, err := tr.ReadRTP()
		if err != nil {
			t.Fatalf("丢包后未收齐，已收 %d 包，%v", i, err)
		}
		if i == 0 {
			first = pkt.SequenceNumber
		}
		index := int(pkt.SequenceNumber - first)
		if index >= len(payload) {
			continue
		}
		payload[index] = pkt.Payload
		if index != lostVideoPacket-1 {
			continue
		}
		select {
		case want := <-lost:
			if want != pkt.SequenceNumber {
				t.Fatal("恢复序号不符", want, pkt.SequenceNumber)
			}
		default:
			t.Fatal("未触发丢包")
		}
		var hashes []string
		for j, p := range payload {
			hashes = append(hashes, fmt.Sprintf("%x", sha256.Sum256(p)))
			if len(p) == 0 {
				t.Fatal("没有收到后续包或视频内容缺失", j)
			}
		}
		t.Logf("NACK 恢复序号 %d，载荷 SHA256 %x", pkt.SequenceNumber, sha256.Sum256(pkt.Payload))
		return fmt.Sprint(hashes)
	}
}
