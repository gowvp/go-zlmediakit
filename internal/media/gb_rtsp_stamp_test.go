package media

import "testing"

// gbTimestampOrigin 模拟可靠PS来源的独立资格，不影响真实旧修正器。
type gbTimestampOrigin struct {
	fakeOrigin
	allowed bool
}

// SupportsPSColdReplay 标记可靠 TCP PS 是否可使用首播历史。
func (o *gbTimestampOrigin) SupportsPSColdReplay() bool { return o.allowed }

// SupportsPSRTSPZeroStamp 标记 PS 时钟是否可安全用于 RTSP 零起点修正。
func (o *gbTimestampOrigin) SupportsPSRTSPZeroStamp() bool { return o.allowed }

// TestGBRTSPZeroStampBoundary 用真实旧修正器证明零值后首个AU被折叠，派生RTSP必须保留原增量。
func TestGBRTSPZeroStampBoundary(t *testing.T) {
	cases := []struct {
		name   string
		origin Origin
		mode   int
		raw    []uint64
		want   []uint64
	}{
		{"gb-zero", &gbTimestampOrigin{fakeOrigin: fakeOrigin{typ: OriginRTPPush}, allowed: true}, ModifyStampRelative, []uint64{0, 0, 40, 40, 80, 120}, []uint64{0, 0, 40, 40, 80, 120}},
		{"gb-nonzero", &gbTimestampOrigin{fakeOrigin: fakeOrigin{typ: OriginRTPPush}, allowed: true}, ModifyStampRelative, []uint64{1000, 1040, 1080}, []uint64{0, 40, 80}},
		{"gb-unreliable", &gbTimestampOrigin{fakeOrigin: fakeOrigin{typ: OriginRTPPush}}, ModifyStampRelative, []uint64{0, 40, 80}, []uint64{0, 0, 40}},
		{"rtmp-unchanged", &fakeOrigin{typ: OriginRTMPPush}, ModifyStampRelative, []uint64{0, 40, 80}, []uint64{0, 0, 40}},
		{"off", &gbTimestampOrigin{fakeOrigin: fakeOrigin{typ: OriginRTPPush}, allowed: true}, ModifyStampOff, []uint64{0, 40, 80}, []uint64{0, 40, 80}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opt := ProtocolOption{EnableRTSP: true, ModifyStamp: tc.mode}
			m := NewMuxer(MediaTuple{}, opt, nil, MuxerConfig{}, MuxerEvents{})
			defer m.Close()
			m.SetOrigin(tc.origin)
			m.stamps[0] = NewStamp()
			legacy := NewStamp()
			for i, dts := range tc.raw {
				f := Frame{Codec: CodecH264, DTS: dts, PTS: dts + 5}
				wantD, wantP := int64(dts), int64(dts+5)
				if tc.mode != ModifyStampOff {
					f = m.reviseStamp(f)
					wantD, wantP = legacy.Revise(int64(dts), int64(dts+5), false)
				}
				if f.DTS != uint64(wantD) || f.PTS != uint64(wantP) {
					t.Fatalf("非RTSP时间戳改变: %d/%d vs %d/%d", f.DTS, f.PTS, wantD, wantP)
				}
				out := f.RTSPFrame()
				if out.DTS != tc.want[i] || out.PTS != tc.want[i]+5 {
					t.Fatalf("raw=%d derived=%d/%d want %d/%d", dts, out.DTS, out.PTS, tc.want[i], tc.want[i]+5)
				}
			}
		})
	}
}

// TestGBRTSPStampTracksAndReset 验证视频与音频各取真实首间隔，重置重连不继承旧轨时戳。
func TestGBRTSPStampTracksAndReset(t *testing.T) {
	m := NewMuxer(MediaTuple{}, ProtocolOption{EnableRTSP: true, ModifyStamp: ModifyStampRelative}, nil, MuxerConfig{}, MuxerEvents{})
	defer m.Close()
	o := &gbTimestampOrigin{fakeOrigin: fakeOrigin{typ: OriginRTPPush}, allowed: true}
	m.SetOrigin(o)
	if m.gbRTSPStampOffset(0, 0, 0) != 0 || m.gbRTSPStampOffset(1, 0, 0) != 0 {
		t.Fatal("零起点不能提前偏移")
	}
	if m.gbRTSPStampOffset(0, 40, 0) != 40 || m.gbRTSPStampOffset(1, 128, 0) != 128 {
		t.Fatal("不同轨道原始间隔被混用")
	}
	// 旧修正器后续变化仍由它处理；派生时间轴保持已证实的原差值。
	if m.gbRTSPStampOffset(0, 80, 40) != 40 || m.gbRTSPStampOffset(1, 256, 128) != 128 {
		t.Fatal("丢失固定原始间隔")
	}
	o.allowed = false
	if m.gbRTSPStampOffset(0, 120, 80) != 40 || m.gbRTSPStampOffset(2, 0, 0) != 0 {
		t.Fatal("异常后已生效时轴回退或新增不可靠修正")
	}
	m.ResetTracks()
	o.allowed = true
	if m.gbRTSPStampOffset(0, 1000, 0) != 0 || m.gbRTSPStampOffset(0, 1040, 40) != 0 {
		t.Fatal("重连非零起点继承旧偏移")
	}
}

// TestGBRTSPStampUnambiguousOnly 拒绝无重合、非法大跳和倒序，确保真实时戳才是偏移依据。
func TestGBRTSPStampUnambiguousOnly(t *testing.T) {
	for _, pair := range [][2]uint64{{40, 40}, {301, 0}, {^uint64(0), 0}} {
		var s gbRTSPZeroStamp
		s.observe(0, 0)
		if s.observe(pair[0], pair[1]) != 0 {
			t.Fatalf("错误校正%v", pair)
		}
	}
	f := Frame{DTS: 80, PTS: 40, rtspOffset: 40}
	g := f.RTSPFrame()
	if g.DTS != 120 || g.PTS != 80 || g.RTSPFrame().DTS != 120 || f.DTS != 80 {
		t.Fatal("B帧PTS/DTS差值或原帧改变")
	}
}

// gbUDPStampOrigin 模拟不支持冷历史但具有合法零起始时钟的 UDP PS 来源。
type gbUDPStampOrigin struct {
	fakeOrigin
	valid bool
}

// SupportsPSColdReplay 确保 UDP 来源不使用冷历史。
func (o *gbUDPStampOrigin) SupportsPSColdReplay() bool { return false }

// SupportsPSRTSPZeroStamp 返回 UDP PS 时钟验证结果。
func (o *gbUDPStampOrigin) SupportsPSRTSPZeroStamp() bool { return o.valid }

// TestGBUDPZeroStampKeepsAudioSampleClock 验证 UDP PS 音频时间戳修正不启用冷历史。
func TestGBUDPZeroStampKeepsAudioSampleClock(t *testing.T) {
	m := NewMuxer(MediaTuple{}, ProtocolOption{EnableRTSP: true, ModifyStamp: ModifyStampRelative}, nil, MuxerConfig{}, MuxerEvents{})
	defer m.Close()
	o := &gbUDPStampOrigin{fakeOrigin: fakeOrigin{typ: OriginRTPPush}, valid: true}
	m.SetOrigin(o)
	m.stamps[1] = NewStamp()
	for _, raw := range []uint64{0, 128, 256, 384} {
		f := Frame{Codec: CodecG711A, Index: 1, DTS: raw, PTS: raw}
		revised := m.reviseStamp(f)
		out := revised.RTSPFrame()
		if out.DTS != raw || out.PTS != raw {
			t.Fatalf("raw=%d RTSP=%d/%d", raw, out.DTS, out.PTS)
		}
	}
	if o.SupportsPSColdReplay() {
		t.Fatal("UDP historical replay inadvertently enabled")
	}
}
