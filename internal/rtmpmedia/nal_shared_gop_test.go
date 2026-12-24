package rtmpmedia

import (
	"bytes"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/ring"
)

func TestDirectNALSharedBetweenGOPs(t *testing.T) {
	reg, mr := muxerRegistry(nil)
	pub := publishN(t, reg, "nal-share", 1)[0]
	defer pub.Stop(0)
	feed(t, pub)
	s := pub.(*Publisher).stream
	src := mr.Find(media.SchemaRTSP, testVhost, "live", "nal-share")
	mux, err := media.MuxerFromSource(src)
	if err != nil {
		t.Fatal(err)
	}
	frames := mux.Subscribe(ring.SubOptions{})
	defer frames.Close()
	raw := s.Subscribe()
	defer raw.Close()
	pkt := testPackets()[4]
	pkt.Payload = append(make([]byte, 0, len(pkt.Payload)), pkt.Payload...)
	pkt.Timestamp = 1234
	pkt.Payload[len(pkt.Payload)-1] ^= 0x01
	before := bytes.Clone(pkt.Payload)
	if err := pub.WritePacket(pkt); err != nil {
		t.Fatal(err)
	}
	next := testPackets()[4]
	next.Timestamp = 2000
	if err := pub.WritePacket(next); err != nil {
		t.Fatal(err)
	}
	deadline := time.NewTimer(testWait)
	defer deadline.Stop()
	var gotRaw, gotFrame bool
	for !gotRaw || !gotFrame {
		select {
		case item, ok := <-frames.C():
			if !ok {
				t.Fatal("跨协议订阅提前结束")
			}
			f := item.Data.Value()
			if f.Codec == media.CodecH264 && bytes.Equal(f.Payload(), before[9:]) {
				if &f.Payload()[0] != &pkt.Payload[9] {
					t.Fatal("两份GOP未共享对应的NAL")
				}
				gotFrame = true
			}
		case item, ok := <-raw.C():
			if !ok {
				t.Fatal("原始订阅提前结束")
			}
			if item.Data.Timestamp == pkt.Timestamp && bytes.Equal(item.Data.Payload, before) {
				gotRaw = true
			}
		case <-deadline.C:
			t.Fatalf("没有收到原始包和跨协议帧：%t/%t", gotRaw, gotFrame)
		}
	}
	if !bytes.Equal(pkt.Payload, before) {
		t.Fatal("共享解包修改了原始RTMP数据")
	}
}
