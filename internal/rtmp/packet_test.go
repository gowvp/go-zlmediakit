package rtmp

import (
	"sync"
	"testing"
)

// TestPacketKeyAndConfigFrames 关键帧和配置帧的判断：传统头、扩展头、各种编码，以及不该判成配置帧的相似包。
func TestPacketKeyAndConfigFrames(t *testing.T) {
	cases := []struct {
		name   string
		typ    uint8
		data   []byte
		key    bool
		config bool
	}{
		{"H264 序列头", TypeVideo, []byte{0x17, 0x00, 0, 0, 0}, true, true},
		{"H264 关键帧", TypeVideo, []byte{0x17, 0x01, 0, 0, 0}, true, false},
		{"H264 非关键帧", TypeVideo, []byte{0x27, 0x01, 0, 0, 0}, false, false},
		{"H265 序列头", TypeVideo, []byte{0x1c, 0x00}, true, true},
		{"其他编码的关键帧不算配置帧", TypeVideo, []byte{0x12, 0x00}, true, false},
		{"关键帧只有一个字节", TypeVideo, []byte{0x17}, true, false},
		{"扩展头序列头", TypeVideo, []byte{0x90, 'h', 'v', 'c', '1'}, true, true},
		{"扩展头编码帧", TypeVideo, []byte{0x91, 'h', 'v', 'c', '1'}, true, false},
		{"扩展头非关键帧", TypeVideo, []byte{0xA0}, false, false},
		{"视频空包", TypeVideo, nil, false, false},
		{"AAC 配置", TypeAudio, []byte{0xAF, 0x00, 0x12}, false, true},
		{"AAC 数据", TypeAudio, []byte{0xAF, 0x01, 0x12}, false, false},
		{"AAC 只有一个字节", TypeAudio, []byte{0xAF}, false, false},
		{"MP3", TypeAudio, []byte{0x2F, 0x00}, false, false},
		{"扩展头音频序列头", TypeAudio, []byte{0x90}, false, true},
		{"扩展头音频编码帧", TypeAudio, []byte{0x91}, false, false},
		{"音频空包", TypeAudio, nil, false, false},
		{"数据消息", TypeData, []byte{0x17, 0x00}, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := &Packet{Type: tc.typ, Payload: tc.data}
			if p.IsVideoKeyFrame() != tc.key || p.IsConfigFrame() != tc.config {
				t.Errorf("关键帧=%v 配置帧=%v，期望 %v %v", p.IsVideoKeyFrame(), p.IsConfigFrame(), tc.key, tc.config)
			}
		})
	}
}

// TestMailbox 信箱：投递的函数按顺序被取走；关闭后再投递失败，并且把没执行的函数交还给调用方。
func TestMailbox(t *testing.T) {
	m := newMailbox()
	var order []int
	for i := range 3 {
		if !m.put(func(bool) { order = append(order, i) }) {
			t.Fatal("信箱未关闭时投递不应失败")
		}
	}
	select {
	case <-m.signal:
	default:
		t.Error("投递后应该有信号")
	}
	for _, fn := range m.take() {
		fn(true)
	}
	if len(order) != 3 || order[0] != 0 || order[2] != 2 {
		t.Errorf("执行顺序 = %v", order)
	}
	if len(m.take()) != 0 {
		t.Error("取走之后信箱应该是空的")
	}
	m.put(func(bool) {})
	left := m.close()
	if len(left) != 1 || m.put(func(bool) {}) {
		t.Errorf("关闭后应该交还 1 个未执行的函数且不能再投递: %d", len(left))
	}
}

// TestMailboxConcurrentPut 多个 goroutine 同时投递不丢函数（配合 -race 检查数据竞争）。
func TestMailboxConcurrentPut(t *testing.T) {
	m := newMailbox()
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() { m.put(func(bool) {}) })
	}
	wg.Wait()
	if got := len(m.take()); got != 50 {
		t.Errorf("收到 %d 个函数，期望 50", got)
	}
}
