package media

import (
	"encoding/binary"
	"slices"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/av1"
)

const (
	// av1ConfigSize 是 av1C 中配置 OBU 之前的固定头长度。
	av1ConfigSize = 4
	// av1ConfigVersion 是 marker 位和版本 1 的组合值。
	av1ConfigVersion = 0x81
	// 官方 aom_av1_t 为序列头和元数据共预留 2 KiB，每个 OBU 的长度最多用 8 字节。
	av1MaxConfigOBUs = 2048
	av1MaxSizeBytes  = 8
	// 元数据 OBU 也属于配置，不能只保留序列头。
	av1MetadataOBU av1.OBUType = 5
)

// AV1Track 从序列头学习宽高，避免只有元数据声明时把视频误报为就绪。
type AV1Track struct {
	videoTrack
	extra []byte
}

// NewAV1Track 沿用推流端声明的有效帧率，因为 AV1 码流不一定带帧率。
func NewAV1Track(fps float64, now func() time.Time) *AV1Track {
	t := &AV1Track{}
	initVideoTrack(&t.videoTrack, CodecAV1, fps, now)
	return t
}

// Ready 只有收到能解析出尺寸的序列头，才能对外报告轨道就绪。
func (t *AV1Track) Ready() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.width > 0 && t.height > 0
}

// Info 让媒体查询使用和其他视频轨道相同的统计字段。
func (t *AV1Track) Info() TrackInfo {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.info(t.width > 0 && t.height > 0)
}

// ExtraData 复制当前配置，避免下游封包修改轨道缓存。
func (t *AV1Track) ExtraData() []byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.extra)
}

// SetExtraData 只有合法配置才替换 av1C，缺少序列头的配置保留已知尺寸。
func (t *AV1Track) SetExtraData(data []byte) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(data) < av1ConfigSize || len(data) > av1ConfigSize+av1MaxConfigOBUs || data[0] != av1ConfigVersion {
		return
	}
	seq, _, ok := parseAV1OBUs(data[av1ConfigSize:])
	if !ok {
		return
	}
	if len(seq.SeqLevelIdx) > 0 {
		t.width, t.height = seq.Width(), seq.Height()
	}
	t.extra = nil
	if len(data) > av1ConfigSize {
		t.extra = slices.Clone(data)
	}
}

// parseAV1OBUs 按 OBU 长度逐个收集序列头和元数据，时间复杂度 O(n)。先验完整帧，避免坏尾包覆盖上一份配置。
func parseAV1OBUs(data []byte) (av1.SequenceHeader, []byte, bool) {
	var seq av1.SequenceHeader
	var extra []byte
	for len(data) > 0 {
		var h av1.OBUHeader
		if err := h.Unmarshal(data); err != nil || !h.HasSize {
			return seq, nil, false
		}
		size, n := binary.Uvarint(data[1:])
		if n <= 0 || n > av1MaxSizeBytes || size > uint64(len(data)-1-n) {
			return seq, nil, false
		}
		end := 1 + n + int(size)
		if h.Type == av1.OBUTypeSequenceHeader || h.Type == av1MetadataOBU {
			if len(extra)+end+av1MaxSizeBytes >= av1MaxConfigOBUs {
				return seq, nil, false
			}
			extra = append(extra, data[:end]...)
		}
		if h.Type == av1.OBUTypeSequenceHeader {
			if err := seq.Unmarshal(data[:end]); err != nil {
				return seq, nil, false
			}
		}
		data = data[end:]
	}
	return seq, extra, true
}

// av1Record 按 av1C 的位序保存档次、级别与色度，让无配置推流也能生成播放序列头。
func av1Record(s av1.SequenceHeader, obus []byte) []byte {
	c := s.ColorConfig
	flags := byte(c.ChromaSamplePosition)
	for i, b := range []bool{s.SeqTier[0], c.HighBitDepth, c.TwelveBit, c.MonoChrome, c.SubsamplingX, c.SubsamplingY} {
		if b {
			flags |= 0x80 >> i
		}
	}
	return append([]byte{av1ConfigVersion, s.SeqProfile<<5 | s.SeqLevelIdx[0], flags, 0}, obus...)
}

// Input 从帧内序列头补齐或更新配置。只有成功解析出尺寸才替换配置，普通帧继续转发。
func (t *AV1Track) Input(f Frame) ([]Frame, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	data := f.Payload()
	if len(data) == 0 {
		return nil, nil
	}
	if seq, obus, ok := parseAV1OBUs(data); ok && len(seq.SeqLevelIdx) > 0 && len(seq.SeqTier) > 0 {
		t.width, t.height = seq.Width(), seq.Height()
		t.extra = av1Record(seq, obus)
	}
	f.Codec = CodecAV1
	return []Frame{t.forward(f)}, nil
}

// FrameRate 返回未取整的元数据帧率，保留 60000/1001 等分数值。
func (t *AV1Track) FrameRate() float64 { return float64(t.fps) }
