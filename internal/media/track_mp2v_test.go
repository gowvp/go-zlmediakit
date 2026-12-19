package media

import "testing"

// TestMP2VTrackEdges 没有序列头的帧照常转发但就绪不了；之后出现序列头才解析；
// 序列头不足 8 字节或帧率代码越界时按上游规则处理。
func TestMP2VTrackEdges(t *testing.T) {
	tr := NewMP2VTrack(nil)
	if out := mustInput(t, tr, Frame{Codec: CodecMP2V, DTS: 0, Data: []byte{0, 0, 1, 0, 0, 0, 0, 0, 0}}); len(out) != 1 || tr.Ready() {
		t.Fatalf("没有序列头不应就绪: out=%d ready=%v", len(out), tr.Ready())
	}
	// 序列头在最后 7 个字节内，长度不足 8，应忽略。
	short := []byte{0x11, 0x22, 0x00, 0x00, 0x01, 0xb3, 0x14}
	if out := mustInput(t, tr, Frame{Codec: CodecMP2V, DTS: 40, Data: short}); len(out) != 1 || tr.Ready() {
		t.Fatalf("过短的序列头不应解析: ready=%v", tr.Ready())
	}
	// 帧率代码 0 无效，保持默认 30fps；宽高 16x16。
	good := []byte{0, 0, 1, 0xb3, 0x01, 0x00, 0x10, 0x00}
	mustInput(t, tr, Frame{Codec: CodecMP2V, DTS: 80, Data: good})
	if !tr.Ready() || tr.Info().Width != 16 || tr.Info().Height != 16 || tr.Info().FPS != 30 {
		t.Fatalf("序列头解析不对: %+v", tr.Info())
	}
	// 已解析后不再重读序列头。
	mustInput(t, tr, Frame{Codec: CodecMP2V, DTS: 120, Data: []byte{0, 0, 1, 0xb3, 0x28, 0x01, 0xe0, 0x03}})
	if tr.Info().Width != 16 || tr.Info().FPS != 30 {
		t.Fatalf("已解析后不应更新: %+v", tr.Info())
	}
}
