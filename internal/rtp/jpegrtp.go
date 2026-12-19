package rtp

import (
	"bytes"
	"encoding/binary"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

const (
	jpegMainHeaderSize = 8
	// JPEG 一帧最多 16 MiB，和官方接收上限相同。
	jpegMaxFrameSize = 16 * 1024 * 1024
	jpegMarkerSOI    = 0xd8
	jpegMarkerEOI    = 0xd9
	jpegMarkerSOF0   = 0xc0
	jpegMarkerDQT    = 0xdb
	jpegMarkerSOS    = 0xda
	jpegMarkerDRI    = 0xdd
	jpegMarkerDHT    = 0xc4
	// 一张标准直流或交流表的长度包含表号、16 个码长计数和全部符号。
	jpegDCSize = 29
	jpegACSize = 179
	// 低四位分别记录 DC0、DC1、AC0、AC1，第五位区分无 DHT 和空 DHT。
	jpegDHTPresent  = 1 << 4
	jpegDHTComplete = jpegDHTPresent | 0x0f
)

// jpegStandardHuffman 是标准 JPEG 亮度和色度四张表，取自 ffmpeg -huffman default 样片的 DHT 段。
const jpegStandardHuffman = "\x00\x00\x01\x05\x01\x01\x01\x01\x01\x01\x00\x00\x00\x00\x00\x00" +
	"\x00\x00\x01\x02\x03\x04\x05\x06\x07\x08\x09\x0a\x0b\x01\x00\x03" +
	"\x01\x01\x01\x01\x01\x01\x01\x01\x01\x00\x00\x00\x00\x00\x00\x01" +
	"\x02\x03\x04\x05\x06\x07\x08\x09\x0a\x0b\x10\x00\x02\x01\x03\x03" +
	"\x02\x04\x03\x05\x05\x04\x04\x00\x00\x01\x7d\x01\x02\x03\x00\x04" +
	"\x11\x05\x12\x21\x31\x41\x06\x13\x51\x61\x07\x22\x71\x14\x32\x81" +
	"\x91\xa1\x08\x23\x42\xb1\xc1\x15\x52\xd1\xf0\x24\x33\x62\x72\x82" +
	"\x09\x0a\x16\x17\x18\x19\x1a\x25\x26\x27\x28\x29\x2a\x34\x35\x36" +
	"\x37\x38\x39\x3a\x43\x44\x45\x46\x47\x48\x49\x4a\x53\x54\x55\x56" +
	"\x57\x58\x59\x5a\x63\x64\x65\x66\x67\x68\x69\x6a\x73\x74\x75\x76" +
	"\x77\x78\x79\x7a\x83\x84\x85\x86\x87\x88\x89\x8a\x92\x93\x94\x95" +
	"\x96\x97\x98\x99\x9a\xa2\xa3\xa4\xa5\xa6\xa7\xa8\xa9\xaa\xb2\xb3" +
	"\xb4\xb5\xb6\xb7\xb8\xb9\xba\xc2\xc3\xc4\xc5\xc6\xc7\xc8\xc9\xca" +
	"\xd2\xd3\xd4\xd5\xd6\xd7\xd8\xd9\xda\xe1\xe2\xe3\xe4\xe5\xe6\xe7" +
	"\xe8\xe9\xea\xf1\xf2\xf3\xf4\xf5\xf6\xf7\xf8\xf9\xfa\x11\x00\x02" +
	"\x01\x02\x04\x04\x03\x04\x07\x05\x04\x04\x00\x01\x02\x77\x00\x01" +
	"\x02\x03\x11\x04\x05\x21\x31\x06\x12\x41\x51\x07\x61\x71\x13\x22" +
	"\x32\x81\x08\x14\x42\x91\xa1\xb1\xc1\x09\x23\x33\x52\xf0\x15\x62" +
	"\x72\xd1\x0a\x16\x24\x34\xe1\x25\xf1\x17\x18\x19\x1a\x26\x27\x28" +
	"\x29\x2a\x35\x36\x37\x38\x39\x3a\x43\x44\x45\x46\x47\x48\x49\x4a" +
	"\x53\x54\x55\x56\x57\x58\x59\x5a\x63\x64\x65\x66\x67\x68\x69\x6a" +
	"\x73\x74\x75\x76\x77\x78\x79\x7a\x82\x83\x84\x85\x86\x87\x88\x89" +
	"\x8a\x92\x93\x94\x95\x96\x97\x98\x99\x9a\xa2\xa3\xa4\xa5\xa6\xa7" +
	"\xa8\xa9\xaa\xb2\xb3\xb4\xb5\xb6\xb7\xb8\xb9\xba\xc2\xc3\xc4\xc5" +
	"\xc6\xc7\xc8\xc9\xca\xd2\xd3\xd4\xd5\xd6\xd7\xd8\xd9\xda\xe2\xe3" +
	"\xe4\xe5\xe6\xe7\xe8\xe9\xea\xf2\xf3\xf4\xf5\xf6\xf7\xf8\xf9\xfa"

// JPEGEncoder 按 RFC 2435 把 JPEG 扫描数据打成 RTP 包。
type JPEGEncoder struct {
	maker *Maker
}

// NewJPEGEncoder 创建 JPEG RTP 打包器。
func NewJPEGEncoder(m *Maker) *JPEGEncoder { return &JPEGEncoder{maker: m} }

// Input 输入完整 JPEG 图像（SOI 到 EOI），剥离文件头只送扫描段。
func (e *JPEGEncoder) Input(f media.Frame) []*Packet {
	info, scan, ok := jpegSplitFrame(f.Payload())
	if !ok || len(scan) == 0 {
		return nil
	}
	var out []*Packet
	for off := 0; off < len(scan); {
		header := info.header(off)
		size := min(len(scan)-off, e.maker.MaxSize()-len(header))
		if size <= 0 {
			return nil
		}
		payload := append(header, scan[off:off+size]...)
		off += size
		out = append(out, e.maker.Make(media.TrackVideo, payload, off == len(scan), framePTS(f)))
	}
	return out
}

type jpegFrameInfo struct {
	widthBlocks, heightBlocks, typ byte
	restartInterval                uint16
	hasDRI                         bool
	huffman                        byte
	tables                         []byte
}

// header 每个分片都要重复 Restart 头，只有首片带量化表。
func (info jpegFrameInfo) header(off int) []byte {
	h := []byte{0, byte(off >> 16), byte(off >> 8), byte(off), info.typ, 255, info.widthBlocks, info.heightBlocks}
	// 官方只要收到过 DRI，就在每个包写入最后的间隔，包括显式的零。
	if info.hasDRI {
		h[4] |= 0x40
		h = binary.BigEndian.AppendUint16(h, info.restartInterval)
		h = append(h, 0xff, 0xff)
	}
	if off == 0 && len(info.tables) > 0 {
		h = append(h, 0, 0)
		h = binary.BigEndian.AppendUint16(h, uint16(len(info.tables)))
		h = append(h, info.tables...)
	}
	return h
}

// jpegSplitFrame 按 JPEG 段长度扫描一次，避免误把表内字节识别为标记。
func jpegSplitFrame(buf []byte) (jpegFrameInfo, []byte, bool) {
	// 官方对不含采样信息的帧使用类型 1，收到 SOF0 后按实际采样方式填写。
	info := jpegFrameInfo{typ: 1}
	if len(buf) < 4 || buf[0] != 0xff || buf[1] != jpegMarkerSOI {
		return info, nil, false
	}
	for i := 2; i+4 <= len(buf); {
		if buf[i] != 0xff {
			return info, nil, false
		}
		// 段首连续的 FF 只有最后一个属于标记，段内和 SOS 后的字节保持原样。
		if buf[i+1] == 0xff {
			i++
			continue
		}
		size := int(binary.BigEndian.Uint16(buf[i+2:]))
		if size < 2 || size > len(buf)-i-2 {
			return info, nil, false
		}
		marker := buf[i+1]
		data := buf[i+4 : i+2+size]
		i += 2 + size
		if marker == jpegMarkerSOS {
			scan := buf[i:]
			if j := bytes.LastIndex(scan, []byte{0xff, jpegMarkerEOI}); j >= 0 {
				scan = scan[:j]
			}
			// 官方照发零块数，缺失 SOF0 也用零值。DHT 可以省略，一旦出现就必须集齐四表。
			return info, scan, info.huffman == 0 || info.huffman == jpegDHTComplete
		}
		if !info.read(marker, data) {
			return info, nil, false
		}
	}
	return info, nil, false
}

// read 只接收 RFC 2435 可表示的采样格式、量化表和标准霍夫曼表。
func (info *jpegFrameInfo) read(marker byte, data []byte) bool {
	switch marker {
	case jpegMarkerSOF0:
		if len(data) < 15 || data[10] != 17 || data[13] != 17 {
			return false
		}
		info.heightBlocks = byte(binary.BigEndian.Uint16(data[1:]) / 8)
		info.widthBlocks = byte(binary.BigEndian.Uint16(data[3:]) / 8)
		info.typ = 0
		if data[7] == 0x22 {
			info.typ = 1
		}
	case jpegMarkerDRI:
		if len(data) != 2 {
			return false
		}
		info.hasDRI = true
		info.restartInterval = binary.BigEndian.Uint16(data)
	case jpegMarkerDQT:
		if len(data)%65 != 0 {
			return false
		}
		for len(data) > 0 {
			if data[0]>>4 != 0 || len(info.tables) >= 128 {
				return false
			}
			info.tables = append(info.tables, data[1:65]...)
			data = data[65:]
		}
	case jpegMarkerDHT:
		info.readHuffman(data)
	}
	return true
}

// readHuffman 按表号逐张核对标准内容，跨段累计标志。官方遇到非标准表只跳过
// 当前段的剩余部分，后续 DHT 仍可补齐。整段按长度线性扫描。
func (info *jpegFrameInfo) readHuffman(data []byte) {
	info.huffman |= jpegDHTPresent
	for len(data) > 0 {
		var table string
		var bit byte
		switch data[0] {
		case 0x00:
			table, bit = jpegStandardHuffman[:jpegDCSize], 1
		case 0x01:
			table, bit = jpegStandardHuffman[jpegDCSize:2*jpegDCSize], 2
		case 0x10:
			table, bit = jpegStandardHuffman[2*jpegDCSize:2*jpegDCSize+jpegACSize], 4
		case 0x11:
			table, bit = jpegStandardHuffman[2*jpegDCSize+jpegACSize:], 8
		default:
			return
		}
		if !bytes.HasPrefix(data, []byte(table)) {
			return
		}
		info.huffman |= bit
		data = data[len(table):]
	}
}

// JPEGDecoder 把 RFC 2435 RTP 负载还原成 JPEG 文件字节流。
type JPEGDecoder struct {
	frame   []byte
	hdrSize int
	stamp   uint32
	tables  [127][]byte
}

// NewJPEGDecoder 创建 JPEG 解包器。
func NewJPEGDecoder() *JPEGDecoder { return &JPEGDecoder{} }

// Input 输入 RTP 包，marker 到达时返回完整 JPEG 帧。
// 允许超长：处理主头分片偏移、量化表还原与JFIF头合成。
func (d *JPEGDecoder) Input(p *Packet) []media.Frame {
	payload := p.Payload()
	if len(payload) < jpegMainHeaderSize {
		return nil
	}
	off := int(payload[1])<<16 | int(payload[2])<<8 | int(payload[3])
	typ := payload[4]
	q := payload[5]
	wb := payload[6]
	hb := payload[7]
	data := payload[8:]
	var dri uint16
	if typ&0x40 != 0 {
		if len(data) < 4 {
			return nil
		}
		dri = binary.BigEndian.Uint16(data)
		data = data[4:]
		typ &^= 0x40
	}
	if typ > 1 {
		return nil
	}
	if off == 0 {
		tables, body, ok := d.extractTables(q, data)
		if !ok {
			return nil
		}
		hdr := jpegBuildJFIF(int(typ), int(wb)*8, int(hb)*8, tables[:64], tables[64:], dri)
		if len(hdr) == 0 {
			return nil
		}
		d.frame = append(d.frame[:0], hdr...)
		d.hdrSize = len(hdr)
		d.stamp = p.Stamp()
		data = body
	} else if len(d.frame) == 0 {
		return nil
	} else if p.Stamp() != d.stamp {
		d.frame = d.frame[:0]
		return nil
	} else if off != len(d.frame)-d.hdrSize {
		return nil
	}
	if len(d.frame)+len(data)+2 > jpegMaxFrameSize {
		d.frame = d.frame[:0]
		return nil
	}
	d.frame = append(d.frame, data...)
	if !p.Mark() {
		return nil
	}
	d.frame = append(d.frame, 0xff, jpegMarkerEOI)
	f := media.Frame{Codec: media.CodecJPEG, DTS: p.NtpStamp, Data: d.frame}
	d.frame = nil
	return []media.Frame{f}
}

// extractTables 解析标准质量或显式表。编号 128 到 254 可以复用，255 必须每帧携带。
func (d *JPEGDecoder) extractTables(q byte, data []byte) ([]byte, []byte, bool) {
	if q < 128 {
		if q == 0 || q > 99 {
			return nil, nil, false
		}
		tables := jpegDefaultQtables(q)
		return tables[:], data, true
	}
	if len(data) < 4 {
		return nil, nil, false
	}
	size := int(binary.BigEndian.Uint16(data[2:]))
	if size == 0 {
		if q == 255 || len(d.tables[q-128]) == 0 {
			return nil, nil, false
		}
		return d.tables[q-128], data[4:], true
	}
	if (size != 64 && size != 128) || size > len(data)-4 {
		return nil, nil, false
	}
	tables := data[4 : 4+size]
	if q < 255 && len(d.tables[q-128]) == 0 {
		d.tables[q-128] = bytes.Clone(tables)
	}
	return tables, data[4+size:], true
}

// jpegDefaultQtables 计算给定 Q 因子的默认亮度与色度量化表。
func jpegDefaultQtables(q byte) [128]byte {
	var out [128]byte
	factor := int(q)
	if factor < 1 {
		factor = 1
	}
	if factor > 99 {
		factor = 99
	}
	s := 5000 / factor
	if factor >= 50 {
		s = 200 - factor*2
	}
	for i, d := range jpegDefaultQuantizers {
		v := (int(d)*s + 50) / 100
		if v < 1 {
			v = 1
		}
		if v > 255 {
			v = 255
		}
		out[i] = byte(v)
	}
	return out
}

// jpegBuildJFIF 构造标准 JFIF 封装头。
// 允许超长：依次写入SOI、DQT、SOF0、DHT与SOS标头。
func jpegBuildJFIF(colorType, w, h int, luma, chroma []byte, dri uint16) []byte {
	var b []byte
	put16 := func(v uint16) { b = append(b, byte(v>>8), byte(v)) }
	put8 := func(v byte) { b = append(b, v) }
	mark := func(c byte) { b = append(b, 0xff, c) }

	mark(jpegMarkerSOI)
	mark(0xe0)
	put16(16)
	b = append(b, []byte("JFIF\x00")...)
	put16(0x0201)
	put8(0)
	put16(1)
	put16(1)
	put8(0)
	put8(0)

	if dri > 0 {
		mark(jpegMarkerDRI)
		put16(4)
		put16(dri)
	}

	mark(jpegMarkerDQT)
	put16(uint16(3 + len(luma) + len(chroma) + min(1, len(chroma))))
	put8(0)
	b = append(b, luma...)
	var chromaID byte
	if len(chroma) > 0 {
		chromaID = 1
		put8(chromaID)
		b = append(b, chroma...)
	}
	mark(jpegMarkerDHT)
	put16(uint16(2 + len(jpegStandardHuffman)))
	b = append(b, jpegStandardHuffman...)

	mark(jpegMarkerSOF0)
	put16(17)
	put8(8)
	put16(uint16(h))
	put16(uint16(w))
	put8(3)
	cs := byte(1)
	if colorType != 0 {
		cs = 2
	}
	put8(1)
	put8((2 << 4) | cs)
	put8(0)
	put8(2)
	put8(17)
	put8(chromaID)
	put8(3)
	put8(17)
	put8(chromaID)

	mark(jpegMarkerSOS)
	put16(12)
	put8(3)
	put8(1)
	put8(0)
	put8(2)
	put8(17)
	put8(3)
	put8(17)
	put8(0)
	put8(63)
	put8(0)
	return b
}

var jpegDefaultQuantizers = [128]byte{
	16, 11, 12, 14, 12, 10, 16, 14, 13, 14, 18, 17, 16, 19, 24, 40,
	26, 24, 22, 22, 24, 49, 35, 37, 29, 40, 58, 51, 61, 60, 57, 51,
	56, 55, 64, 72, 92, 78, 64, 68, 87, 69, 55, 56, 80, 109, 81, 87,
	95, 98, 103, 104, 103, 62, 77, 113, 121, 112, 100, 120, 92, 101, 103, 99,
	17, 18, 18, 24, 21, 24, 47, 26, 26, 47, 99, 66, 56, 66, 99, 99,
	99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99,
	99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99,
	99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99,
}
