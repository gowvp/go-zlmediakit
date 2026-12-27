package rtmpmedia

import (
	"path/filepath"
	"testing"

	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// TestConfigEnhanced 在一份配置上做两次反向切换，每轮用实际 H265 轨道创建复用器。
// 三个新输出各自核对序列头，不能把元数据变动当成编码封装已经切换。
func TestConfigEnhanced(t *testing.T) {
	cfg := config.New()
	path := filepath.Join(t.TempDir(), "config.ini")
	for _, flag := range []string{"0", "1", "0"} {
		if n, err := cfg.Update(map[string]string{"rtmp.enhanced": flag}, nil, path); err != nil || n != 1 {
			t.Fatal(n, err)
		}
		var packets []*rtmp.Packet
		m := NewMuxer(ConfigFrom(cfg.Snapshot()), func(p *rtmp.Packet) { packets = append(packets, p) })
		track := media.NewH265Track(w.H265VPS(), w.H265SPS(), w.H265PPS(), nil)
		m.OnTrack(track)
		m.OnTracksDone()
		if len(packets) != 1 {
			t.Fatalf("开关 %s，序列头数量 %d", flag, len(packets))
		}
		checkSequenceHeader(t, track, flag == "1", packets[0])
	}
}
