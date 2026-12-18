package rtsp

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
	"github.com/gowvp/go-zlmediakit/internal/media"
)

// TestScanInt 检查 %d 的边界：符号、前导空白、溢出时按 glibc 先截 long 再转 int 的结果。
func TestScanInt(t *testing.T) {
	tests := []struct {
		in   string
		want int
		ok   bool
	}{
		{"42", 42, true},
		{"  -7x", -7, true},
		{"+5", 5, true},
		{"abc", 0, false},
		{"", 0, false},
		{"-", 0, false},
		{"4294967297", 1, true},
		{"99999999999", 1215752191, true},
		{"99999999999999999999", -1, true},
		{"-99999999999999999999", 0, true},
	}
	for _, tc := range tests {
		got, ok := newScanner(tc.in).scanInt()
		if got != tc.want || ok != tc.ok {
			t.Errorf("scanInt(%q) = %d,%v 期望 %d,%v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

// TestScanUntil 检查 %N[^x]：最多读 N 个、遇到停止字符就停、一个都没读到算失败。
func TestScanUntil(t *testing.T) {
	if s, ok := newScanner("abc/def").scanUntil(15, "/"); s != "abc" || !ok {
		t.Fatalf("got %q %v", s, ok)
	}
	if s, ok := newScanner("abcdef").scanUntil(3, "/"); s != "abc" || !ok {
		t.Fatalf("got %q %v", s, ok)
	}
	if _, ok := newScanner("/abc").scanUntil(15, "/"); ok {
		t.Fatal("开头就是停止字符应当失败")
	}
	if got := cstr("ab\x00cd"); got != "ab" {
		t.Fatalf("cstr = %q", got)
	}
}

// TestDecodeBase64 检查官方宽松解码：不要求补位、遇到 "=" 停止、出现字母表外字符整体失败。
func TestDecodeBase64(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"aGVsbG8=", "hello"},
		{"aGVsbG8", "hello"},
		{"aGVs=bG8", "hel"},
		{"", ""},
		{"a", ""},
		{"aGV$bG8=", ""},
		{"aGVs bG8=", ""},
		{"aGVs\nbG8=", ""},
		{"aGVs-G8=", ""},
	}
	for _, tc := range tests {
		if got := string(decodeBase64(tc.in)); got != tc.want {
			t.Errorf("decodeBase64(%q) = %q 期望 %q", tc.in, got, tc.want)
		}
	}
}

// TestAACConfigFromFmtp 检查 config= 的取法：补位、截断、空值回退、非法字符沿用上一字节。
func TestAACConfigFromFmtp(t *testing.T) {
	tests := []struct {
		in   string
		want []byte
	}{
		{"mode=AAC-hbr;config=1210", []byte{0x12, 0x10}},
		{"config=1210;sizelength=13", []byte{0x12, 0x10}},
		{"config=121", []byte{0x01, 0x21}},
		{"config=1210FFFF", []byte{0x12, 0x10}},
		{"config=;x", []byte{0, 0}},
		{"config=12ZZ", []byte{0x12, 0x12}},
		{"x=1", nil},
		{"config=", nil},
	}
	for _, tc := range tests {
		got := aacConfigFromFmtp(tc.in)
		if !bytes.Equal(got, tc.want) {
			t.Errorf("aacConfigFromFmtp(%q) = %x 期望 %x", tc.in, got, tc.want)
		}
	}
}

// TestStripStartCode 检查 3 字节和 4 字节起始码都被去掉，其余原样返回。
func TestStripStartCode(t *testing.T) {
	if got := stripStartCode([]byte{0, 0, 0, 1, 9}); !bytes.Equal(got, []byte{9}) {
		t.Fatalf("4 字节: %x", got)
	}
	if got := stripStartCode([]byte{0, 0, 1, 9}); !bytes.Equal(got, []byte{9}) {
		t.Fatalf("3 字节: %x", got)
	}
	if got := stripStartCode([]byte{1, 2, 3}); !bytes.Equal(got, []byte{1, 2, 3}) {
		t.Fatalf("无起始码: %x", got)
	}
}

// TestParseSDP_structure 检查段拆分规则：只取第一个音频、第一个视频；m= 行的五字段写法；
// rtpmap 三字段写法改写负载类型；属性键区分大小写。
func TestParseSDP_structure(t *testing.T) {
	text := "v=0\r\na=recvonly\r\nm=audio 0/2 RTP/AVP 97\r\na=rtpmap:97 PCMU/8000\r\n" +
		"m=video 0 RTP/AVP 96\r\na=rtpmap:96 H264/90000\r\na=control:v\r\na=control:w\r\n" +
		"m=video 0 RTP/AVP 98\r\nm=text 0 RTP/AVP 99\r\n"
	s := ParseSDP(text)
	got := s.AvailableTracks()
	if len(got) != 2 || got[0].Type != media.TrackAudio || got[1].Type != media.TrackVideo {
		t.Fatalf("可用段 = %+v", got)
	}
	if got[0].PT != 97 || got[0].Codec != "PCMU" || got[0].SampleRate != 8000 {
		t.Fatalf("音频段 = %+v", got[0])
	}
	if got[1].Control != "v" {
		t.Fatalf("control 应取第一条: %q", got[1].Control)
	}
	if !s.Available() || ParseSDP("v=0\r\n").Available() {
		t.Fatal("Available 判断错误")
	}
}

// TestTrackInfo_typeMismatch 检查视频段里写音频编码时没有轨道，AAC 非法配置返回错误。
func TestTrackInfo_typeMismatch(t *testing.T) {
	s := ParseSDP("m=video 0 RTP/AVP 96\r\na=rtpmap:96 PCMA/8000\r\n")
	if _, ok, err := s.AvailableTracks()[0].TrackInfo(); ok || err != nil {
		t.Fatalf("类型不符应当无轨道: ok=%v err=%v", ok, err)
	}
	s = ParseSDP("m=audio 0 RTP/AVP 97\r\na=rtpmap:97 MPEG4-GENERIC/44100/2\r\na=fmtp:97 config=121\r\n")
	if _, _, err := s.AvailableTracks()[0].TrackInfo(); err == nil {
		t.Fatal("配置非法应当报错")
	}
}

// TestParseRequestHead_errors 检查请求头的各种畸形写法都报 ErrBadRequest。
func TestParseRequestHead_errors(t *testing.T) {
	bad := []string{
		"", "OPTIONS\r\n\r\n", " OPTIONS u RTSP/1.0\r\n\r\n", "OPTIONS u\r\n\r\n",
		"OPTIONS u RTSP/1.0\r\nCSeq 1\r\n\r\n", "OPTIONS u RTSP/1.0\r\n: v\r\n\r\n",
		"OPTIONS u RTSP/1.0\nCSeq: 1\n\n", "OPTIONS u RTSP/1.0\r\nCSeq: 1",
	}
	for _, in := range bad {
		if _, err := parseRequestHead([]byte(in)); !errors.Is(err, ErrBadRequest) {
			t.Errorf("parseRequestHead(%q) err = %v", in, err)
		}
	}
	req, err := parseRequestHead([]byte("DESCRIBE rtsp://h/a?x=1 RTSP/1.0\r\ncseq:  3 \r\nAccept:application/sdp\r\n\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	if req.Method != "DESCRIBE" || req.URL != "rtsp://h/a" || req.Query != "x=1" || req.Proto != "RTSP/1.0" ||
		req.CSeq() != 3 || req.Header("ACCEPT") != "application/sdp" || req.Header("none") != "" {
		t.Fatalf("解析结果 = %+v", req)
	}
}

// TestSplitter_chunkingInvariant 检查同一份数据整块输入和逐字节输入切出的包相同（缓存溢出和变长正文这两类
// 依赖输入分块的用例除外）。
func TestSplitter_chunkingInvariant(t *testing.T) {
	cases, err := rtspwire.LoadFramingCases(framingCaseDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		if strings.Contains(c.Name, "unterminated") || strings.Contains(c.Name, "negative") || strings.Contains(c.Name, "max_len") {
			continue
		}
		t.Run(c.Name, func(t *testing.T) {
			var all []byte
			for i := range c.Chunks {
				all = append(all, c.Bytes(i)...)
			}
			whole := collect(c.Setup, [][]byte{all})
			bytewise := make([][]byte, len(all))
			for i := range all {
				bytewise[i] = all[i : i+1]
			}
			if got := collect(c.Setup, bytewise); !reflect.DeepEqual(got, whole) {
				t.Fatalf("逐字节输入与整块输入结果不同\n整块: %v\n逐字节: %v", whole, got)
			}
		})
	}
}

// collect 依次输入各块，返回切出的包的摘要和最终是否出错。
func collect(interleave bool, chunks [][]byte) []string {
	sp := &Splitter{}
	sp.EnableInterleaved(interleave)
	var out []string
	for _, ch := range chunks {
		pkts, err := sp.Feed(ch)
		for _, p := range pkts {
			if p.Kind == PacketInterleaved {
				out = append(out, "frame:"+string(p.Frame))
			} else {
				out = append(out, "req:"+p.Request.Method+"|"+p.Request.URL+"|"+string(p.Request.Body)+"|"+p.Request.Header("CSeq"))
			}
		}
		if err != nil {
			return append(out, "err:"+err.Error())
		}
	}
	return out
}

// TestSplitter_cacheOverflow 检查定长正文等待时缓存超过 4MB，下一次输入就报错并清空状态。
func TestSplitter_cacheOverflow(t *testing.T) {
	sp := &Splitter{}
	head := "OPTIONS u RTSP/1.0\r\nCSeq: 1\r\nContent-Length: 9000000\r\n\r\n"
	if _, err := sp.Feed(append([]byte(head), make([]byte, maxCacheSize+1)...)); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.Feed([]byte("x")); !errors.Is(err, ErrCacheOverflow) {
		t.Fatalf("err = %v", err)
	}
	pkts, err := sp.Feed([]byte("OPTIONS u RTSP/1.0\r\nCSeq: 2\r\n\r\n"))
	if err != nil || len(pkts) != 1 {
		t.Fatalf("溢出后应当恢复: %v %d", err, len(pkts))
	}
}

// TestSplitter_dollarInOverflow 检查缓存很大且没有结尾时，从 "$" 之前切出一段垃圾头：
// 握手阶段解析失败断开，交织帧已启用时只丢弃这一段。
func TestSplitter_dollarInOverflow(t *testing.T) {
	junk := bytes.Repeat([]byte("A"), maxUnframedSize+10)
	data := append(append(junk, "$\x01\x00\x02ab"...), "OPTIONS u RTSP/1.0\r\nCSeq: 5\r\n\r\n"...)
	if _, err := (&Splitter{}).Feed(data); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("握手阶段应当断开: %v", err)
	}
	sp := &Splitter{}
	sp.EnableInterleaved(true)
	pkts, err := sp.Feed(data)
	if err != nil || len(pkts) != 2 || pkts[0].Kind != PacketInterleaved || pkts[1].Request.CSeq() != 5 {
		t.Fatalf("启用交织帧后应当丢垃圾保留后面的包: %v %+v", err, pkts)
	}
}
