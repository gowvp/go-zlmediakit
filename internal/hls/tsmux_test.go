package hls

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// pesUnit 是从 TS 里还原出来的一个 PES：流的 PID、时间戳（90kHz）、是否带数据对齐标志，以及 PES 的负载。
type pesUnit struct {
	pid      uint16
	pts, dts int64
	idr      bool
	payload  []byte
}

// mustAddStream 往封装器里加一条流并返回流序号；编码不被 TS 支持时让测试失败。
func mustAddStream(t *testing.T, m *tsMuxer, c media.CodecID) int {
	t.Helper()
	idx, ok := m.addStream(c)
	if !ok {
		t.Fatalf("addStream(%v) 被拒绝", c)
	}
	return idx
}

// readTS 读测试夹具，必须是整数个 TS 包。
func readTS(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	if len(data)%tsPacketSize != 0 {
		t.Fatalf("%s 长度 %d 不是 188 的整数倍", name, len(data))
	}
	return data
}

// parseTS 把 TS 数据按 PID 还原成 PES 列表（只处理视频和音频的 PES，跳过 SDT、PAT、PMT）。
func parseTS(t *testing.T, data []byte) []pesUnit {
	t.Helper()
	var out []pesUnit
	open := map[uint16]int{}
	for off := 0; off < len(data); off += tsPacketSize {
		p := data[off : off+tsPacketSize]
		pid := uint16(p[1]&0x1F)<<8 | uint16(p[2])
		if pid == pidPAT || pid == pidSDT || pid == firstPID {
			continue
		}
		pos := 4
		if p[3]&0x20 != 0 {
			pos = 5 + int(p[4])
		}
		body := p[pos:]
		if p[1]&tsUnitStart != 0 {
			u := pesUnit{pid: pid, idr: body[6]&0x04 != 0}
			hdr := int(body[8])
			u.pts = readTimestamp(body[9:])
			u.dts = u.pts
			if body[7]&0x40 != 0 {
				u.dts = readTimestamp(body[14:])
			}
			u.payload = append(u.payload, body[9+hdr:]...)
			out = append(out, u)
			open[pid] = len(out) - 1
			continue
		}
		i, ok := open[pid]
		if !ok {
			t.Fatalf("PID 0x%x 的续包没有起始包", pid)
		}
		out[i].payload = append(out[i].payload, body...)
	}
	return out
}

// readTimestamp 读 5 字节的 PTS/DTS 字段。
func readTimestamp(b []byte) int64 {
	return int64(b[0]>>1&7)<<30 | int64(b[1])<<22 | int64(b[2]>>1)<<15 | int64(b[3])<<7 | int64(b[4]>>1)
}

// TestMPEGCRC32 PAT 表的 CRC 要和官方版实际输出的 PAT 一致。
func TestMPEGCRC32(t *testing.T) {
	sec := []byte{0x00, 0xB0, 0x0D, 0x00, 0x01, 0xC1, 0x00, 0x00, 0x00, 0x01, 0xE1, 0x00}
	got := putCRC(sec)
	want := []byte{0xE8, 0xF9, 0x5E, 0x7D}
	if !bytes.Equal(got[len(sec):], want) {
		t.Fatalf("CRC = %x，期望 %x", got[len(sec):], want)
	}
}

// TestTSMuxMatchesOracle 用官方版切出的两个连续切片做对照：把里面的 PES 还原后按同样的时间戳重新封装，
// 输出的字节要和官方版逐字节一致（含 SDT、PAT、PMT、PCR、填充和连续计数器）。
// 夹具来源：对照台里官方版收 GB28181 PS 流（H264，15fps，GOP 15）后保存的 hls 切片 0 和 1。
func TestTSMuxMatchesOracle(t *testing.T) {
	want := append(readTS(t, "oracle_h264_seg0.ts"), readTS(t, "oracle_h264_seg1.ts")...)
	m := newTSMuxer()
	idx, ok := m.addStream(media.CodecH264)
	if !ok {
		t.Fatal("H264 应该可以加入")
	}
	var got []byte
	for _, u := range parseTS(t, want) {
		got = append(got, m.write(idx, u.idr, u.pts, u.dts, u.payload)...)
	}
	if bytes.Equal(got, want) {
		return
	}
	n := min(len(got), len(want))
	for i := 0; i < n; i++ {
		if got[i] != want[i] {
			pkt := i / tsPacketSize
			t.Fatalf("第 %d 个包（偏移 %d）开始不一致：\n got  %x\n want %x", pkt, i, got[pkt*tsPacketSize:pkt*tsPacketSize+48], want[pkt*tsPacketSize:pkt*tsPacketSize+48])
		}
	}
	t.Fatalf("长度不同：got %d，want %d", len(got), len(want))
}

// TestTSMuxUnsupported 不支持的编码和超过 4 条流都要被拒绝。
func TestTSMuxUnsupported(t *testing.T) {
	m := newTSMuxer()
	for _, c := range []media.CodecID{media.CodecL16, media.CodecTS, media.CodecPS, media.CodecADPCM, media.CodecG728, media.CodecInvalid} {
		if _, ok := m.addStream(c); ok {
			t.Errorf("编码 %v 不该被 TS 接受", c)
		}
	}
	for i := range maxStreams {
		if _, ok := m.addStream(media.CodecG711A); !ok {
			t.Fatalf("第 %d 条流应该能加入", i+1)
		}
	}
	if _, ok := m.addStream(media.CodecAAC); ok {
		t.Error("第 5 条流不该被接受")
	}
}

// TestTSMuxInsertsAUD 视频帧没有访问单元分隔符时，封装器在 PES 负载前补一个；已经有的不重复补。
func TestTSMuxInsertsAUD(t *testing.T) {
	cases := []struct {
		name  string
		codec media.CodecID
		frame []byte
		want  []byte
	}{
		{"h264 缺失", media.CodecH264, []byte{0, 0, 0, 1, 0x65, 0x88, 0x84}, []byte{0, 0, 0, 1, 0x09, 0xF0}},
		{"h264 已有", media.CodecH264, []byte{0, 0, 0, 1, 0x09, 0x10, 0, 0, 0, 1, 0x65, 0x88}, []byte{0, 0, 0, 1, 0x09, 0x10}},
		{"h265 缺失", media.CodecH265, []byte{0, 0, 0, 1, 0x26, 0x01, 0xAF}, []byte{0, 0, 0, 1, 0x46, 0x01, 0x50}},
		{"h265 已有", media.CodecH265, []byte{0, 0, 0, 1, 0x46, 0x01, 0x10, 0, 0, 0, 1, 0x26, 0x01}, []byte{0, 0, 0, 1, 0x46, 0x01, 0x10}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := newTSMuxer()
			idx := mustAddStream(t, m, c.codec)
			units := parseTS(t, m.write(idx, true, 9000, 9000, c.frame))
			if len(units) != 1 || !bytes.HasPrefix(units[0].payload, c.want) {
				t.Fatalf("PES 负载开头 = %x，期望以 %x 开头", units[0].payload[:min(8, len(units[0].payload))], c.want)
			}
		})
	}
}

// TestTSMuxLongFrame 一帧超过 65535 字节时，PES 长度写 0（不限长），数据完整。
func TestTSMuxLongFrame(t *testing.T) {
	m := newTSMuxer()
	idx := mustAddStream(t, m, media.CodecH264)
	frame := append([]byte{0, 0, 0, 1, 0x09, 0xF0, 0, 0, 0, 1, 0x65}, bytes.Repeat([]byte{0x11}, 70000)...)
	out := m.write(idx, true, 9000, 9000, frame)
	units := parseTS(t, out)
	if len(units) != 1 || !bytes.Equal(units[0].payload, frame) {
		t.Fatalf("长帧还原失败：负载 %d 字节，期望 %d", len(units[0].payload), len(frame))
	}
	first := out[tsPacketSize*3:] // SDT、PAT、PMT 之后是这一帧的第一个包
	pos := 5 + int(first[4])
	if first[pos+4] != 0 || first[pos+5] != 0 {
		t.Fatalf("PES 长度 = %x %x，期望 0 0", first[pos+4], first[pos+5])
	}
}

// TestTSMuxDtsAndPts 解码时间戳和显示时间戳不同时，PES 头里两个都要写，并且 PCR 取解码时间戳。
func TestTSMuxDtsAndPts(t *testing.T) {
	m := newTSMuxer()
	idx := mustAddStream(t, m, media.CodecH264)
	out := m.write(idx, false, 18000, 9000, []byte{0, 0, 0, 1, 0x41, 0x9A})
	u := parseTS(t, out)[0]
	if u.pts != 18000 || u.dts != 9000 {
		t.Fatalf("pts=%d dts=%d，期望 18000 和 9000", u.pts, u.dts)
	}
}

// TestTSMuxPCRPidSwitch 先来音频再来视频：PCR 所在的 PID 改成视频，并且马上重发 PAT/PMT。
func TestTSMuxPCRPidSwitch(t *testing.T) {
	m := newTSMuxer()
	a := mustAddStream(t, m, media.CodecAAC)
	v := mustAddStream(t, m, media.CodecH264)
	m.write(a, false, 1800, 1800, []byte{0xFF, 0xF1, 0x50, 0x80, 0x01, 0x1F, 0xFC, 0x00})
	if m.pcrPID != m.streams[a].pid {
		t.Fatalf("第一帧是音频，PCR 应该在音频 PID 上，实际 0x%x", m.pcrPID)
	}
	out := m.write(v, true, 3600, 3600, []byte{0, 0, 0, 1, 0x65, 0x88})
	if m.pcrPID != m.streams[v].pid {
		t.Fatalf("视频到来后 PCR 应该换到视频 PID，实际 0x%x", m.pcrPID)
	}
	if out[1]&0x1F != 0 || out[2] != pidPAT {
		t.Fatalf("视频关键帧前应该先重发 PAT：% x", out[:4])
	}
}

// TestTSMuxAudioOnlyCadence 纯音频时每 400 毫秒重发一次 PAT/PMT，其余帧只有 PES 包。
func TestTSMuxAudioOnlyCadence(t *testing.T) {
	m := newTSMuxer()
	a := mustAddStream(t, m, media.CodecG711A)
	var tables []int64
	for i := range int64(100) {
		dts := (i + 1) * 20 * 90 // 每 20 毫秒一帧
		out := m.write(a, false, dts, dts, bytes.Repeat([]byte{0x55}, 160))
		if out[2] == pidSDT || out[2] == pidPAT {
			tables = append(tables, dts/90)
		}
	}
	// 第一帧一定写；之后每过 400 毫秒（含）写一次。
	want := []int64{20, 420, 820, 1220, 1620}
	if len(tables) < len(want) {
		t.Fatalf("PAT 写入时刻 %v，期望至少 %v", tables, want)
	}
	for i, w := range want {
		if tables[i] != w {
			t.Fatalf("PAT 写入时刻 %v，期望前几项是 %v", tables, want)
		}
	}
}

// TestTSMuxSDTRewrittenWhileTimeIsZero 第一帧时间为 0 时 SDT 的“已写”标记还是 0，
// 所以下一次写 PAT 时会再写一次 SDT，直到有非零时间为止（官方封装库的行为）。
func TestTSMuxSDTRewrittenWhileTimeIsZero(t *testing.T) {
	m := newTSMuxer()
	v := mustAddStream(t, m, media.CodecH264)
	first := m.write(v, true, 0, 0, []byte{0, 0, 0, 1, 0x09, 0xF0, 0, 0, 0, 1, 0x65, 0x88})
	if first[2] != pidSDT {
		t.Fatal("第一帧前应该有 SDT")
	}
	second := m.write(v, true, 3600, 3600, []byte{0, 0, 0, 1, 0x09, 0xF0, 0, 0, 0, 1, 0x65, 0x88})
	if second[2] != pidSDT {
		t.Fatal("第一帧时间为 0 时，第二次写 PAT 前应该再写一次 SDT")
	}
	third := m.write(v, true, 7200, 7200, []byte{0, 0, 0, 1, 0x09, 0xF0, 0, 0, 0, 1, 0x65, 0x88})
	if third[2] != pidPAT {
		t.Fatal("SDT 已经记过非零时间，之后不再写")
	}
}

// TestTSMuxOpusPMT Opus 在 PMT 里按私有数据加描述符的方式声明。
func TestTSMuxOpusPMT(t *testing.T) {
	m := newTSMuxer()
	if _, ok := m.addStream(media.CodecOpus); !ok {
		t.Fatal("Opus 应该可以加入")
	}
	m.pcrPID = m.streams[0].pid
	sec := m.pmtSection()
	want := []byte{0x06, 0xE1, 0x01, 0xF0, 10, 0x05, 4, 'O', 'p', 'u', 's', 0x7F, 2, opusTag, opusDefaultChannels}
	if !bytes.Contains(sec, want) {
		t.Fatalf("PMT = %x，没有找到 Opus 流条目 %x", sec, want)
	}
}
