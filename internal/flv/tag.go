package flv

import (
	"encoding/binary"
	"io"

	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

const (
	fileHeaderLen = 9
	tagHeaderLen  = 11
	prevTagLen    = 4

	flvVersion     = 1
	typeScriptData = 18 // onMetaData 等脚本标签，对应 RTMP TypeData
)

// WriteFileHeader 写入 9 字节 FLV 文件头，后面紧跟 PreviousTagSize0（4 字节 0）。
func WriteFileHeader(w io.Writer, haveVideo, haveAudio bool) error {
	var flags byte
	if haveVideo {
		flags |= 0x01
	}
	if haveAudio {
		flags |= 0x04
	}
	hdr := []byte{'F', 'L', 'V', flvVersion, flags, 0, 0, 0, fileHeaderLen}
	if _, err := w.Write(hdr); err != nil {
		return err
	}
	_, err := w.Write([]byte{0, 0, 0, 0})
	return err
}

// WriteTag 把一个 RTMP 包打成 FLV 标签（11 字节头 + 负载 + PreviousTagSize），类型与官方 FlvMuxer 一致。
func WriteTag(w io.Writer, pkt *rtmp.Packet) error {
	body := pkt.PayloadBytes()
	typ := pkt.Type
	if typ == rtmp.TypeData {
		typ = typeScriptData
	}
	var th [tagHeaderLen]byte
	th[0] = typ
	putBE24(th[1:4], uint32(len(body)))
	putBE24(th[4:7], pkt.Timestamp&0xffffff)
	th[7] = byte(pkt.Timestamp >> 24)
	if _, err := w.Write(th[:]); err != nil {
		return err
	}
	if len(body) > 0 {
		if _, err := w.Write(body); err != nil {
			return err
		}
	}
	size := uint32(tagHeaderLen + len(body))
	var prev [prevTagLen]byte
	binary.BigEndian.PutUint32(prev[:], size)
	_, err := w.Write(prev[:])
	return err
}

// putBE24 把 v 的低位三个字节按大端写入 dst（长度须为 3）。
func putBE24(dst []byte, v uint32) {
	dst[0] = byte(v >> 16)
	dst[1] = byte(v >> 8)
	dst[2] = byte(v)
}
