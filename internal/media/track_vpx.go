package media

import (
	"encoding/binary"
	"math"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/vp9"
)

const (
	// VP8 头含 10 字节，VP9 至少要有同样长度才能交给官方轨道解析。
	vpxMinKeySize = 10
	// webm-vpx.c 为两种编码生成固定 8 字节的 vpcC 和默认级别 3.1。
	vpxConfigSize = 8
	vpxLevel      = 31
)

// VPxTrack 收到关键帧才有尺寸，单独收到 vpcC 不能把轨道标成就绪。
type VPxTrack struct {
	videoTrack
	record [vpxConfigSize]byte
}

// initVideoTrack 原地初始化视频轨道，只保留可表示的正帧率，不假设未知帧率为 30。
// 轨道里有互斥锁，不能按值返回，所以由调用方给出已分配好的对象。
func initVideoTrack(t *videoTrack, codec CodecID, fps float64, now func() time.Time) {
	t.trackBase = newTrackBase(codec, now)
	if fps > 0 && fps <= math.MaxFloat32 {
		t.fps = float32(fps)
	}
}

// FrameRate 返回推流端声明的原始帧率，RTMP 元数据不能用查询接口取整后的值。
func (v *VPxTrack) FrameRate() float64 { return float64(v.fps) }

// NewVPxTrack 创建 VP8 或 VP9 轨道，保留推流端声明的帧率。
func NewVPxTrack(codec CodecID, fps float64, now func() time.Time) *VPxTrack {
	t := &VPxTrack{}
	initVideoTrack(&t.videoTrack, codec, fps, now)
	return t
}

// Ready 需要关键帧提供有效的宽高，以免过早发送配置。
func (t *VPxTrack) Ready() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.ready()
}

// ready 是 Ready 的不加锁版本，调用方必须已经持有 t.mu。
func (t *VPxTrack) ready() bool { return t.width > 0 && t.height > 0 }

// Info 使用视频轨道共用的统计规则，让接口和其他视频一致。
func (t *VPxTrack) Info() TrackInfo {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.info(t.ready())
}

// SetExtraData 只接受完整且没有附加初始化数据的 vpcC，避免截断包覆盖已知配置。
func (t *VPxTrack) SetExtraData(p []byte) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(p) >= vpxConfigSize && binary.BigEndian.Uint16(p[6:]) == 0 {
		copy(t.record[:], p)
	}
}

// ExtraData 返回配置副本，防止后续关键帧修改已发出的包。
func (t *VPxTrack) ExtraData() []byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	r := t.record
	return r[:]
}

// Input 只从关键帧学习参数。VP8 尺寸是两个小端 14 位字段，VP9 交给现有位流库。
func (t *VPxTrack) Input(f Frame) ([]Frame, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	f.Codec = t.codec
	p := f.Payload()
	if f.IsKey() {
		if len(p) < vpxMinKeySize {
			return nil, nil
		}
		if t.codec == CodecVP8 {
			t.width = int(binary.LittleEndian.Uint16(p[6:]) & 0x3fff)
			t.height = int(binary.LittleEndian.Uint16(p[8:]) & 0x3fff)
			t.record = [vpxConfigSize]byte{p[0] >> 1 & 3, vpxLevel, 8 << 4}
		} else {
			t.readVP9(p)
		}
	}
	return []Frame{t.forward(f)}, nil
}

// readVP9 仅读取合法的完整头，色度编码按官方 webm-vpx.c 的零基编号计算。
func (t *VPxTrack) readVP9(p []byte) {
	var h vp9.Header
	if err := h.Unmarshal(p); err != nil || h.FrameSize == nil || h.ColorConfig == nil {
		return
	}
	c := h.ColorConfig
	flags := c.BitDepth << 4
	if c.ColorSpace != 7 {
		if c.ColorRange {
			flags |= 1
		}
		if h.Profile&1 != 0 {
			if !c.SubsamplingX {
				flags |= 4
			}
			if !c.SubsamplingY {
				flags |= 2
			}
		}
	}
	t.width, t.height = h.Width(), h.Height()
	t.record = [vpxConfigSize]byte{h.Profile, vpxLevel, flags}
}
