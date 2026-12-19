package rtmpmedia

import (
	"sync"
	"testing"

	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// byteTally 按轨道类型累计 AddBytes 收到的字节数，用来检查统计出口。
type byteTally struct {
	mu sync.Mutex
	n  map[media.TrackType]uint64
}

// AddBytes 累计字节数，满足 ByteCounter。
func (b *byteTally) AddBytes(t media.TrackType, n uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.n == nil {
		b.n = map[media.TrackType]uint64{}
	}
	b.n[t] += n
}

// total 返回某一类轨道累计的字节数。
func (b *byteTally) total(t media.TrackType) uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.n[t]
}

// writeH264AAC 按「元数据、视频配置、音频配置、关键帧、音频帧、视频帧」的顺序写入一路 H264+AAC，返回各类媒体包的载荷总长。
func writeH264AAC(t *testing.T, s *Stream) (video, audio uint64) {
	t.Helper()
	if err := s.SetMetaData(wireMeta()); err != nil {
		t.Fatal(err)
	}
	packets := []*rtmp.Packet{
		{Type: w.TypeVideo, Payload: w.H264Config()},
		{Type: w.TypeAudio, Payload: w.AACConfig()},
		{Type: w.TypeVideo, Payload: w.H264Key()},
		{Type: w.TypeAudio, Payload: w.AACFrame()},
		{Type: w.TypeVideo, Payload: w.H264Inter()},
	}
	for _, p := range packets {
		if err := s.WritePacket(p); err != nil {
			t.Fatal(err)
		}
		if p.Type == w.TypeVideo {
			video += uint64(len(p.Payload))
		} else {
			audio += uint64(len(p.Payload))
		}
	}
	return video, audio
}

// TestStream_byteCounterDirect 直通模式下，统计出口按推流端原始包的载荷长度累计，配置包也算（官方 RtmpMediaSource::onWrite 的位置）。
func TestStream_byteCounterDirect(t *testing.T) {
	t.Parallel()
	cfg := Config{DirectProxy: true, ContinuePushMS: 1000}
	s := newStream(NewRegistry(cfg), "live/count_direct", cfg)
	tally := &byteTally{}
	s.SetByteCounter(tally)
	video, audio := writeH264AAC(t, s)
	if got := tally.total(media.TrackVideo); got != video {
		t.Fatalf("视频字节数 = %d，期望 %d", got, video)
	}
	if got := tally.total(media.TrackAudio); got != audio {
		t.Fatalf("音频字节数 = %d，期望 %d", got, audio)
	}
	if got := tally.total(media.TrackInvalid); got != 0 {
		t.Fatalf("不应统计到无效轨道类型，得到 %d", got)
	}
}

// TestStream_byteCounterRemux 重新封装模式下，统计的是复用器输出的包，音视频两路都要有数；没接统计出口时照常工作。
func TestStream_byteCounterRemux(t *testing.T) {
	t.Parallel()
	cfg := Config{DirectProxy: false, Enhanced: true, ContinuePushMS: 1000}
	s := newStream(NewRegistry(cfg), "live/count_remux", cfg)
	tally := &byteTally{}
	s.SetByteCounter(tally)
	writeH264AAC(t, s)
	if tally.total(media.TrackVideo) == 0 || tally.total(media.TrackAudio) == 0 {
		t.Fatalf("重新封装后音视频都应有流量: video=%d audio=%d", tally.total(media.TrackVideo), tally.total(media.TrackAudio))
	}

	plain := newStream(NewRegistry(cfg), "live/count_none", cfg)
	writeH264AAC(t, plain)
}

// TestSourceByteLifetime 用动态载荷核对首次登记、续推与重新建流，防止把一次输入的字节数当作固定补偿。
func TestSourceByteLifetime(t *testing.T) {
	reg, mr := newMediaRegistry(testConfig())
	observe := func() *media.Source { return mr.Find(media.SchemaRTMP, testVhost, "live", "size") }
	pub := publishN(t, reg, "size", 1)[0]
	video, audio := writeH264AAC(t, pub.(*Publisher).stream)
	first := video + audio
	src := observe()
	if src == nil {
		t.Fatal("首次登记失败")
	}
	if got := src.TotalBytes(media.TrackInvalid); got != first {
		t.Errorf("首次登记后累计 %d，期望 %d", got, first)
	}
	pub.Stop(testConfig().MaxStreamWait)
	next := publishN(t, reg, "size", 1)[0]
	meta := wireMeta()
	meta["extra"] = "续推-附加字段"
	if err := next.SetMetaData(meta); err != nil {
		t.Fatal(err)
	}
	titled, err := withTitle(meta)
	if err != nil {
		t.Fatal(err)
	}
	want := first + uint64(len(rtmp.EncodeAMF0("onMetaData", titled)))
	if observe() != src || src.TotalBytes(media.TrackInvalid) != want {
		t.Errorf("接管后累计 %d，期望 %d", src.TotalBytes(media.TrackInvalid), want)
	}
	if !src.Close(true) {
		t.Fatal("强制关闭失败")
	}
	fresh := publishN(t, reg, "size", 1)[0]
	defer fresh.Stop(0)
	feed(t, fresh)
	if got := observe(); got == nil || got == src || got.TotalBytes(media.TrackInvalid) != first {
		t.Fatal("重新发布应独立计数")
	}
}
