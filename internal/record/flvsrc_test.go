package record

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// FLV 解析用到的固定值。
const (
	flvHeaderLen    = 9
	flvTagHeaderLen = 11
	flvTagAudio     = 8
	flvTagVideo     = 9
	flvSoundAAC     = 10
	flvSoundAlaw    = 7
	flvSoundUlaw    = 8
	flvCodecAVC     = 7
	flvExHeaderBit  = 0x80
	flvPktSeqStart  = 0
	flvPktFrames    = 1
	flvPktFramesX   = 3
	// ffmpegTimeout 是用 ffmpeg 把样片转成 FLV 的最长时间。
	ffmpegTimeout = 60 * time.Second
)

// flvTag 是 FLV 里的一个标签：类型、毫秒时间戳和内容。
type flvTag struct {
	typ  byte
	ts   uint32
	body []byte
}

// flvSource 是从 FLV 文件里还原出的轨道和按到达顺序排列的输入帧，
// 相当于官方版从 RTMP 收到的数据：每个视频 NAL 单独成帧，带 4 字节起始码。
type flvSource struct {
	tracks []media.Track
	// frames 里每一项带上要送进的轨道。
	frames []sourceFrame
}

// sourceFrame 是一个待输入的帧和它所属的轨道。
type sourceFrame struct {
	track media.Track
	frame media.Frame
}

// convertToFLV 用 ffmpeg 把样片复制成 FLV（官方版测试里推流用的也是这个封装），返回 FLV 路径。
func convertToFLV(t *testing.T, src string) string {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("未找到 ffmpeg: " + err.Error())
	}
	ctx, cancel := context.WithTimeout(context.Background(), ffmpegTimeout)
	defer cancel()
	out := filepath.Join(t.TempDir(), "src.flv")
	if b, err := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-i", src, "-c", "copy", "-f", "flv", out).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg 转 FLV 失败: %v\n%s", err, b)
	}
	return out
}

// readFLVTags 读出 FLV 文件里全部标签。
func readFLVTags(path string) ([]flvTag, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(data) < flvHeaderLen+4 || string(data[:3]) != "FLV" {
		return nil, errors.New("不是 FLV 文件")
	}
	var tags []flvTag
	pos := flvHeaderLen + 4
	for pos+flvTagHeaderLen <= len(data) {
		size := int(data[pos+1])<<16 | int(data[pos+2])<<8 | int(data[pos+3])
		ts := uint32(data[pos+4])<<16 | uint32(data[pos+5])<<8 | uint32(data[pos+6]) | uint32(data[pos+7])<<24
		start := pos + flvTagHeaderLen
		if start+size > len(data) {
			return nil, errors.New("FLV 标签被截断")
		}
		tags = append(tags, flvTag{typ: data[pos], ts: ts, body: data[start : start+size]})
		pos = start + size + 4
	}
	return tags, nil
}

// loadFLVSource 把样片转成 FLV 再按官方版 RTMP 拆包的方式还原成轨道和帧。
func loadFLVSource(t *testing.T, src string) *flvSource {
	t.Helper()
	tags, err := readFLVTags(convertToFLV(t, src))
	if err != nil {
		t.Fatal(err)
	}
	s := &flvSource{}
	st := &flvState{src: s}
	for _, tag := range tags {
		var err error
		switch tag.typ {
		case flvTagVideo:
			err = st.video(tag)
		case flvTagAudio:
			err = st.audio(tag)
		}
		if err != nil {
			t.Fatalf("解析 FLV 标签: %v", err)
		}
	}
	return s
}

// flvState 是解析 FLV 时的状态：已建好的视频轨、音频轨。
type flvState struct {
	src     *flvSource
	videoTr media.Track
	audioTr media.Track
	lenSz   int
}

// videoTag 是拆开头部的视频标签：包类型、编码、合成时间偏移和后面的内容。
type videoTag struct {
	pkt     byte
	codec   media.CodecID
	cts     int32
	payload []byte
}

// parseVideoTag 解析视频标签头，支持普通 FLV（H264）和增强 FLV（本测试里只会是 H265）。
func parseVideoTag(b []byte) (videoTag, error) {
	if b[0]&flvExHeaderBit != 0 {
		v := videoTag{pkt: b[0] & 0x0F, codec: media.CodecH265, payload: b[5:]}
		if v.pkt == flvPktFrames {
			v.cts = signed24(b[5:8])
			v.payload = b[8:]
		}
		if v.pkt == flvPktFramesX {
			v.pkt = flvPktFrames
		}
		return v, nil
	}
	if b[0]&0x0F != flvCodecAVC {
		return videoTag{}, fmt.Errorf("不认识的视频编码 %d", b[0]&0x0F)
	}
	// 第 2 个字节：0 序列头，1 帧数据
	return videoTag{pkt: b[1], codec: media.CodecH264, cts: signed24(b[2:5]), payload: b[5:]}, nil
}

// video 处理一个视频标签：序列头建轨，帧数据拆成 NAL。
func (s *flvState) video(tag flvTag) error {
	if len(tag.body) < 5 {
		return nil
	}
	v, err := parseVideoTag(tag.body)
	if err != nil {
		return err
	}
	if v.pkt == flvPktSeqStart {
		return s.videoConfig(v.codec, v.payload)
	}
	if v.pkt != flvPktFrames || s.videoTr == nil {
		return nil
	}
	return s.splitNALs(tag, v)
}

// splitNALs 把一个标签里“长度加内容”的 NAL 逐个拆出来，每个 NAL 前加 4 字节起始码，作为一帧。
func (s *flvState) splitNALs(tag flvTag, v videoTag) error {
	payload := v.payload
	for len(payload) >= s.lenSz {
		n := 0
		for i := range s.lenSz {
			n = n<<8 | int(payload[i])
		}
		if n > len(payload)-s.lenSz {
			return errors.New("NAL 长度越界")
		}
		nal := payload[s.lenSz : s.lenSz+n]
		payload = payload[s.lenSz+n:]
		data := append([]byte{0, 0, 0, 1}, nal...)
		s.src.frames = append(s.src.frames, sourceFrame{s.videoTr, media.Frame{
			Codec: v.codec, DTS: uint64(tag.ts), PTS: uint64(int64(tag.ts) + int64(v.cts)), Data: data, Prefix: 4,
		}})
	}
	return nil
}

// signed24 把 3 字节大端补码整数转成有符号数（FLV 的 composition time）。
func signed24(b []byte) int32 {
	v := int32(b[0])<<16 | int32(b[1])<<8 | int32(b[2])
	if v&0x800000 != 0 {
		v -= 1 << 24
	}
	return v
}

// videoConfig 从 avcC 或 hvcC 取出参数集建视频轨。
func (s *flvState) videoConfig(codec media.CodecID, rec []byte) error {
	if codec == media.CodecH264 {
		if len(rec) < 7 {
			return errors.New("avcC 太短")
		}
		s.lenSz = int(rec[4]&3) + 1
		sps, rest := pickSet(rec[6:], int(rec[5]&0x1f))
		pps, _ := pickSet(rest[1:], int(rest[0])) // 尽力清理：PPS 之后的剩余字节用不到
		tr := media.NewH264Track(sps[0], pps[0], nil)
		s.addVideoTrack(tr, tr.ConfigFrames())
		return nil
	}
	if len(rec) < 23 {
		return errors.New("hvcC 太短")
	}
	s.lenSz = int(rec[21]&3) + 1
	var vps, sps, pps []byte
	p := rec[23:]
	for range int(rec[22]) {
		typ, n := p[0]&0x3F, int(binary.BigEndian.Uint16(p[1:3]))
		sets, rest := pickSet(p[3:], n)
		switch typ {
		case 32:
			vps = sets[0]
		case 33:
			sps = sets[0]
		case 34:
			pps = sets[0]
		}
		p = rest
	}
	tr := media.NewH265Track(vps, sps, pps, nil)
	s.addVideoTrack(tr, tr.ConfigFrames())
	return nil
}

// addVideoTrack 登记视频轨，并把序列头里的参数集作为轨道的第一批帧送入。
// 官方版 RTMP 收到视频序列头时，H264Track::setExtraData、H265Track::setExtraData 把 SPS、PPS（H265 还有 VPS）
// 拆成帧立刻送进下游，所以视频轨比任何音频帧都先到 MediaSink；缺了这一步，音频先到的推流会和官方版的补发顺序不同。
func (s *flvState) addVideoTrack(tr media.Track, config []media.Frame) {
	s.videoTr = tr
	s.src.tracks = append(s.src.tracks, tr)
	for _, f := range config {
		s.src.frames = append(s.src.frames, sourceFrame{tr, f})
	}
}

// pickSet 从 p 里连续取 n 个“2 字节长度 + 内容”的参数集，返回它们和剩下的字节。
func pickSet(p []byte, n int) ([][]byte, []byte) {
	var sets [][]byte
	for range n {
		l := int(binary.BigEndian.Uint16(p))
		sets = append(sets, p[2:2+l])
		p = p[2+l:]
	}
	return sets, p
}

// audio 处理一个音频标签：AAC 序列头建轨，G711 首帧建轨，数据帧原样输入。
func (s *flvState) audio(tag flvTag) error {
	b := tag.body
	if len(b) < 1 {
		return nil
	}
	switch b[0] >> 4 {
	case flvSoundAAC:
		return s.aac(tag, b)
	case flvSoundAlaw, flvSoundUlaw:
		codec := media.CodecG711A
		if b[0]>>4 == flvSoundUlaw {
			codec = media.CodecG711U
		}
		if s.audioTr == nil {
			tr, err := media.NewG711Track(codec, nil)
			if err != nil {
				return err
			}
			s.audioTr = tr
			s.src.tracks = append(s.src.tracks, tr)
		}
		s.src.frames = append(s.src.frames, sourceFrame{s.audioTr, media.Frame{Codec: codec, DTS: uint64(tag.ts), Data: b[1:]}})
	}
	return nil
}

// aac 处理 AAC 标签：类型 0 是 AudioSpecificConfig，类型 1 是原始帧。
func (s *flvState) aac(tag flvTag, b []byte) error {
	if len(b) < 2 {
		return nil
	}
	if b[1] == 0 {
		// ffmpeg 可能重复写序列头甚至写空的，只用第一个有效的建轨
		if s.audioTr != nil || len(b) < 2+2 {
			return nil
		}
		tr, err := media.NewAACTrack(b[2:], nil)
		if err != nil {
			return err
		}
		s.audioTr = tr
		s.src.tracks = append(s.src.tracks, tr)
		return nil
	}
	if s.audioTr == nil {
		return nil
	}
	s.src.frames = append(s.src.frames, sourceFrame{s.audioTr, media.Frame{Codec: media.CodecAAC, DTS: uint64(tag.ts), Data: b[2:]}})
	return nil
}
