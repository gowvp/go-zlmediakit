package hls

import (
	"bytes"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// TestFrameMerger_GroupsSameTimestamp 同一时间戳的配置帧和关键帧合成一个访问单元，在下一个时间戳的帧到来时输出。
func TestFrameMerger_GroupsSameTimestamp(t *testing.T) {
	var m frameMerger
	for _, nal := range [][]byte{nalSPS, nalPPS, nalIDR} {
		if out := m.input(h264Frame(nal, 100)); out != nil {
			t.Fatalf("同一时间戳的帧不该提前输出：%v", out)
		}
	}
	out := m.input(h264Frame(nalP, 140))
	if out == nil {
		t.Fatal("下一个时间戳的帧到来时应输出上一个访问单元")
	}
	want := bytes.Join([][]byte{nalSPS, nalPPS, nalIDR}, nil)
	if !bytes.Equal(out.data, want) || !out.key || out.dts != 100 || out.pts != 100 {
		t.Fatalf("合并结果 data=%x key=%v dts=%d pts=%d", out.data, out.key, out.dts, out.pts)
	}
}

// TestFrameMerger_SingleNALKeptAsIs 缓存里只有一个 NAL 时原样输出，没有起始码也不补。
func TestFrameMerger_SingleNALKeptAsIs(t *testing.T) {
	var m frameMerger
	raw := media.Frame{Codec: media.CodecH264, DTS: 10, PTS: 10, Data: []byte{0x41, 0x9a, 0x01}, Prefix: 0}
	m.input(raw)
	out := m.flush()
	if out == nil || !bytes.Equal(out.data, raw.Data) || out.key {
		t.Fatalf("单个 NAL 应原样输出：%+v", out)
	}
	if m.flush() != nil {
		t.Fatal("缓存已清空，再 flush 应返回 nil")
	}
}

// TestFrameMerger_AddsStartCode 多个 NAL 合并时，没有起始码的补 4 字节起始码，自带起始码的原样拼接。
func TestFrameMerger_AddsStartCode(t *testing.T) {
	var m frameMerger
	bare := media.Frame{Codec: media.CodecH264, DTS: 10, PTS: 10, Data: []byte{0x67, 0x42, 0x00}, Prefix: 0}
	m.input(bare)
	m.input(h264Frame(nalPPS, 10))
	out := m.flush()
	want := append(append([]byte{0, 0, 0, 1}, bare.Data...), nalPPS...)
	if out == nil || !bytes.Equal(out.data, want) {
		t.Fatalf("合并结果 %x，期望 %x", out.data, want)
	}
}

// TestFrameMerger_PTSFallback 显示时间戳为 0 时取解码时间戳；不为 0 时保持原值。
func TestFrameMerger_PTSFallback(t *testing.T) {
	var m frameMerger
	f := h264Frame(nalIDR, 500)
	f.PTS = 0
	m.input(f)
	if out := m.flush(); out == nil || out.pts != 500 {
		t.Fatalf("pts 应取 dts：%+v", out)
	}
	f.PTS = 540
	m.input(f)
	if out := m.flush(); out == nil || out.pts != 540 {
		t.Fatalf("pts 应保持 540：%+v", out)
	}
}

// TestFrameMerger_FlushOnDecodableOrConfig 缓存里已有可解码帧时，新的可解码帧或配置帧（即使时间戳相同）都要先输出缓存；
// 不可解码、不是配置的帧（SEI）时间戳相同就继续合并。
func TestFrameMerger_FlushOnDecodableOrConfig(t *testing.T) {
	sei := []byte{0, 0, 0, 1, 0x06, 0x05, 0x01}
	var m frameMerger
	m.input(h264Frame(nalIDR, 100))
	if out := m.input(h264Frame(sei, 100)); out != nil {
		t.Fatal("同时间戳的 SEI 应并入当前访问单元")
	}
	if out := m.input(h264Frame(nalP, 100)); out == nil {
		t.Fatal("同时间戳的可解码帧应先输出缓存")
	}
	if out := m.input(h264Frame(nalSPS, 100)); out == nil {
		t.Fatal("配置帧应先输出缓存里的可解码帧")
	}
}

// TestFrameMerger_CacheLimit 缓存里一直没有可解码帧时，超过上限才强制输出；有可解码帧但时间戳不变时同样受上限约束。
func TestFrameMerger_CacheLimit(t *testing.T) {
	sei := []byte{0, 0, 0, 1, 0x06, 0x05, 0x01}
	var m frameMerger
	for i := range maxMergeCache + 1 {
		if out := m.input(h264Frame(sei, 7)); out != nil {
			t.Fatalf("第 %d 个 NAL 不该输出", i)
		}
	}
	if out := m.input(h264Frame(sei, 7)); out == nil {
		t.Fatalf("缓存超过 %d 个 NAL 要强制输出", maxMergeCache)
	}

	m.clear()
	m.input(h264Frame(nalIDR, 9))
	for i := range maxMergeCache {
		if out := m.input(h264Frame(sei, 9)); out != nil {
			t.Fatalf("有可解码帧时第 %d 个同时间戳 NAL 不该输出", i)
		}
	}
	if out := m.input(h264Frame(sei, 9)); out == nil {
		t.Fatal("有可解码帧时缓存超限也要输出")
	}
}

// TestFrameMerger_Clear clear 丢掉缓存和「有可解码帧」的记忆。
func TestFrameMerger_Clear(t *testing.T) {
	var m frameMerger
	m.input(h264Frame(nalIDR, 1))
	m.clear()
	if m.flush() != nil || m.haveDecode {
		t.Fatal("clear 之后缓存应为空")
	}
	if out := m.input(h264Frame(nalSPS, 2)); out != nil {
		t.Fatal("清空之后的第一帧不该有输出")
	}
}
