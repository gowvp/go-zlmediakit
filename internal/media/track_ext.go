package media

import (
	"encoding/binary"
)

// rtpAudioTrack 使用协商的声道和采样率。MP2 的初始值可能是 RTP 时钟，需要用实际帧头修正。
type rtpAudioTrack struct {
	audioTrack
	parsed bool
}

// Ready 直接使用协商参数，不因首包还没来而阻塞整个会话。
func (t *rtpAudioTrack) Ready() bool { return true }

// Info 返回当前参数，第一帧合法的 MPEG 音频到达后反映真实采样率。
func (t *rtpAudioTrack) Info() TrackInfo {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.info(true)
}

// Input 只学习首次有效的 MP2 参数，其他帧原样转发并计数。
func (t *rtpAudioTrack) Input(f Frame) ([]Frame, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.codec == CodecMP2A && !t.parsed {
		if info, ok := ParseMPEGAudioFrame(f.Payload()); ok {
			t.sampleRate, t.channels = info.SampleRate, info.Channels
			t.parsed = true
		}
	}
	f.Codec = t.codec
	return []Frame{t.forward(f)}, nil
}

// jpegTrack 根据 SOF0 和后续帧的时间差建立轨道，避免向下游发布无尺寸或无帧率的流。
type jpegTrack struct {
	videoTrack
	firstDTS uint64
}

// Ready 只在已推算出有效帧率时通知下游。
func (t *jpegTrack) Ready() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.ready()
}

// ready 是 Ready 的不加锁版本，调用方必须已经持有 t.mu。
func (t *jpegTrack) ready() bool { return t.fps > 0 }

// Info 复用视频轨道统计，按统一规则返回帧率和宽高。
func (t *jpegTrack) Info() TrackInfo {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.info(t.ready())
}

// Input 就绪前用一帧学习分辨率、两帧计算帧率，之后才开始转发。
func (t *jpegTrack) Input(f Frame) ([]Frame, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ready() {
		f.Codec = CodecJPEG
		return []Frame{t.forward(f)}, nil
	}
	if t.width == 0 || t.height == 0 {
		data := f.Payload()
		for i := 0; i+9 <= len(data); i++ {
			if data[i] == 0xff && data[i+1] == 0xc0 {
				t.height = int(binary.BigEndian.Uint16(data[i+5:]))
				t.width = int(binary.BigEndian.Uint16(data[i+7:]))
				break
			}
		}
	} else if t.firstDTS == 0 {
		t.firstDTS = f.DTS
	} else if f.DTS > t.firstDTS {
		t.fps = 1000 / float32(f.DTS-t.firstDTS)
	}
	return nil, nil
}
