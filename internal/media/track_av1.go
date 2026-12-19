package media

import (
	"math"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/av1"
)

const (
	// av1ConfigSize 是 av1C 中配置 OBU 之前的固定头长度。
	av1ConfigSize = 4
	// av1ConfigVersion 是 marker 位和版本 1 的组合值。
	av1ConfigVersion = 0x81
)

// AV1Track 从序列头学习宽高，避免只有元数据声明时把视频误报为就绪。
type AV1Track struct{ videoTrack }

// NewAV1Track 沿用推流端声明的有效帧率，因为 AV1 码流不一定带帧率。
func NewAV1Track(fps float64, now func() time.Time) *AV1Track {
	t := &AV1Track{videoTrack{trackBase: newTrackBase(CodecAV1, now)}}
	if fps > 0 && fps <= math.MaxFloat32 {
		t.fps = float32(fps)
	}
	return t
}

// Ready 只有收到能解析出尺寸的序列头，才能对外报告轨道就绪。
func (t *AV1Track) Ready() bool { return t.width > 0 && t.height > 0 }

// Info 让媒体查询使用和其他视频轨道相同的统计字段。
func (t *AV1Track) Info() TrackInfo { return t.info(t.Ready()) }

// SetExtraData 从 av1C 取出配置 OBU。无效或缺少序列头的配置保留之前学到的尺寸。
func (t *AV1Track) SetExtraData(data []byte) {
	if len(data) > av1ConfigSize && data[0] == av1ConfigVersion {
		t.readDimensions(data[av1ConfigSize:])
	}
}

// readDimensions 按 OBU 长度逐个查找序列头，时间复杂度 O(n)，跳过分隔符且不复制整帧。
func (t *AV1Track) readDimensions(data []byte) {
	for len(data) > 0 {
		var h av1.OBUHeader
		if err := h.Unmarshal(data); err != nil || !h.HasSize {
			return
		}
		var size av1.LEB128
		n, err := size.Unmarshal(data[1:])
		if err != nil || uint64(size) > uint64(len(data)-1-n) {
			return
		}
		end := 1 + n + int(size)
		if h.Type == av1.OBUTypeSequenceHeader {
			var seq av1.SequenceHeader
			if err := seq.Unmarshal(data[:end]); err == nil {
				t.width, t.height = seq.Width(), seq.Height()
			}
			return
		}
		data = data[end:]
	}
}

// Input 从帧内的序列头补齐或更新配置。官方按首个 OBU 判断关键帧，所以分隔符在前时不算关键帧。
func (t *AV1Track) Input(f Frame) ([]Frame, error) {
	data := f.Payload()
	if len(data) == 0 {
		return nil, nil
	}
	t.readDimensions(data)
	f.Codec = CodecAV1
	f.forceKey = av1.OBUType(data[0]>>3) == av1.OBUTypeSequenceHeader
	return []Frame{t.forward(f)}, nil
}
