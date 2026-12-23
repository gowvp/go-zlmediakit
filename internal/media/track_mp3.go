package media

import (
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/mpeg1audio"
)

// MP3Track 使用音频头声明的参数，裸帧输入没有声明时再从 MPEG 音频头补齐。
type MP3Track struct{ audioTrack }

// NewMP3Track 保留协商的采样率和声道，按官方 MP3Track 固定报告 16 位。
func NewMP3Track(rate, channels int, now func() time.Time) *MP3Track {
	return &MP3Track{audioTrack{trackBase: newTrackBase(CodecMP3, now), sampleRate: rate, channels: channels, sampleBit: audioSampleBit}}
}

// Ready 与官方通用音频轨一致，MP3 不用额外的序列头。
func (t *MP3Track) Ready() bool { return true }

// Info 返回当前音频参数和帧统计，便于查询已学到的采样信息。
func (t *MP3Track) Info() TrackInfo {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.info(true)
}

// Input 原样传递音频帧，缺少协商参数时才解析帧头，避免覆盖 RTMP 头的参数。
func (t *MP3Track) Input(f Frame) ([]Frame, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.sampleRate == 0 || t.channels == 0 {
		t.readHeader(f.Payload())
	}
	f.Codec = CodecMP3
	return []Frame{t.forward(f)}, nil
}

// readHeader 只为缺失的参数取值，错误的 MPEG 层或截断帧不更新轨道。
func (t *MP3Track) readHeader(payload []byte) {
	var h mpeg1audio.FrameHeader
	if err := h.Unmarshal(payload); err == nil && h.Layer == 3 {
		if t.sampleRate == 0 {
			t.sampleRate = h.SampleRate
		}
		if t.channels == 0 {
			t.channels = 2
			if h.ChannelMode == mpeg1audio.ChannelModeMono {
				t.channels = 1
			}
		}
	}
}
