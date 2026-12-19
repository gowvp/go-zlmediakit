package record

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/tools/probes/golden"
)

// sampleDescInput 是探针一个样本描述用例的输入。
type sampleDescInput struct {
	CodecID    int    `json:"codec_id"`
	Kind       string `json:"kind"`
	Width      int    `json:"width"`
	Height     int    `json:"height"`
	Channels   int    `json:"channels"`
	SampleBits int    `json:"sample_bits"`
	SampleRate int    `json:"sample_rate"`
	ExtraHex   string `json:"extra_hex"`
}

// sampleDescExpect 是探针用例的期望结果。
type sampleDescExpect struct {
	Track   int    `json:"track"`
	Write   *int   `json:"write"`
	Object  int    `json:"object"`
	Tag     string `json:"tag"`
	StsdHex string `json:"stsd_hex"`
}

// sampleDescGolden 是 mp4write_sampledesc 金样的结构。
type sampleDescGolden struct {
	Probe    string `json:"probe"`
	Upstream string `json:"upstream"`
	CodecMap []struct {
		Name  string `json:"name"`
		Input struct {
			CodecID int `json:"codec_id"`
		} `json:"input"`
		Expect struct {
			MovID int `json:"mov_id"`
		} `json:"expect"`
	} `json:"codec_map"`
	Cases []struct {
		Name   string           `json:"name"`
		Input  sampleDescInput  `json:"input"`
		Expect sampleDescExpect `json:"expect"`
	} `json:"cases"`
}

// TestMP4CodecObjectMapMatchesOfficial 用官方 getMovIdByCodec 金样核对 Go 版对象类型映射：
// 官方的 0 表示不能写进 MP4，其余编码的对象编号和 Go 版一致；MP3、MP2A 先按 24000Hz 比较原始映射，
// 高于 24000Hz 时 libmov 转 MP1A 的规则由样本描述用例覆盖。
func TestMP4CodecObjectMapMatchesOfficial(t *testing.T) {
	var g sampleDescGolden
	if err := golden.Load("mp4write_sampledesc", &g); err != nil {
		t.Fatal(err)
	}
	if len(g.CodecMap) != 25 {
		t.Fatalf("对象映射用例有 %d 条", len(g.CodecMap))
	}
	for _, c := range g.CodecMap {
		info, err := codecInfoFor(media.CodecID(c.Input.CodecID), 24000)
		if c.Expect.MovID == 0 {
			if !errors.Is(err, ErrUnsupportedCodec) {
				t.Errorf("codec %d: 官方不支持，Go 版返回 %+v %v", c.Input.CodecID, info, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("codec %d: Go 版报错 %v，官方对象 %#x", c.Input.CodecID, err, c.Expect.MovID)
			continue
		}
		if int(info.object) != c.Expect.MovID {
			t.Errorf("codec %d: Go 对象 %#x，官方 %#x", c.Input.CodecID, info.object, c.Expect.MovID)
		}
	}
}

// TestMP4SampleDescMatchesOfficial 用 libmov 探针金样逐字节对比样本描述盒子：
// 写入器按金样输入生成单轨 MP4，取出 stsd 载荷（版本标志、条目数、样本描述及其配置盒子），
// 结果必须和官方版一字不差。
// 允许超长：按官方探针金样逐项循环验证样本描述盒子与配置盒子十六进制字节。
func TestMP4SampleDescMatchesOfficial(t *testing.T) {
	var g sampleDescGolden
	if err := golden.Load("mp4write_sampledesc", &g); err != nil {
		t.Fatal(err)
	}
	if len(g.Cases) < 20 {
		t.Fatalf("样本描述用例只有 %d 条", len(g.Cases))
	}
	for _, c := range g.Cases {
		t.Run(c.Name, func(t *testing.T) {
			extra, err := golden.Hex(c.Input.ExtraHex)
			if err != nil {
				t.Fatal(err)
			}
			cfg := TrackConfig{
				Codec: media.CodecID(c.Input.CodecID), Width: c.Input.Width, Height: c.Input.Height,
				Channels: c.Input.Channels, SampleRate: c.Input.SampleRate, SampleBits: c.Input.SampleBits,
				Extra: extra,
			}
			path := filepath.Join(t.TempDir(), "desc.mp4")
			f, err := os.Create(path)
			if err != nil {
				t.Fatal(err)
			}
			w, err := NewMP4Writer(f, false)
			if err != nil {
				t.Fatal(err)
			}
			idx, err := w.AddTrack(cfg)
			if err != nil {
				t.Fatal(err)
			}
			isVideo := c.Input.Kind == "video"
			if err := w.WriteSample(idx, []byte{1, 2, 3, 4}, 0, 0, isVideo); err != nil {
				t.Fatal(err)
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			f.Close() // 尽力清理：测试里的临时文件
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			stsd, err := findStsdPayload(data)
			if err != nil {
				t.Fatal(err)
			}
			if got := hex.EncodeToString(stsd); got != c.Expect.StsdHex {
				t.Fatalf("stsd 载荷不同:\nGo   %s\n官方 %s", got, c.Expect.StsdHex)
			}
			if len(stsd) < 16 || string(stsd[12:16]) != c.Expect.Tag {
				t.Errorf("样本描述四字符码 = %q，官方 %q", stsd[12:16], c.Expect.Tag)
			}
		})
	}
}

// boxSize 从 MP4 字节里读出指定偏移盒子的总长度，处理 64 位长度和到文件尾的长度 0。
func boxSize(data []byte, off int) (uint64, int, bool) {
	if off+8 > len(data) {
		return 0, 0, false
	}
	size := uint64(binary.BigEndian.Uint32(data[off : off+4]))
	header := 8
	if size == 1 {
		if off+16 > len(data) {
			return 0, 0, false
		}
		size = binary.BigEndian.Uint64(data[off+8 : off+16])
		header = 16
	} else if size == 0 {
		size = uint64(len(data) - off)
	}
	if size < uint64(header) || uint64(off)+size > uint64(len(data)) {
		return 0, 0, false
	}
	return size, header, true
}

// findStsdPayload 递归展开 moov/trak/mdia/minf/stbl，返回第一个 stsd 盒子的载荷（不含 8 字节盒子头）。
func findStsdPayload(data []byte) ([]byte, error) {
	return findBoxPayload(data, 0, 0)
}

// findBoxPayload 在指定深度范围内查找 stsd，最多展开到 stbl 下面的 stsd；遇到容器盒子继续深入。
func findBoxPayload(data []byte, depth, off int) ([]byte, error) {
	for off+8 <= len(data) {
		size, header, ok := boxSize(data, off)
		if !ok {
			return nil, errors.New("MP4 盒子长度非法")
		}
		typ := string(data[off+4 : off+8])
		if typ == "stsd" {
			return data[off+header : off+int(size)], nil
		}
		if typ == "moov" || typ == "trak" || typ == "mdia" || typ == "minf" || typ == "stbl" {
			if got, err := findBoxPayload(data[off+header:off+int(size)], depth+1, 0); err == nil {
				return got, nil
			} else if typ == "stbl" {
				return nil, err
			}
		}
		off += int(size)
	}
	return nil, errors.New("没有找到 stsd 盒子")
}
