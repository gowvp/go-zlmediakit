package rtp

import (
	"bytes"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// TestMP2VFrameBoundary 区分省略 marker 和最后一片丢失，只有序号连续时才可以补交上一帧。
func TestMP2VFrameBoundary(t *testing.T) {
	for _, tc := range []struct {
		name     string
		loseTail bool
	}{{"missingMarker", false}, {"missingTail", true}} {
		t.Run(tc.name, func(t *testing.T) {
			var d MP2VDecoder
			m := testMaker(t, 1400, 90000)
			key := []byte{0, 0, 1, 0, 0, 8, 1}
			first := m.Make(media.TrackVideo, append([]byte{0, 0, 1, 0}, key...), false, 100)
			if frames := d.Input(first); len(frames) != 0 {
				t.Fatalf("首片提前出帧 %v", frames)
			}
			if tc.loseTail {
				// 推进发送端的序号，但不把帧尾交给接收端。
				m.Make(media.TrackVideo, []byte{0, 0, 1, 0, 2}, true, 100)
			}
			next := m.Make(media.TrackVideo, []byte{0, 0, 2, 0, 0, 0, 1, 0, 0, 16}, true, 140)
			got := d.Input(next)
			if tc.loseTail {
				if len(got) != 0 {
					t.Fatalf("丢失末片后仍输出 %d 帧", len(got))
				}
			} else if len(got) != 2 || got[0].PTS != 100 || got[1].PTS != 140 || !bytes.Equal(got[0].Data, key) {
				t.Fatalf("序号连续时未按时间戳分帧 %+v", got)
			}
			again := m.Make(media.TrackVideo, append([]byte{0, 0, 1, 0}, key...), true, 180)
			if frames := d.Input(again); len(frames) != 1 || !frames[0].IsKey() || frames[0].PTS != 180 {
				t.Fatalf("关键帧未恢复 %+v", frames)
			}
		})
	}
}
