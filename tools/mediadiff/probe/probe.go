// Package probe 用 ffprobe 把一个媒体文件读成“轨道 + 逐包信息”，并提供按编码解析包内 NAL 的小工具，
// 供 mediadiff 比较官方版和 Go 版输出的媒体流。
package probe

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os/exec"
	"strconv"
	"strings"
)

const (
	// ffprobeBinary 是要调用的 ffprobe 可执行文件名，走 PATH 查找。
	ffprobeBinary = "ffprobe"
	// msPerSecond 把 ffprobe 输出的秒换算成毫秒。
	msPerSecond = 1000
	// hexDumpGroupSep 是 ffprobe 十六进制转储里“十六进制区”和“ASCII 区”之间的分隔（两个空格）。
	hexDumpGroupSep = "  "
	// notAvailable 是 ffprobe 在个别字段取不到值时写的占位文字。
	notAvailable = "N/A"
)

// Stream 是一条轨道的基本参数。
type Stream struct {
	Index      int
	Type       string // video、audio 等
	Codec      string // h264、hevc、aac 等
	CodecTag   string // MP4 里的样本描述四字符码，如 avc1、hvc1、mp4a、alaw
	Width      int
	Height     int
	FrameRate  float64 // 取 r_frame_rate，取不到为 0
	SampleRate int
	Channels   int
}

// Packet 是一个压缩包（视频一帧或音频一包）。时间都换算成毫秒并四舍五入。
type Packet struct {
	Stream     int
	PTSMs      int64
	DTSMs      int64
	DurationMs int64
	HasPTS     bool
	HasDTS     bool
	Size       int
	Key        bool
	Data       []byte // 只有 Options.ShowData 打开时才有
}

// Media 是一次 ffprobe 的完整结果。
type Media struct {
	Streams    []Stream
	Packets    []Packet
	DurationMs int64
}

// Options 控制 ffprobe 的调用方式。
type Options struct {
	// ShowData 为真时让 ffprobe 输出每个包的字节，用来检查关键帧前有没有 SPS/PPS 等参数集。
	ShowData bool
}

// jsonStream 对应 ffprobe JSON 里的一条轨道。
type jsonStream struct {
	Index      int    `json:"index"`
	CodecName  string `json:"codec_name"`
	CodecTag   string `json:"codec_tag_string"`
	CodecType  string `json:"codec_type"`
	Width      int    `json:"width"`
	Height     int    `json:"height"`
	RFrameRate string `json:"r_frame_rate"`
	SampleRate string `json:"sample_rate"`
	Channels   int    `json:"channels"`
}

// jsonPacket 对应 ffprobe JSON 里的一个包。
type jsonPacket struct {
	StreamIndex  int    `json:"stream_index"`
	PTSTime      string `json:"pts_time"`
	DTSTime      string `json:"dts_time"`
	DurationTime string `json:"duration_time"`
	Size         string `json:"size"`
	Flags        string `json:"flags"`
	Data         string `json:"data"`
}

// jsonRoot 对应 ffprobe JSON 的根。Streams 用指针是为了区分“没有这个键”和“空列表”。
type jsonRoot struct {
	Streams *[]jsonStream `json:"streams"`
	Packets []jsonPacket  `json:"packets"`
	Format  struct {
		Duration string `json:"duration"`
	} `json:"format"`
}

// ffprobeArgs 生成 ffprobe 参数。路径放最后；只有要包数据时才带 -show_data，因为它会让输出体积大很多。
func ffprobeArgs(path string, opt Options) []string {
	args := []string{"-v", "error", "-of", "json", "-show_format", "-show_streams", "-show_packets"}
	if opt.ShowData {
		args = append(args, "-show_data")
	}
	return append(args, path)
}

// Run 对一个文件跑 ffprobe 并解析结果。ffprobe 失败时错误里带上它的标准错误输出。
func Run(ctx context.Context, path string, opt Options) (*Media, error) {
	cmd := exec.CommandContext(ctx, ffprobeBinary, ffprobeArgs(path, opt)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("ffprobe 读取 %s 失败: %w: %s", path, err, strings.TrimSpace(stderr.String()))
	}
	m, err := Parse(out)
	if err != nil {
		return nil, fmt.Errorf("解析 %s 的 ffprobe 输出失败: %w", path, err)
	}
	return m, nil
}

// Parse 把 ffprobe 的 JSON 输出解析成 Media。缺少 streams 键、数字格式不对都算错误，不悄悄当零处理。
func Parse(raw []byte) (*Media, error) {
	var root jsonRoot
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, fmt.Errorf("JSON 不合法: %w", err)
	}
	if root.Streams == nil {
		return nil, errors.New("ffprobe 输出里没有 streams")
	}
	m := &Media{}
	for _, js := range *root.Streams {
		s, err := convertStream(js)
		if err != nil {
			return nil, err
		}
		m.Streams = append(m.Streams, s)
	}
	for i, jp := range root.Packets {
		p, err := convertPacket(jp)
		if err != nil {
			return nil, fmt.Errorf("第 %d 个包: %w", i+1, err)
		}
		m.Packets = append(m.Packets, p)
	}
	if root.Format.Duration != "" {
		d, ok, err := parseMs(root.Format.Duration)
		if err != nil {
			return nil, fmt.Errorf("时长: %w", err)
		}
		if ok {
			m.DurationMs = d
		}
	}
	return m, nil
}

// convertStream 把一条 JSON 轨道转成 Stream。
func convertStream(js jsonStream) (Stream, error) {
	s := Stream{Index: js.Index, Type: js.CodecType, Codec: js.CodecName, CodecTag: js.CodecTag, Width: js.Width, Height: js.Height, Channels: js.Channels}
	if js.SampleRate != "" {
		n, err := strconv.Atoi(js.SampleRate)
		if err != nil {
			return s, fmt.Errorf("轨道 %d 采样率 %q: %w", js.Index, js.SampleRate, err)
		}
		s.SampleRate = n
	}
	fr, err := parseFrameRate(js.RFrameRate)
	if err != nil {
		return s, fmt.Errorf("轨道 %d 帧率: %w", js.Index, err)
	}
	s.FrameRate = fr
	return s, nil
}

// parseFrameRate 解析“分子/分母”形式的帧率；空串和 0/0 都表示没有帧率。
func parseFrameRate(v string) (float64, error) {
	if v == "" {
		return 0, nil
	}
	num, den, ok := strings.Cut(v, "/")
	if !ok {
		return strconv.ParseFloat(v, 64)
	}
	n, err := strconv.ParseFloat(num, 64)
	if err != nil {
		return 0, err
	}
	d, err := strconv.ParseFloat(den, 64)
	if err != nil {
		return 0, err
	}
	if d == 0 {
		return 0, nil
	}
	return n / d, nil
}

// convertPacket 把一个 JSON 包转成 Packet。
func convertPacket(jp jsonPacket) (Packet, error) {
	p := Packet{Stream: jp.StreamIndex, Key: strings.Contains(jp.Flags, "K")}
	var err error
	if p.PTSMs, p.HasPTS, err = parseMs(jp.PTSTime); err != nil {
		return p, fmt.Errorf("pts_time: %w", err)
	}
	if p.DTSMs, p.HasDTS, err = parseMs(jp.DTSTime); err != nil {
		return p, fmt.Errorf("dts_time: %w", err)
	}
	if p.DurationMs, _, err = parseMs(jp.DurationTime); err != nil {
		return p, fmt.Errorf("duration_time: %w", err)
	}
	if jp.Size != "" {
		if p.Size, err = strconv.Atoi(jp.Size); err != nil {
			return p, fmt.Errorf("size %q: %w", jp.Size, err)
		}
	}
	if jp.Data != "" {
		if p.Data, err = ParseHexDump(jp.Data); err != nil {
			return p, fmt.Errorf("data: %w", err)
		}
	}
	return p, nil
}

// parseMs 把“秒”的文字换算成毫秒并四舍五入；空串和 N/A 表示没有这个值（第二个返回值为 false）。
func parseMs(v string) (int64, bool, error) {
	if v == "" || v == notAvailable {
		return 0, false, nil
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return 0, false, err
	}
	return int64(math.Round(f * msPerSecond)), true, nil
}

// PacketsOf 返回某条轨道的全部包，保持原顺序。
func (m *Media) PacketsOf(stream int) []Packet {
	var out []Packet
	for _, p := range m.Packets {
		if p.Stream == stream {
			out = append(out, p)
		}
	}
	return out
}

// ParseHexDump 还原 ffprobe -show_data 的十六进制转储：每行“偏移: 十六进制组 两个空格 ASCII”。
// 只读十六进制区，ASCII 区即使看起来像十六进制也不会被误读。
func ParseHexDump(dump string) ([]byte, error) {
	var out []byte
	for line := range strings.SplitSeq(dump, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		_, rest, ok := strings.Cut(line, ": ")
		if !ok {
			return nil, fmt.Errorf("转储行格式不对: %q", line)
		}
		hexPart, _, _ := strings.Cut(rest, hexDumpGroupSep)
		b, err := hex.DecodeString(strings.ReplaceAll(hexPart, " ", ""))
		if err != nil {
			return nil, fmt.Errorf("转储行 %q: %w", line, err)
		}
		out = append(out, b...)
	}
	return out, nil
}
