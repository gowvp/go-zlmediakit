package rtmpmedia

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// TestRTMPNALFrameSharesBoundedStorage 验证较大NAL共享原包数据、小切片不拖住过大底层缓冲。
func TestRTMPNALFrameSharesBoundedStorage(t *testing.T) {
	for _, codec := range []media.CodecID{media.CodecH264, media.CodecH265} {
		// 原包由缓存/异步订阅持有，转换不能修改长度前缀或载荷。
		raw := make([]byte, 4096)
		unit := raw[5:4000:4000]
		binary.BigEndian.PutUint32(unit, uint32(len(unit)-4))
		copy(unit[4:], []byte{0x65, 0x80, 3, 4, 5})
		before := bytes.Clone(raw)
		frame := rtmpNALFrame(codec, 100, 120, unit, cap(raw))
		if &frame.Payload()[0] != &unit[4] || !bytes.Equal(frame.Payload(), unit[4:]) || frame.DTS != 100 || frame.PTS != 120 {
			t.Fatal("大NAL未共享同一底层存储或元数据改变")
		}
		want := append([]byte{0, 0, 0, 1}, unit[4:]...)
		if !bytes.Equal(frame.AnnexBData(), want) || !bytes.Equal(frame.AppendAnnexB([]byte{9}), append([]byte{9}, want...)) || !bytes.Equal(raw, before) {
			t.Fatal("AnnexB 物化不等价或修改了原始RTMP包")
		}
		smallBacking := make([]byte, 4096)
		small := smallBacking[12:32:32]
		binary.BigEndian.PutUint32(small, uint32(len(small)-4))
		copy(small[4:], []byte{0x41, 0x80})
		f := rtmpNALFrame(codec, 10, 10, small, cap(smallBacking))
		if &f.Payload()[0] == &small[4] || !bytes.Equal(f.Payload(), small[4:]) {
			t.Fatal("小NAL不应维持整个大包的生命周期")
		}
	}
}

// TestSplitNALUSizeKeepsPrefixAndBounds 验证NAL长度前缀切分、容量界限与畸形数据处理。
func TestSplitNALUSizeKeepsPrefixAndBounds(t *testing.T) {
	data := []byte{0, 0, 0, 2, 0x65, 0x80, 0, 0, 0, 0, 0, 0, 0, 1, 0x41, 0, 0, 0, 9, 0x22}
	var got [][]byte
	splitNALUSize(data, func(unit []byte) {
		if cap(unit) != len(unit) {
			t.Fatal("切片容量可覆盖下一个NAL")
		}
		got = append(got, unit)
	})
	if len(got) != 3 || !bytes.Equal(got[0], data[:6]) || len(got[1]) != 4 || !bytes.Equal(got[2], data[10:15]) {
		t.Fatalf("非法/空/后续NAL分割错误: %x", got)
	}
}

// TestRTMPNALFrameCompactFiller 验证小填充NAL不会维持大包生命周期，也不改变原码和时间。
func TestRTMPNALFrameCompactFiller(t *testing.T) {
	raw := make([]byte, 4096)
	unit := raw[5:1029:1029]
	binary.BigEndian.PutUint32(unit, uint32(len(unit)-4))
	unit[4] = 0x0c
	for i := 5; i < len(unit)-1; i++ {
		unit[i] = 0xff
	}
	unit[len(unit)-1] = 0x80
	before := bytes.Clone(unit)
	frame := rtmpNALFrame(media.CodecH264, 100, 140, unit, cap(raw))
	if frame.Data != nil || frame.DTS != 100 || frame.PTS != 140 ||
		!bytes.Equal(frame.Payload(), before[4:]) || !bytes.Equal(frame.AnnexBData(), append([]byte{0, 0, 0, 1}, before[4:]...)) ||
		!bytes.Equal(unit, before) {
		t.Fatal("紧凑填充或PTS/DTS语义改变")
	}
	unit[100] = 2
	malformed := rtmpNALFrame(media.CodecH264, 100, 140, unit, cap(raw))
	if malformed.Data == nil || !bytes.Equal(malformed.Payload(), unit[4:]) {
		t.Fatal("非标准填充必须保留原复制")
	}
}
