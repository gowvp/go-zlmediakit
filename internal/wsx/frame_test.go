package wsx

import (
	"bytes"
	"errors"
	"io"
	"testing"
	"testing/iotest"
)

// TestFrameHeader_Lengths 帧头字节在长度边界上逐字节符合 RFC 6455 和官方版 encode：
// 小于 126 一个字节，不超过 0xFFFF 用 126 加两字节，其他用 127 加八字节。
func TestFrameHeader_Lengths(t *testing.T) {
	cases := []struct {
		n    uint64
		want []byte
	}{
		{0, []byte{0x82, 0x00}},
		{125, []byte{0x82, 0x7d}},
		{126, []byte{0x82, 0x7e, 0x00, 0x7e}},
		{65535, []byte{0x82, 0x7e, 0xff, 0xff}},
		{65536, []byte{0x82, 0x7f, 0, 0, 0, 0, 0, 1, 0, 0}},
		{1 << 32, []byte{0x82, 0x7f, 0, 0, 0, 1, 0, 0, 0, 0}},
	}
	for _, c := range cases {
		got := AppendHeader(nil, Header{Fin: true, Opcode: OpBinary, Len: c.n})
		if !bytes.Equal(got, c.want) {
			t.Errorf("len %d: got % x want % x", c.n, got, c.want)
		}
		back, err := ReadHeader(bytes.NewReader(got))
		if err != nil || back.Len != c.n || back.Opcode != OpBinary || !back.Fin || back.Masked {
			t.Errorf("len %d: 回读 %+v err=%v", c.n, back, err)
		}
	}
}

// TestFrameHeader_Masked 带掩码的帧头：掩码位置 1，4 字节掩码紧跟长度之后。
func TestFrameHeader_Masked(t *testing.T) {
	h := Header{Fin: true, Opcode: OpText, Len: 3, Masked: true, Mask: [4]byte{1, 2, 3, 4}}
	got := AppendHeader(nil, h)
	if want := []byte{0x81, 0x83, 1, 2, 3, 4}; !bytes.Equal(got, want) {
		t.Fatalf("got % x want % x", got, want)
	}
	back, err := ReadHeader(bytes.NewReader(got))
	if err != nil || back != h {
		t.Fatalf("back=%+v err=%v", back, err)
	}
}

// TestReadHeader_ReservedBitsAndOpcodesAccepted 官方版解码不校验 RSV 和操作码，保留位和保留操作码都照常读出。
func TestReadHeader_ReservedBitsAndOpcodesAccepted(t *testing.T) {
	h, err := ReadHeader(bytes.NewReader([]byte{0x7f, 0x00}))
	if err != nil || h.Fin || h.Reserved != 7 || h.Opcode != 0xf {
		t.Fatalf("h=%+v err=%v", h, err)
	}
}

// TestReadHeader_Max64BitLength 64 位长度最高位为 1 也照读（官方版不校验），不会 panic。
func TestReadHeader_Max64BitLength(t *testing.T) {
	data := []byte{0x82, 0x7f, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}
	h, err := ReadHeader(bytes.NewReader(data))
	if err != nil || h.Len != ^uint64(0) {
		t.Fatalf("h=%+v err=%v", h, err)
	}
}

// TestReadHeader_Truncated 帧头不完整时返回 io.ErrUnexpectedEOF；一个字节都没有时返回 io.EOF。
func TestReadHeader_Truncated(t *testing.T) {
	full := AppendHeader(nil, Header{Fin: true, Opcode: OpBinary, Len: 70000, Masked: true, Mask: [4]byte{9, 9, 9, 9}})
	for n := 1; n < len(full); n++ {
		if _, err := ReadHeader(bytes.NewReader(full[:n])); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("截到 %d 字节：err=%v", n, err)
		}
	}
	if _, err := ReadHeader(bytes.NewReader(nil)); !errors.Is(err, io.EOF) {
		t.Errorf("空输入：err=%v", err)
	}
}

// TestReadHeader_OneByteAtATime 数据一次只来一个字节也能读出完整帧头。
func TestReadHeader_OneByteAtATime(t *testing.T) {
	want := Header{Fin: true, Opcode: OpBinary, Len: 70000, Masked: true, Mask: [4]byte{5, 6, 7, 8}}
	got, err := ReadHeader(iotest.OneByteReader(bytes.NewReader(AppendHeader(nil, want))))
	if err != nil || got != want {
		t.Fatalf("got=%+v err=%v", got, err)
	}
}
