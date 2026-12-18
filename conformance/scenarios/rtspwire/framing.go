package rtspwire

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// FramingCase 是一个 RTSP 分帧用例：按顺序写入若干块原始字节，观察服务端怎么切分、回应。
// 用例存成 JSON 文件（testdata/rtsp/framing），官方版和 Go 版的测试读同一份。
type FramingCase struct {
	// Name 是用例名，来自文件名。
	Name string `json:"-"`
	// Note 是用例说明。
	Note string `json:"note"`
	// Setup 为真时先完成 ANNOUNCE 和 SETUP（TCP 交织），让服务端开始识别 "$" 开头的交织帧。
	Setup bool `json:"setup"`
	// Chunks 是依次写入的数据块，每块由若干段拼成。
	Chunks [][]FramingSegment `json:"chunks"`
}

// FramingSegment 是一块数据里的一段：字符串 S 重复 N 次（N 缺省为 1）。
// S 里每个字符按 Latin-1 转成一个字节，所以 \u00ff 就是字节 0xFF。
type FramingSegment struct {
	S string `json:"s"`
	N int    `json:"n"`
}

// Bytes 返回第 i 块的原始字节。
func (c *FramingCase) Bytes(i int) []byte {
	var out []byte
	for _, seg := range c.Chunks[i] {
		n := max(seg.N, 1)
		piece := make([]byte, 0, len(seg.S))
		for _, r := range seg.S {
			piece = append(piece, byte(r))
		}
		for range n {
			out = append(out, piece...)
		}
	}
	return out
}

// LoadFramingCases 读取目录下所有 .json 用例，按文件名排序。
func LoadFramingCases(dir string) ([]*FramingCase, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("rtspwire: %s 下没有分帧用例", dir)
	}
	cases := make([]*FramingCase, 0, len(files))
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		c := &FramingCase{Name: strings.TrimSuffix(filepath.Base(f), ".json")}
		if err := json.Unmarshal(raw, c); err != nil {
			return nil, fmt.Errorf("rtspwire: 解析 %s: %w", f, err)
		}
		cases = append(cases, c)
	}
	return cases, nil
}
