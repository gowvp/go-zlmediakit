package media

import (
	"testing"
	"time"
)

// coldRTSPPSOrigin 验证真实PS来源提供的可靠历史资格边界。
type coldRTSPPSOrigin struct {
	fakeOrigin
	allowed bool
}

// CanReplayPSRTSPHistory 返回已持续收流且完整的独立判定。
func (o *coldRTSPPSOrigin) CanReplayPSRTSPHistory() bool { return o.allowed }

// TestRTSPColdHistory 验证仅已有完整历史且可信来源的按需冷读者重放。
// 允许超长：保留真实GOP写入、首次订阅与后续订阅的完整顺序对照，避免拆分共享生命周期。
func TestRTSPColdHistory(t *testing.T) {
	cases := []struct {
		name       string
		origin     Origin
		want       bool
		invalidate bool
		partial    bool
	}{
		{"rtmp-unchanged", &fakeOrigin{typ: OriginRTMPPush}, false, false, false},
		{"ps", &coldRTSPPSOrigin{fakeOrigin: fakeOrigin{typ: OriginRTPPush}, allowed: true}, true, false, false},
		{"ps-invalid", &coldRTSPPSOrigin{fakeOrigin: fakeOrigin{typ: OriginRTPPush}}, false, false, false},
		{"unknown", &fakeOrigin{typ: OriginRTSPPush}, false, false, false},
		{"invalid-history", &coldRTSPPSOrigin{fakeOrigin: fakeOrigin{typ: OriginRTPPush}, allowed: true}, false, true, false},
		{"partial-idr", &coldRTSPPSOrigin{fakeOrigin: fakeOrigin{typ: OriginRTPPush}, allowed: true}, false, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opt := allOptions()
			opt.MaxTrack = 1
			opt.EnableAudio = false
			opt.RTSPDemand = true
			r := newRig(t, opt, nil)
			defer r.m.Close()
			r.m.SetOrigin(tc.origin)
			r.addTracks(t, CodecH264)
			frames := h264Config(t)
			seen := false
			for _, f := range frames {
				if seen && f.Decodable() && f.DTS != 0 && tc.partial {
					break
				}
				feedAll(t, r.m.Sink(), []Frame{f})
				if seen && f.Decodable() {
					break
				}
				seen = seen || f.IsRandomAccess()
			}
			if r.m.ring.Load() == nil || len(r.m.ring.Load().Cached()) == 0 {
				t.Fatal("测试未建立父历史")
			}
			if tc.invalidate {
				r.m.InvalidateFrameHistory()
			}
			// 同一来源两次冷订阅，验证关闭后不会产生旧队列或重复读者。
			for range 2 {
				sub := r.m.SubscribeLive(SchemaRTSP)
				if got := sub.ReplayLen() > 0; got != tc.want {
					sub.Close()
					t.Fatalf("cold replay=%v want %v; history=%d", got, tc.want, len(r.m.ring.Load().Cached()))
				}
				if tc.want {
					var key bool
					for range sub.ReplayLen() {
						select {
						case it := <-sub.C():
							key = key || it.Data.Value().IsRandomAccess()
						case <-time.After(time.Second):
							t.Fatal("历史断流")
						}
					}
					if !key {
						t.Fatal("回放不含真实IDR")
					}
				}
				sub.Close()
				if r.m.ring.Load().Readers() != 0 {
					t.Fatal("读者未释放")
				}
			}
		})
	}
}

// TestRTSPColdHistoryRejectsUnsafeGOP 验证实际父GOP复制中的参数集变化和错位切片不会取得冷回放资格。
// 允许超长：完整列举会造成首图不可靠的真实媒体边界并复用同一轨道配置。
func TestRTSPColdHistoryRejectsUnsafeGOP(t *testing.T) {
	opt := allOptions()
	opt.MaxTrack = 1
	opt.EnableAudio = false
	r := newRig(t, opt, nil)
	defer r.m.Close()
	r.addTracks(t, CodecH264)
	seen := false
	for _, f := range h264Config(t) {
		feedAll(t, r.m.Sink(), []Frame{f})
		if seen && f.Decodable() {
			break
		}
		seen = seen || f.IsRandomAccess()
	}
	items := r.m.ring.Load().Cached()
	tracks := r.m.Tracks(false)
	if !validRTSPColdHistory(items, tracks) {
		t.Fatal("测试未建立可验证完整GOP")
	}
	for i, it := range items {
		f := it.Data.Value()
		if !f.IsConfig() {
			continue
		}
		f.Data = append([]byte(nil), f.Data...)
		f.Data[len(f.Data)-1] ^= 1
		items[i].Data = FrameRef{frame: &f}
		if validRTSPColdHistory(items, tracks) {
			t.Fatal("配置变化仍允许重放")
		}
		break
	}
	items = r.m.ring.Load().Cached()
	for i, it := range items {
		f := it.Data.Value()
		if f.IsRandomAccess() {
			tail := Frame{Codec: CodecH264, DTS: f.DTS, PTS: f.PTS, Prefix: 0, Data: []byte{0x65, 0x40, 0x01}}
			items[i].Data = FrameRef{frame: &tail}
			break
		}
	}
	if validRTSPColdHistory(items, tracks) {
		t.Fatal("非首切片伪装完整IDR")
	}
}

// TestRTSPColdHistoryRejectsSameTimestampPictures 验证真实首切片不能在同一RTP时戳混合两张图像。
func TestRTSPColdHistoryRejectsSameTimestampPictures(t *testing.T) {
	opt := allOptions()
	opt.MaxTrack = 1
	opt.EnableAudio = false
	r := newRig(t, opt, nil)
	defer r.m.Close()
	r.addTracks(t, CodecH264)
	seen := false
	for _, f := range h264Config(t) {
		feedAll(t, r.m.Sink(), []Frame{f})
		if seen && f.Decodable() {
			break
		}
		seen = seen || f.IsRandomAccess()
	}
	items := r.m.ring.Load().Cached()
	tracks := r.m.Tracks(false)
	if !validRTSPColdHistory(items, tracks) {
		t.Fatal("测试未建立可验证GOP")
	}
	var stamp Frame
	seen = false
	for i, it := range items {
		f := it.Data.Value()
		if f.IsRandomAccess() {
			stamp = f
			seen = true
			continue
		}
		if seen && f.Decodable() {
			f.DTS, f.PTS = stamp.DTS, stamp.PTS
			items[i].Data = FrameRef{frame: &f}
			break
		}
	}
	if validRTSPColdHistory(items, tracks) {
		t.Fatal("两张同时间戳图像不应伪装完整IDR")
	}
}
