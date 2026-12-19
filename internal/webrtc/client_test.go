package webrtc

import (
	"strings"
	"testing"

	pionrtp "github.com/pion/rtp"
)

// TestClientURL 验证地址缺项和协议选择，避免把鉴权参数拼进流名。
func TestClientURL(t *testing.T) {
	for _, bad := range []string{"", "file:///tmp/x", "webrtc://host/x", "webrtc:///x/y", "webrtc://host/x/" + strings.Repeat("z", maxClientURL)} {
		if _, err := clientURL(bad, false); err == nil {
			t.Fatal("接受了非法地址", len(bad))
		}
	}
	got, err := clientURL("webrtcs://localhost:8443/live/camera?token=a%2Fb", true)
	if err != nil || got != "https://localhost:8443/index/api/whip?app=live&stream=camera&token=a%2Fb" {
		t.Fatal(got, err)
	}
}

// TestRIDSafety 只接受声明过的安全层名，不能让网络字段把流名变成路径。
func TestRIDSafety(t *testing.T) {
	for _, bad := range []string{"", "../a", "q/x", "中文", strings.Repeat("z", maxRIDLen+1)} {
		if validRID(bad) {
			t.Fatal(bad)
		}
	}
	if !validRID("lo-1") {
		t.Fatal("拒绝合法 RID")
	}
}

// TestNativeConfigSequence 验证每个 GOP 都能恢复参数集，插入后保持序号连续且不修改原始订阅包。
func TestNativeConfigSequence(t *testing.T) {
	tr := &playTrack{configFrames: [][]byte{{0x67}, {0x68}}}
	next := uint16(65534)
	for i, key := range []bool{true, false, true, false} {
		pkt := pionrtp.Packet{Header: pionrtp.Header{Version: 2, SequenceNumber: uint16(65534 + i), Timestamp: uint32(90000 * i), Marker: true}, Payload: []byte{0x65}}
		packets := tr.nativePackets(pkt, key)
		if key && len(packets) != 3 || !key && len(packets) != 1 {
			t.Fatal(len(packets))
		}
		for j, part := range packets {
			if part.SequenceNumber != next || part.Timestamp != pkt.Timestamp || part.Marker != (j == len(packets)-1) {
				t.Fatal(part.Header)
			}
			next++
		}
		if pkt.SequenceNumber != uint16(65534+i) {
			t.Fatal("修改了原始序号")
		}
	}
}
