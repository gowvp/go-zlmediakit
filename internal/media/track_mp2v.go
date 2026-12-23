package media

import "time"

// mp2vDefaultFPS 对应官方 MP2V 轨道没有有效帧率代码时使用的帧率。
const mp2vDefaultFPS = 30

// mp2vFrameRates 是 MPEG-2 序列头的帧率表，下标是 frame_rate_code。
var mp2vFrameRates = [...]float32{0, 24000.0 / 1001, 24, 25, 30000.0 / 1001, 30, 50, 60000.0 / 1001, 60}

// MP2VTrack 是 MPEG-2 视频轨：从第一帧里的序列头解析宽高和帧率。
type MP2VTrack struct {
	videoTrack
	seqHeaderParsed bool
}

// NewMP2VTrack 创建 MPEG-2 视频轨道，帧率默认 30。
func NewMP2VTrack(now func() time.Time) *MP2VTrack {
	return &MP2VTrack{videoTrack: videoTrack{trackBase: newTrackBase(CodecMP2V, now), fps: mp2vDefaultFPS}}
}

// Ready 等待有效的尺寸，避免写出零宽高的样本描述。
func (t *MP2VTrack) Ready() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.width > 0 && t.height > 0
}

// Info 复用视频轨道的统计方式，保持录制和查询读到的参数一致。
func (t *MP2VTrack) Info() TrackInfo {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.info(t.width > 0 && t.height > 0)
}

// Input 输入一帧：序列头解析成功前，每帧都尝试查找序列头；所有帧都转发并计入统计。
func (t *MP2VTrack) Input(f Frame) ([]Frame, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	f.Codec = CodecMP2V
	if !t.seqHeaderParsed {
		t.parseSequenceHeader(f.Payload())
	}
	return []Frame{t.forward(f)}, nil
}

// parseSequenceHeader 线性查找 MPEG-2 序列起始码 00 00 01 B3，解析 12 位宽高和帧率代码；
// 找到后标记已解析，失败时之后还会继续尝试，和上游一致。
func (t *MP2VTrack) parseSequenceHeader(data []byte) {
	for i := 0; i+7 < len(data); i++ {
		if data[i] != 0x00 || data[i+1] != 0x00 || data[i+2] != 0x01 || data[i+3] != 0xb3 {
			continue
		}
		t.width = int(data[i+4])<<4 | int((data[i+5]>>4)&0x0f)
		t.height = int(data[i+5]&0x0f)<<8 | int(data[i+6])
		code := data[i+7] & 0x0f
		if code > 0 && code <= 8 {
			t.fps = mp2vFrameRates[code]
		}
		t.seqHeaderParsed = true
		return
	}
}
