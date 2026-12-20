package media

import (
	"sync"
	"testing"
	"time"
)

// indexedAudio 通过独立的基本流编号区分同一编码，避免测试依赖 PS 解码器。
type indexedAudio struct {
	Track
	id int
}

// Index 让测试轨道暴露自己的编号，模拟已解析的 PS stream id。
func (a indexedAudio) Index() int { return a.id }

// indexedG711 创建立即就绪的真实音频轨，方便把等待过程限定在是否收到帧。
func indexedG711(t *testing.T, id int, c CodecID) indexedAudio {
	t.Helper()
	tr, err := NewG711Track(c, nil)
	if err != nil {
		t.Fatal(err)
	}
	return indexedAudio{tr, id}
}

// TestSinkIndexed 逐个检查同号、同类异号、超过容量以及换流后残留旧数据。
func TestSinkIndexed(t *testing.T) {
	for _, codec := range []CodecID{CodecG711A, CodecG711U} {
		t.Run(codec.Name(), func(t *testing.T) {
			s, r := newTestSink(t, testSinkConfig())
			a, b := indexedG711(t, 192, CodecG711A), indexedG711(t, 193, codec)
			if !s.AddTrack(a) || s.AddTrack(indexedG711(t, 192, CodecG711U)) || !s.AddTrack(b) || s.AddTrack(indexedG711(t, 194, codec)) {
				t.Fatal("重复索引和容量上限应分别检查")
			}
			if ok, err := s.InputFrame(Frame{Index: 194, Codec: codec}); ok || err != nil {
				t.Fatal("陌生帧不能命中已登记的轨道")
			}
			feedAll(t, s, []Frame{{Index: 192, Codec: CodecG711A, DTS: 10}, {Index: 192, Codec: CodecG711A, DTS: 30}})
			if s.AllTrackReady() || len(r.frames) != 0 {
				t.Fatal("缺第二条轨道的数据时应等待")
			}
			feedAll(t, s, []Frame{{Index: 193, Codec: codec, DTS: 1000}})
			if !s.AllTrackReady() || len(r.frames) != 3 || r.frames[0].Index != 193 || r.frames[1].Index != 192 || r.frames[2].DTS != 30 {
				t.Fatalf("回放帧顺序 %v", r.frames)
			}
			if a.Info().Frames != 4 || b.Info().Frames != 2 {
				t.Fatalf("缓存回放后的帧数 %d %d", a.Info().Frames, b.Info().Frames)
			}
			s.ResetTracks()
			if !s.AddTrack(indexedG711(t, 193, codec)) || !s.AddTrack(indexedG711(t, 192, codec)) {
				t.Fatal("重置后应能重用相同索引")
			}
			r.clk.advance(2 * time.Second)
			feedAll(t, s, []Frame{{Index: 193, Codec: codec, DTS: 5}})
			if got := s.Tracks(true); len(got) != 1 || got[0].(indexedAudio).id != 193 || len(r.frames) != 4 {
				t.Fatal("缺数据的旧轨没有退出")
			}
		})
	}
}

// TestSinkIndexedConcurrent 验证并发到达的同编码帧按各自索引发出，旧缓存不会串轨。
func TestSinkIndexedConcurrent(t *testing.T) {
	s, r := newTestSink(t, testSinkConfig())
	for _, id := range []int{192, 193} {
		if !s.AddTrack(indexedG711(t, id, CodecG711A)) {
			t.Fatal("添加轨道失败")
		}
	}
	var wg sync.WaitGroup
	for _, id := range []int{192, 193} {
		wg.Go(func() {
			for i := range 32 {
				f := Frame{Codec: CodecG711A, Index: id, DTS: uint64(i * 20), Data: []byte{byte(id)}}
				if ok, err := s.InputFrame(f); err != nil || !ok {
					t.Errorf("输入 %d 失败 %v", id, err)
					return
				}
			}
		})
	}
	wg.Wait()
	counts := map[int]int{}
	for _, f := range r.frames {
		if int(f.Data[0]) != f.Index {
			t.Fatalf("帧走错轨道 %+v", f)
		}
		counts[f.Index]++
	}
	if counts[192] != 32 || counts[193] != 32 {
		t.Fatalf("各轨道帧数 %v", counts)
	}
}
