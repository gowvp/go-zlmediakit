package media

import (
	"slices"
	"time"
)

// videoTrack 是 H264Track、H265Track 共用的部分：宽高帧率和统计。
type videoTrack struct {
	trackBase
	width, height int
	fps           float32
}

// info 返回视频轨的 getMediaList 字段。
func (v *videoTrack) info(ready bool) TrackInfo {
	snap := v.stats.snapshot()
	ti := v.baseInfoFrom(ready, snap)
	ti.Width = v.width
	ti.Height = v.height
	ti.KeyFrames = snap.keyFrames
	ti.GopSize = snap.gopSize
	ti.GopIntervalMs = snap.gopInterval
	ti.FPS = roundFPS(v.fps, snap.gopSize, snap.gopInterval)
	return ti
}

// setInfo 只在解析成功时更新宽高帧率，失败保留旧值，和官方 update() 一致。
func (v *videoTrack) setInfo(vi VideoInfo, ok bool) {
	if ok {
		v.width, v.height, v.fps = vi.Width, vi.Height, vi.FPS
	}
}

// H264Track 是 H.264 视频轨：缓存 SPS、PPS，关键帧前补发配置帧。
type H264Track struct {
	videoTrack
	sps, pps  []byte
	latestSPS bool
	latestPPS bool
}

// NewH264Track 创建 H.264 轨道。sps、pps 是不带起始码的参数集，可以为空（以后从码流里学到）。
// now 用于 GOP 间隔计时，nil 表示系统时钟。
func NewH264Track(sps, pps []byte, now func() time.Time) *H264Track {
	t := &H264Track{
		videoTrack: videoTrack{trackBase: newTrackBase(CodecH264, now)},
		sps:        slices.Clone(sps),
		pps:        slices.Clone(pps),
	}
	t.update()
	return t
}

// Ready 在 SPS 和 PPS 都有时为真。
func (t *H264Track) Ready() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.ready()
}

// ready 是 Ready 的不加锁版本，调用方必须已经持有 t.mu。
func (t *H264Track) ready() bool {
	return len(t.sps) > 0 && len(t.pps) > 0
}

// SPS 返回当前的 SPS（不带起始码）。
func (t *H264Track) SPS() []byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.sps
}

// PPS 返回当前的 PPS（不带起始码）。
func (t *H264Track) PPS() []byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.pps
}

// ConfigFrames 返回 SPS、PPS 两个配置帧；没有就绪时返回 nil。
func (t *H264Track) ConfigFrames() []Frame {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.ready() {
		return nil
	}
	return []Frame{configFrame(CodecH264, t.sps, 0), configFrame(CodecH264, t.pps, 0)}
}

// Info 返回轨道信息。
func (t *H264Track) Info() TrackInfo {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.info(t.ready())
}

// update 用当前 SPS 重新解析宽高帧率。
func (t *H264Track) update() {
	t.setInfo(ParseAVCInfo(t.sps))
}

// Input 输入一帧。已就绪且是普通 P/B/IDR 帧时直接处理；否则按起始码拆开逐个处理，
// 避免 SPS、PPS、SEI 和图像连在一起时被当成一帧，和官方 H264Track::inputFrame 一致。
func (t *H264Track) Input(f Frame) ([]Frame, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	f.Codec = CodecH264
	if typ := f.nalType(); (typ == h264NALBP || typ == h264NALIDR) && t.ready() {
		return t.input(f), nil
	}
	if f.singleNALWithoutSplit() {
		return t.input(f.splitSingleNAL()), nil
	}
	f = f.withAnnexB()
	var out []Frame
	splitAnnexB(f.Data, f.Prefix, func(sub []byte, prefix int) {
		out = append(out, t.input(Frame{Codec: f.Codec, DTS: f.DTS, PTS: f.PTS, Data: sub, Prefix: prefix})...)
	})
	return out, nil
}

// input 处理拆好的一个 NAL：AUD 丢弃；SPS、PPS 缓存；关键帧前补发配置帧。
func (t *H264Track) input(f Frame) []Frame {
	typ := f.nalType()
	if typ == h264NALAUD {
		return nil
	}
	wasReady := t.ready()
	var out []Frame
	switch typ {
	case h264NALSPS:
		t.sps = slices.Clone(f.Payload())
		t.latestSPS = true
		out = append(out, t.forward(f))
	case h264NALPPS:
		t.pps = slices.Clone(f.Payload())
		t.latestPPS = true
		out = append(out, t.forward(f))
	default:
		// 紧跟在 SPS、PPS 之后的非关键帧也按关键帧处理，避免识别不出关键帧。
		if t.latestSPS && t.latestPPS && !f.IsDroppable() && !f.IsKey() {
			f.forceKey = true
		}
		if f.IsKey() && !(t.latestSPS && t.latestPPS) {
			out = append(out, t.insertConfig(f)...)
		}
		if !f.IsDroppable() {
			t.latestSPS, t.latestPPS = false, false
		}
		out = append(out, t.forward(f))
	}
	// 只在 SPS 变了或者本帧让配置第一次齐全时重试解析，避免重复 PPS 反复解析同一份失败的 SPS。
	if t.width == 0 && t.ready() && (typ == h264NALSPS || (!wasReady && t.ready())) {
		t.update()
	}
	return out
}

// insertConfig 在关键帧前补发 SPS、PPS。
func (t *H264Track) insertConfig(key Frame) []Frame {
	var out []Frame
	if len(t.sps) > 0 {
		out = append(out, t.forward(configFrame(CodecH264, t.sps, key.DTS)))
	}
	if len(t.pps) > 0 {
		out = append(out, t.forward(configFrame(CodecH264, t.pps, key.DTS)))
	}
	return out
}

// H265Track 是 H.265 视频轨：缓存 VPS、SPS、PPS，关键帧前补发配置帧。
type H265Track struct {
	videoTrack
	vps, sps, pps []byte
	latestConfig  bool
}

// NewH265Track 创建 H.265 轨道，参数集不带起始码，可以为空。
func NewH265Track(vps, sps, pps []byte, now func() time.Time) *H265Track {
	t := &H265Track{
		videoTrack: videoTrack{trackBase: newTrackBase(CodecH265, now)},
		vps:        slices.Clone(vps),
		sps:        slices.Clone(sps),
		pps:        slices.Clone(pps),
	}
	t.update()
	return t
}

// Ready 在 VPS、SPS、PPS 都有时为真。
func (t *H265Track) Ready() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.ready()
}

// ready 是 Ready 的不加锁版本，调用方必须已经持有 t.mu。
func (t *H265Track) ready() bool {
	return len(t.vps) > 0 && len(t.sps) > 0 && len(t.pps) > 0
}

// VPS 返回当前的 VPS（不带起始码）。
func (t *H265Track) VPS() []byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.vps
}

// SPS 返回当前的 SPS（不带起始码）。
func (t *H265Track) SPS() []byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.sps
}

// PPS 返回当前的 PPS（不带起始码）。
func (t *H265Track) PPS() []byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.pps
}

// ConfigFrames 返回 VPS、SPS、PPS 三个配置帧；没有就绪时返回 nil。
func (t *H265Track) ConfigFrames() []Frame {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.ready() {
		return nil
	}
	return []Frame{
		configFrame(CodecH265, t.vps, 0),
		configFrame(CodecH265, t.sps, 0),
		configFrame(CodecH265, t.pps, 0),
	}
}

// Info 返回轨道信息。
func (t *H265Track) Info() TrackInfo {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.info(t.ready())
}

// update 用当前 VPS、SPS 重新解析宽高帧率。
func (t *H265Track) update() {
	t.setInfo(ParseHEVCInfo(t.vps, t.sps))
}

// Input 输入一帧。已就绪且不是配置帧、不是前缀 SEI 时直接处理，否则按起始码拆开逐个处理，
// 和官方 H265Track::inputFrame 一致。
func (t *H265Track) Input(f Frame) ([]Frame, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	f.Codec = CodecH265
	if !f.IsConfig() && f.nalType() != h265NALSEIPrefix && t.ready() {
		return t.input(f), nil
	}
	if f.singleNALWithoutSplit() {
		return t.input(f.splitSingleNAL()), nil
	}
	f = f.withAnnexB()
	var out []Frame
	splitAnnexB(f.Data, f.Prefix, func(sub []byte, prefix int) {
		out = append(out, t.input(Frame{Codec: f.Codec, DTS: f.DTS, PTS: f.PTS, Data: sub, Prefix: prefix})...)
	})
	return out, nil
}

// input 处理拆好的一个 NAL：VPS、SPS、PPS 缓存；关键帧前补发配置帧。
func (t *H265Track) input(f Frame) []Frame {
	typ := f.nalType()
	wasReady := t.ready()
	var out []Frame
	switch typ {
	case h265NALVPS:
		t.vps = slices.Clone(f.Payload())
		t.latestConfig = true
		out = append(out, t.forward(f))
	case h265NALSPS:
		t.sps = slices.Clone(f.Payload())
		t.latestConfig = true
		out = append(out, t.forward(f))
	case h265NALPPS:
		t.pps = slices.Clone(f.Payload())
		t.latestConfig = true
		out = append(out, t.forward(f))
	default:
		if f.IsKey() && !t.latestConfig {
			out = append(out, t.insertConfig(f)...)
		}
		if !f.IsDroppable() {
			t.latestConfig = false
		}
		out = append(out, t.forward(f))
	}
	if t.width == 0 && t.ready() && (typ == h265NALSPS || (!wasReady && t.ready())) {
		t.update()
	}
	return out
}

// insertConfig 在关键帧前补发 VPS、SPS、PPS。
func (t *H265Track) insertConfig(key Frame) []Frame {
	var out []Frame
	for _, ps := range [][]byte{t.vps, t.sps, t.pps} {
		if len(ps) > 0 {
			out = append(out, t.forward(configFrame(CodecH265, ps, key.DTS)))
		}
	}
	return out
}
