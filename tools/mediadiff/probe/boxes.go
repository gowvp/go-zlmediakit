package probe

import (
	"context"
	"encoding/hex"
	"fmt"
	"os"
	"strings"

	mp4 "github.com/abema/go-mp4"
)

// vvcConfigBox 是 go-mp4 还没登记的 H266 vvcC 配置盒子，只需要读出它的原始载荷用来摘要。
type vvcConfigBox struct {
	mp4.Box
	Data []byte `mp4:"0,size=8"`
}

// GetType 返回 vvcC 盒子类型，供 go-mp4 的盒子注册表识别。
func (*vvcConfigBox) GetType() mp4.BoxType { return mp4.StrToBoxType("vvcC") }

// init 登记 go-mp4 不认识的 H266 样本描述和配置盒子，让盒子遍历能展开 vvc1 并读到 vvcC。
func init() {
	mp4.AddAnyTypeBoxDef(&mp4.VisualSampleEntry{}, mp4.StrToBoxType("vvc1"))
	mp4.AddBoxDef(&vvcConfigBox{})
}

// containerBoxes 是列盒子结构时需要展开子盒子的容器盒子类型。
// 叶子盒子（mdat、stts 等）不展开，避免读它们的巨大载荷；alaw、ulaw 这类库里没有登记的样本描述也当叶子。
var containerBoxes = map[string]bool{
	"moov": true, "trak": true, "edts": true, "mdia": true, "minf": true, "dinf": true,
	"stbl": true, "stsd": true, "udta": true, "mvex": true, "moof": true, "traf": true, "mfra": true,
	"avc1": true, "hvc1": true, "hev1": true, "vp08": true, "vp09": true, "av01": true,
	"vvc1": true, "mp4v": true, "mp4a": true, "Opus": true,
}

// Box 是文件里的一个盒子：Path 是从顶层开始、用斜杠连接的类型路径（如 moov/trak/mdia），Size 是盒子总字节数。
type Box struct {
	Path string
	Size uint64
}

// FileType 是 ftyp 盒子的内容。
type FileType struct {
	Major      string
	Minor      uint32
	Compatible []string
}

// ReadBoxes 按文件顺序列出 MP4 文件里的盒子（容器盒子展开，叶子盒子只记路径和大小）。
// 用来比较两份 MP4 的盒子排列（比如 moov 在 mdat 前还是后）。
func ReadBoxes(path string) ([]Box, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close() // 尽力清理：只读文件
	var out []Box
	_, err = mp4.ReadBoxStructure(f, func(h *mp4.ReadHandle) (any, error) {
		names := make([]string, 0, len(h.Path))
		for _, t := range h.Path {
			names = append(names, t.String())
		}
		out = append(out, Box{Path: strings.Join(names, "/"), Size: h.BoxInfo.Size})
		if containerBoxes[h.BoxInfo.Type.String()] {
			return h.Expand()
		}
		return nil, nil
	})
	if err != nil {
		return nil, fmt.Errorf("读取 %s 的盒子结构: %w", path, err)
	}
	if len(out) == 0 || (out[0].Path != "ftyp" && out[0].Path != "styp") {
		return nil, fmt.Errorf("%s 不是 MP4 文件：第一个盒子不是 ftyp 或 styp", path)
	}
	return out, nil
}

// ReadFileType 读出 MP4 文件开头的 ftyp 盒子。
func ReadFileType(path string) (FileType, error) {
	f, err := os.Open(path)
	if err != nil {
		return FileType{}, err
	}
	defer f.Close() // 尽力清理：只读文件
	boxes, err := mp4.ExtractBoxWithPayload(f, nil, mp4.BoxPath{mp4.BoxTypeFtyp()})
	if err != nil {
		return FileType{}, fmt.Errorf("读取 %s 的 ftyp: %w", path, err)
	}
	if len(boxes) != 1 {
		return FileType{}, fmt.Errorf("%s 里 ftyp 盒子有 %d 个，应当恰好 1 个", path, len(boxes))
	}
	ftyp, ok := boxes[0].Payload.(*mp4.Ftyp)
	if !ok {
		return FileType{}, fmt.Errorf("%s 的 ftyp 载荷类型不对", path)
	}
	ft := FileType{Major: string(ftyp.MajorBrand[:]), Minor: ftyp.MinorVersion}
	for _, b := range ftyp.CompatibleBrands {
		ft.Compatible = append(ft.Compatible, string(b.CompatibleBrand[:]))
	}
	return ft, nil
}

// maxConfigBoxBytes 是读取单个配置盒子内容的上限，防止损坏的文件让摘要工具读出巨大的块。
const maxConfigBoxBytes = 1 << 20

// configBoxTypes 是内容要原样摘要的配置盒子类型：H.264、H.265 的解码器配置，AAC 等的 esds，
// VP8、VP9 的 vpcC，AV1 的 av1C，H266 的 vvcC。
var configBoxTypes = map[string]bool{"avcC": true, "hvcC": true, "esds": true, "vpcC": true, "av1C": true, "vvcC": true}

// ConfigBox 是文件里一个配置盒子的内容：Path 是盒子路径，Hex 是盒子载荷（不含盒子头）的十六进制。
type ConfigBox struct {
	Path string `json:"path"`
	Hex  string `json:"hex"`
}

// ReadConfigBoxes 按文件顺序读出所有 avcC、hvcC、vpcC、av1C、vvcC、esds 盒子的载荷。
// 解码器配置里的字节（档次扩展字段、AAC 配置长度）ffprobe 看不出区别，要靠它逐字节比较；
// 纯 G711 这类没有配置盒子的文件返回空列表。
func ReadConfigBoxes(path string) ([]ConfigBox, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close() // 尽力清理：只读文件
	var out []ConfigBox
	_, err = mp4.ReadBoxStructure(f, func(h *mp4.ReadHandle) (any, error) {
		if containerBoxes[h.BoxInfo.Type.String()] {
			return h.Expand()
		}
		if !configBoxTypes[h.BoxInfo.Type.String()] {
			return nil, nil
		}
		cfg, err := readConfigBox(f, h)
		if err != nil {
			return nil, err
		}
		out = append(out, cfg)
		return nil, nil
	})
	if err != nil {
		return nil, fmt.Errorf("读取 %s 的配置盒子: %w", path, err)
	}
	return out, nil
}

// readConfigBox 读出当前盒子的载荷，超过上限时报错。
func readConfigBox(f *os.File, h *mp4.ReadHandle) (ConfigBox, error) {
	size := h.BoxInfo.Size - h.BoxInfo.HeaderSize
	if size > maxConfigBoxBytes {
		return ConfigBox{}, fmt.Errorf("配置盒子过大: %d 字节", size)
	}
	buf := make([]byte, size)
	if _, err := f.ReadAt(buf, int64(h.BoxInfo.Offset+h.BoxInfo.HeaderSize)); err != nil {
		return ConfigBox{}, err
	}
	names := make([]string, 0, len(h.Path))
	for _, t := range h.Path {
		names = append(names, t.String())
	}
	return ConfigBox{Path: strings.Join(names, "/"), Hex: hex.EncodeToString(buf)}, nil
}

// FileSummary 是一份 MP4 文件的对外可见特征：文件类型、盒子排列、配置盒子内容、轨道、逐包信息、总时长。
// 官方版录出的文件存成金样，Go 版写出的文件用同样方式摘要后和它比较。
type FileSummary struct {
	FileType   FileType    `json:"file_type"`
	Boxes      []string    `json:"boxes"`
	Configs    []ConfigBox `json:"configs"`
	Streams    []Stream    `json:"streams"`
	Packets    []Packet    `json:"packets"`
	DurationMs int64       `json:"duration_ms"`
}

// Summarize 读出文件的 FileSummary：盒子路径按文件顺序，逐包信息不带数据。
func Summarize(ctx context.Context, path string) (*FileSummary, error) {
	ft, err := ReadFileType(path)
	if err != nil {
		return nil, err
	}
	boxes, err := ReadBoxes(path)
	if err != nil {
		return nil, err
	}
	cfgs, err := ReadConfigBoxes(path)
	if err != nil {
		return nil, err
	}
	m, err := Run(ctx, path, Options{})
	if err != nil {
		return nil, err
	}
	s := &FileSummary{FileType: ft, Configs: cfgs, Streams: m.Streams, Packets: m.Packets, DurationMs: m.DurationMs}
	for _, b := range boxes {
		s.Boxes = append(s.Boxes, b.Path)
	}
	return s, nil
}
