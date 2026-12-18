package wsx

import (
	"encoding/binary"
	"io"
)

// 帧操作码，RFC 6455 第 5.2 节。
const (
	OpContinuation byte = 0x0
	OpText         byte = 0x1
	OpBinary       byte = 0x2
	OpClose        byte = 0x8
	OpPing         byte = 0x9
	OpPong         byte = 0xa
)

const (
	// len16Marker 和 len64Marker 是 7 位长度字段里表示「后面跟 2 字节 / 8 字节真实长度」的取值。
	len16Marker = 126
	len64Marker = 127
	// maxHeaderLen 是帧头的最大字节数：2 字节固定头 + 8 字节长度 + 4 字节掩码。
	maxHeaderLen = 14
)

// Header 是一个帧的帧头。官方版解码时不校验任何字段，所以这里也只是如实读出。
type Header struct {
	Fin      bool
	Reserved uint8 // RSV1~RSV3 三位，取值 0~7
	Opcode   byte  // 低 4 位
	Masked   bool
	Mask     [4]byte // Masked 为真时有效
	Len      uint64  // 负载长度
}

// AppendHeader 把帧头编码追加到 dst：长度小于 126 用 1 字节，不超过 0xFFFF 用 126 加 2 字节，
// 其他用 127 加 8 字节（和官方版 encode 一致）；Masked 为真时在长度后面写 4 字节掩码。
func AppendHeader(dst []byte, h Header) []byte {
	b0 := (h.Reserved&0x07)<<4 | h.Opcode&0x0f
	if h.Fin {
		b0 |= 0x80
	}
	var b1 byte
	if h.Masked {
		b1 = 0x80
	}
	switch {
	case h.Len < len16Marker:
		dst = append(dst, b0, b1|byte(h.Len))
	case h.Len <= 0xffff:
		dst = append(dst, b0, b1|len16Marker)
		dst = binary.BigEndian.AppendUint16(dst, uint16(h.Len))
	default:
		dst = append(dst, b0, b1|len64Marker)
		dst = binary.BigEndian.AppendUint64(dst, h.Len)
	}
	if h.Masked {
		dst = append(dst, h.Mask[:]...)
	}
	return dst
}

// ReadHeader 从 r 读出一个帧头。一个字节都没读到就遇到结束返回 io.EOF；
// 读到一半遇到结束返回 io.ErrUnexpectedEOF。读帧头只会读到帧头末尾，不会多读负载。
func ReadHeader(r io.Reader) (Header, error) {
	var fixed [2]byte
	if _, err := io.ReadFull(r, fixed[:]); err != nil {
		return Header{}, err
	}
	h := Header{
		Fin:      fixed[0]&0x80 != 0,
		Reserved: fixed[0] >> 4 & 0x07,
		Opcode:   fixed[0] & 0x0f,
		Masked:   fixed[1]&0x80 != 0,
		Len:      uint64(fixed[1] & 0x7f),
	}
	var ext [8]byte
	switch h.Len {
	case len16Marker:
		if err := readMore(r, ext[:2]); err != nil {
			return Header{}, err
		}
		h.Len = uint64(binary.BigEndian.Uint16(ext[:2]))
	case len64Marker:
		if err := readMore(r, ext[:8]); err != nil {
			return Header{}, err
		}
		h.Len = binary.BigEndian.Uint64(ext[:8])
	}
	if h.Masked {
		if err := readMore(r, h.Mask[:]); err != nil {
			return Header{}, err
		}
	}
	return h, nil
}

// readMore 读满 buf；帧头已经读了一部分，这里遇到结束一律算 io.ErrUnexpectedEOF。
func readMore(r io.Reader, buf []byte) error {
	_, err := io.ReadFull(r, buf)
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}
