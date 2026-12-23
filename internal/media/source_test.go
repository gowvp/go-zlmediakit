package media

import (
	"sync"
	"testing"
	"time"
)

// fakeOrigin 是测试用的来源，实现了全部可选能力，并记录被调用的情况。
type fakeOrigin struct {
	typ        OriginType
	url        string
	sock       *SockInfo
	closed     int
	total      int
	tracks     []Track
	recording  map[RecordKind]bool
	registered []bool
	readerSeen []int
}

// Type 返回来源类型。
func (o *fakeOrigin) Type() OriginType { return o.typ }

// URL 返回来源地址。
func (o *fakeOrigin) URL() string { return o.url }

// Sock 返回连接信息。
func (o *fakeOrigin) Sock() *SockInfo { return o.sock }

// Close 记录关闭次数。
func (o *fakeOrigin) Close() bool { o.closed++; return true }

// Seek 只有拖到 100 才算成功。
func (o *fakeOrigin) Seek(s uint32) bool { return s == 100 }

// Pause 原样返回暂停参数。
func (o *fakeOrigin) Pause(p bool) bool { return p }

// SetSpeed 只有 2 倍速算成功。
func (o *fakeOrigin) SetSpeed(f float32) bool {
	return f == 2
}

// TotalReaders 返回预设的总观看数。
func (o *fakeOrigin) TotalReaders() int { return o.total }

// LossRate 视频返回 0.5，其余 -1。
func (o *fakeOrigin) LossRate(t TrackType) float32 {
	if t == TrackVideo {
		return 0.5
	}
	return -1
}

// Tracks 按 ready 过滤轨道。
func (o *fakeOrigin) Tracks(ready bool) []Track {
	var out []Track
	for _, t := range o.tracks {
		if !ready || t.Ready() {
			out = append(out, t)
		}
	}
	return out
}

// IsRecording 返回预设的录制状态。
func (o *fakeOrigin) IsRecording(k RecordKind) bool { return o.recording[k] }

// OnRegist 记录注册、注销通知。
func (o *fakeOrigin) OnRegist(_ *Source, regist bool) {
	o.registered = append(o.registered, regist)
}

// OnReaderChanged 记录人数变化通知。
func (o *fakeOrigin) OnReaderChanged(_ *Source, size int) { o.readerSeen = append(o.readerSeen, size) }

// TestOriginTypeString originType 的文字和官方一致，超出范围是 unknown。
func TestOriginTypeString(t *testing.T) {
	want := []string{"unknown", "rtmp_push", "rtsp_push", "rtp_push", "pull", "ffmpeg_pull", "mp4_vod", "device_chn", "rtc_push", "srt_push"}
	for i, w := range want {
		if got := OriginType(i).String(); got != w {
			t.Errorf("%d = %q, want %q", i, got, w)
		}
	}
	if OriginType(10).String() != "unknown" || OriginType(255).String() != "unknown" {
		t.Error("超出范围应是 unknown")
	}
}

// TestSourceDefaultsWithoutOrigin 没有来源时全部用官方默认值：类型 unknown、地址回退成自己的、拖动暂停倍速关闭都是 false、丢包率 -1。
func TestSourceDefaultsWithoutOrigin(t *testing.T) {
	s := NewSource(SchemaRTMP, MediaTuple{Vhost: "v", App: "live", Stream: "a"}, false, nil)
	if s.Tuple().Vhost != DefaultVhost {
		t.Errorf("关闭虚拟主机时 vhost 应是默认，实际 %q", s.Tuple().Vhost)
	}
	if s.OriginType() != OriginUnknown || s.OriginURL() != "rtmp://__defaultVhost__/live/a" || s.OriginSock() != nil {
		t.Error("没有来源时的类型、地址、连接信息不对")
	}
	if s.Seek(1) || s.Pause(true) || s.SetSpeed(2) || s.Close(true) || s.IsRecording(RecordMP4) {
		t.Error("没有来源时这些操作都应返回 false")
	}
	if s.LossRate(TrackVideo) != -1 || s.Tracks(false) != nil {
		t.Error("没有来源时丢包率应是 -1、轨道为空")
	}
	if s.TotalReaderCount() != 0 {
		t.Error("没有来源时总观看数用本协议的人数")
	}
}

// TestSourceVhostEnabled 开启虚拟主机时保留 vhost，vhost 为空仍用默认。
func TestSourceVhostEnabled(t *testing.T) {
	if got := NewSource(SchemaRTMP, MediaTuple{Vhost: "v"}, true, nil).Tuple().Vhost; got != "v" {
		t.Errorf("got %q", got)
	}
	if got := NewSource(SchemaRTMP, MediaTuple{}, true, nil).Tuple().Vhost; got != DefaultVhost {
		t.Errorf("got %q", got)
	}
}

// TestSourceWithOrigin 来源的各项能力被转发；来源地址为空时回退成流自己的地址。
func TestSourceWithOrigin(t *testing.T) {
	o := &fakeOrigin{typ: OriginRTMPPush, url: "rtmp://src/x", sock: &SockInfo{PeerIP: "1.1.1.1"}, total: 5}
	s := newTestSource(SchemaRTMP, "a")
	s.SetOrigin(o)
	if s.OriginType() != OriginRTMPPush || s.OriginURL() != "rtmp://src/x" || s.OriginSock().PeerIP != "1.1.1.1" {
		t.Error("来源信息没转发")
	}
	if !s.Seek(100) || s.Seek(1) || !s.Pause(true) || !s.SetSpeed(2) || s.SetSpeed(3) {
		t.Error("拖动、暂停、倍速没转发")
	}
	if s.LossRate(TrackVideo) != 0.5 || s.LossRate(TrackAudio) != -1 {
		t.Error("丢包率没转发")
	}
	o.url = ""
	if s.OriginURL() != s.URL() {
		t.Error("来源地址为空应回退")
	}
	if s.TotalReaderCount() != 5 {
		t.Error("总观看数应来自来源")
	}
}

// TestSourceClose 有人观看且非强制时不关闭；强制或无人观看时才调用来源的关闭；重复关闭每次都转发。
func TestSourceClose(t *testing.T) {
	o := &fakeOrigin{total: 1}
	s := newTestSource(SchemaRTMP, "a")
	s.SetOrigin(o)
	if s.Close(false) || o.closed != 0 {
		t.Fatal("有人观看时非强制关闭不应生效")
	}
	if !s.Close(true) || o.closed != 1 {
		t.Fatal("强制关闭应生效")
	}
	o.total = 0
	if !s.Close(false) || !s.Close(false) || o.closed != 3 {
		t.Fatalf("无人观看时应关闭，closed=%d", o.closed)
	}
}

// TestSourceReaders 观看人数增减，不会减成负数，并通知来源；并发增减最终回到 0（配合 -race）。
func TestSourceReaders(t *testing.T) {
	o := &fakeOrigin{}
	s := newTestSource(SchemaRTMP, "a")
	s.SetOrigin(o)
	if s.RemoveReader() != 0 {
		t.Error("人数 0 时再减应保持 0")
	}
	if s.AddReader() != 1 || s.AddReader() != 2 || s.RemoveReader() != 1 {
		t.Error("增减不对")
	}
	if len(o.readerSeen) != 4 || o.readerSeen[2] != 2 {
		t.Errorf("通知序列 %v", o.readerSeen)
	}
	var wg sync.WaitGroup
	s2 := newTestSource(SchemaRTMP, "b")
	for range 20 {
		wg.Go(func() {
			s2.AddReader()
			s2.RemoveReader()
		})
	}
	wg.Wait()
	if s2.ReaderCount() != 0 {
		t.Errorf("并发后人数 = %d", s2.ReaderCount())
	}
}

// TestSourceOwnership 所有权同一时刻只有一个持有者，释放后可再次获得，重复释放无副作用。
func TestSourceOwnership(t *testing.T) {
	s := newTestSource(SchemaRTMP, "a")
	rel := s.Ownership()
	if rel == nil || s.Ownership() != nil {
		t.Fatal("第一个应拿到，第二个应拿不到")
	}
	rel()
	rel()
	rel2 := s.Ownership()
	if rel2 == nil {
		t.Fatal("释放后应能再次获得")
	}
	rel() // 旧的释放函数不能释放新持有者的所有权
	if s.Ownership() != nil {
		t.Error("旧释放函数不应影响新持有者")
	}
	rel2()
}

// TestSourceRegistObserver 来源在注册、注销时先于全局事件被通知。
func TestSourceRegistObserver(t *testing.T) {
	r := newTestRegistry(false, 0)
	o := &fakeOrigin{}
	s := newTestSource(SchemaRTMP, "a")
	s.SetOrigin(o)
	var order []string
	r.Changed.Subscribe(func(e ChangedEvent) {
		if len(o.registered) == 0 {
			t.Error("全局事件应晚于来源通知")
		}
		order = append(order, map[bool]string{true: "reg", false: "unreg"}[e.Regist])
	})
	if err := r.Register(s); err != nil {
		t.Fatal(err)
	}
	s.Unregister()
	if len(o.registered) != 2 || !o.registered[0] || o.registered[1] || len(order) != 2 {
		t.Errorf("通知序列 %v / %v", o.registered, order)
	}
}

// TestSourceAliveAndStamp 存活秒数用单调时钟算：时钟前进几秒就是几秒，向后拨不会出现负数。
func TestSourceAliveAndStamp(t *testing.T) {
	clk := newFakeClock()
	s := NewSource(SchemaRTMP, MediaTuple{App: "a", Stream: "b"}, false, clk.now)
	if s.CreateStamp() != 1700000000 {
		t.Error("创建时间不对")
	}
	if s.AliveSecond() != 0 {
		t.Error("刚创建应是 0 秒")
	}
	clk.advance(3500 * time.Millisecond)
	if s.AliveSecond() != 3 {
		t.Errorf("alive = %d", s.AliveSecond())
	}
}

// TestBytesSpeed 码率隔 1 秒才重新算，之前返回上次结果；累计超过 1MB 提前算；总字节数一直累加。
func TestBytesSpeed(t *testing.T) {
	clk := newFakeClock()
	b := NewBytesSpeed(clk.now)
	b.Add(1000)
	if b.Speed() != 0 {
		t.Error("不到 1 秒应返回上次结果 0")
	}
	clk.advance(2 * time.Second)
	if got := b.Speed(); got != 500 {
		t.Errorf("speed = %d, want 500", got)
	}
	clk.advance(500 * time.Millisecond)
	b.Add(1024*1024 + 1)
	if got := b.Speed(); got != (1024*1024+1)*1000/500 {
		t.Errorf("超过 1MB 应提前计算，实际 %d", got)
	}
	if b.Total() != 1000+1024*1024+1 {
		t.Errorf("total = %d", b.Total())
	}
	if NewBytesSpeed(nil).Speed() != 0 {
		t.Error("默认时钟的新统计器码率应为 0")
	}
}

// TestSourceBytes 视频、音频分别统计，不指定类型时是两者之和，未知类型的字节不记。
func TestSourceBytes(t *testing.T) {
	s := newTestSource(SchemaRTMP, "a")
	s.AddBytes(TrackVideo, 100)
	s.AddBytes(TrackAudio, 20)
	s.AddBytes(TrackInvalid, 999)
	if s.TotalBytes(TrackVideo) != 100 || s.TotalBytes(TrackAudio) != 20 || s.TotalBytes(TrackInvalid) != 120 {
		t.Errorf("总字节数不对: %d %d %d", s.TotalBytes(TrackVideo), s.TotalBytes(TrackAudio), s.TotalBytes(TrackInvalid))
	}
	if s.BytesSpeed(TrackVideo)+s.BytesSpeed(TrackAudio) != s.BytesSpeed(TrackInvalid) {
		t.Error("总码率应是两者之和")
	}
}

// snapshotOrigin 在 fakeOrigin 的基础上声明注册通知可以在事件里立刻生成。
type snapshotOrigin struct{ fakeOrigin }

// SnapshotOnChange 声明可以在事件里立刻读状态。
func (o *snapshotOrigin) SnapshotOnChange() bool { return true }

// TestSourceSnapshotOnChange 只有声明过的来源才允许在事件里立刻生成通知内容，没有来源或普通来源都不允许。
func TestSourceSnapshotOnChange(t *testing.T) {
	s := newTestSource(SchemaRTMP, "a")
	if s.SnapshotOnChange() {
		t.Error("没有来源不该允许")
	}
	s.SetOrigin(&fakeOrigin{})
	if s.SnapshotOnChange() {
		t.Error("没声明的来源不该允许")
	}
	s.SetOrigin(&snapshotOrigin{})
	if !s.SnapshotOnChange() {
		t.Error("声明过的来源应当允许")
	}
}
