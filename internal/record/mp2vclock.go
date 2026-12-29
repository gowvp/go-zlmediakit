package record

import "github.com/gowvp/go-zlmediakit/internal/media"

const (
	// MPEG 视频使用 90kHz RTP 时钟，每毫秒正好 90 个刻度。
	mp2vTicksPerMS = 90
	// MPEG-2 图像头的 picture_coding_type，I/P 是参考图像，B 在参考图像之前显示。
	mp2vPictureI = 1
	mp2vPictureB = 3
)

// restoreMP2VClock 只处理确实发生显示重排的普通 MP4。直播的通用 DTS 推算器在开头还没学到重排深度，
// 收尾时按实际显示顺序补齐解码时钟，保留按解码顺序写入的载荷。两轮线性扫描，额外空间 O(1)。
func (t *mp4Track) restoreMP2VClock() bool {
	samples := t.samples
	if t.cfg.Codec != media.CodecMP2V || len(samples) < 3 || samples[0].mp2vType != mp2vPictureI {
		return false
	}
	step, ok := mp2vInitialStep(samples)
	if !ok {
		return false
	}
	var pts, reference int64
	for i := 1; i < len(samples); i++ {
		pts += int64(int32(samples[i].mp2vStamp - samples[i-1].mp2vStamp))
		// I/P 帧先于它引用区间中的 B 帧到达，解码时刻取前一参考帧的显示时刻。
		decode := min(pts, reference)
		reference = max(pts, reference)
		t.samples[i].dts = mp2vMillis(decode + step)
		t.samples[i].pts = mp2vMillis(pts)
	}
	t.mdhdDuration = uint64(mp2vMillis(reference + step))
	return true
}

// mp2vInitialStep 找到首两幅画面的显示间隔。时钟回绕按有符号差值展开，
// 遇到重置、重复或解码顺序冲突时保留原有时间线，避免误改断流和无 B 帧录像。
func mp2vInitialStep(samples []sample) (int64, bool) {
	step := int64(int32(samples[1].mp2vStamp - samples[0].mp2vStamp))
	var pts, reference int64
	var reordered bool
	last := int64(-1)
	for i := 1; i < len(samples); i++ {
		pts += int64(int32(samples[i].mp2vStamp - samples[i-1].mp2vStamp))
		decode := min(pts, reference)
		kind := samples[i].mp2vType
		if kind < mp2vPictureI || kind > mp2vPictureB || (kind == mp2vPictureB) != (pts < reference) {
			return 0, false
		}
		if pts < mp2vTicksPerMS || (i > 1 && decode-last < mp2vTicksPerMS) || pts == reference {
			return 0, false
		}
		reordered = reordered || pts < reference
		step = min(step, pts)
		reference = max(pts, reference)
		last = decode
	}
	return step, reordered
}

// mp2vMillis 在最后写表时才把累计刻度四舍五入到毫秒，防止帧率不能整除时逐帧累积误差。
func mp2vMillis(ticks int64) int64 { return (ticks + mp2vTicksPerMS/2) / mp2vTicksPerMS }
