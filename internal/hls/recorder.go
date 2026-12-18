package hls

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/media"
)

const (
	// m3u8Name 是索引文件名：保存目录/app/流名/hls.m3u8。
	m3u8Name = "hls.m3u8"
	// savePathKey 是默认保存根目录所在的配置键，转协议选项里没有指定时用它。
	savePathKey = "protocol.hls_save_path"
)

// Recorder 是一路流的 HLS 输出：接收轨道和帧，封装成 TS，按关键帧和时长切片写到磁盘，
// 同时在内存里维护 m3u8 供 HTTP 直接回复。实现 media.Output，由 Muxer 按 protocol.enable_hls 创建。
// 所有状态由一把锁保护，帧输入、轨道重置和关闭都串行执行；观看人数的变化不经过这把锁。
type Recorder struct {
	env      *Env
	set      Settings
	tuple    media.MediaTuple
	savePath string // 转协议选项里的 hls_save_path 原值，可能为空
	demand   *media.Demand
	muxer    atomic.Pointer[media.Muxer]

	mu     sync.Mutex
	closed bool
	mux    *mpegMuxer
	mk     *maker
	files  *fileSink
	media  *Media
}

// 编译期检查：Recorder 是 Muxer 能创建和挂载的输出。
var (
	_ media.Output        = (*Recorder)(nil)
	_ media.MuxerAttacher = (*Recorder)(nil)
)

// Factory 返回给 Muxer 登记的输出工厂：每路流按转协议选项创建一个 HLS 输出。
func (e *Env) Factory() media.OutputFactory {
	return func(tuple media.MediaTuple, opt media.ProtocolOption) media.Output {
		return e.newRecorder(tuple, opt)
	}
}

// newRecorder 创建一路流的 HLS 输出，并清掉上一次运行残留的索引文件（直播模式），
// 这样播放器不会读到旧流的 m3u8。
func (e *Env) newRecorder(tuple media.MediaTuple, opt media.ProtocolOption) *Recorder {
	set := LoadSettings(e.Config.Snapshot())
	r := &Recorder{env: e, set: set, tuple: tuple, savePath: opt.HLSSavePath}
	r.demand = media.NewDemand(opt.HLSDemand && set.SegNumber != 0)
	r.media = newMedia(r, e.Registry, tuple, set.EnableVhost, e.Clock)
	r.files = newFileSink(e, set, tuple, r.indexPath(), r.segmentParams())
	r.files.onIndex = r.media.SetIndex
	r.files.onSegBytes = func(n int) { r.media.src.AddBytes(media.TrackVideo, uint64(n)) }
	r.files.onRecord = r.recordTs
	r.mk = newMaker(makerOptions{
		segDuration: set.SegDuration, segNumber: set.SegNumber, segDelay: set.SegDelay, segRetain: set.SegRetain,
		segKeep: set.SegKeep, fastRegister: set.FastRegister, programDateTime: set.ProgramDateTime,
	}, r.files, e.now)
	r.mux = newMPEGMuxer(r.mk.inputData)
	r.clearCache(true, false)
	return r
}

// indexPath 返回 m3u8 的磁盘路径：保存根目录下「app/流名/hls.m3u8」，开了虚拟主机时目录里多一层 vhost。
func (r *Recorder) indexPath() string {
	rel := r.tuple.App + "/" + r.tuple.Stream + "/" + m3u8Name
	if r.set.EnableVhost {
		rel = r.tuple.ShortURL() + "/" + m3u8Name
	}
	root := r.savePath
	if root == "" {
		root = r.env.Config.Snapshot().Get(savePathKey)
	}
	return r.env.AbsolutePath(rel, root)
}

// segmentParams 返回附在 m3u8 里每个切片地址后面的参数：开了虚拟主机时是 vhost=虚拟主机名，否则没有。
func (r *Recorder) segmentParams() string {
	if r.set.EnableVhost {
		return vhostParam + "=" + r.tuple.Vhost
	}
	return ""
}

// AttachMuxer 记下所在的 Muxer，用来汇报观看人数的变化和查询来源。
func (r *Recorder) AttachMuxer(m *media.Muxer) { r.muxer.Store(m) }

// AddTrack 加入一条轨道，返回是否被接受（TS 不支持的编码会被拒绝）。
func (r *Recorder) AddTrack(t media.Track) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.closed && r.mux.addTrack(t)
}

// AddTrackCompleted 在全部轨道就绪后调用；HLS 不需要做什么，开始收到帧就开始切片。
func (r *Recorder) AddTrackCompleted() {}

// InputFrame 输入一帧。开了 hls_demand 且没人观看时不处理；刚从「没人看」恢复时先清掉旧的切片和索引，
// 这样新观众看到的是现在的画面。
func (r *Recorder) InputFrame(f media.Frame) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || !r.demand.Admit(r.dropStale) {
		return false
	}
	return r.mux.inputFrame(f)
}

// dropStale 清掉旧的切片文件和内存里的索引，调用方持有 mu。
func (r *Recorder) dropStale() {
	r.clearCache(true, false)
	r.media.SetIndex("")
}

// ResetTracks 在轨道被重置（比如换了编码重新推流）时调用：当前切片收尾，换一个全新的封装上下文。
func (r *Recorder) ResetTracks() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.closed {
		r.mux.resetTracks()
	}
}

// ReaderCount 返回通过 Cookie 观看 hls 的人数。
func (r *Recorder) ReaderCount() int { return r.media.src.ReaderCount() }

// IsEnabled 返回现在是否需要数据：开了 hls_demand 且没人观看时为假，但还有旧缓存要清时仍为真，好让下一帧触发清理。
func (r *Recorder) IsEnabled() bool { return r.demand.Enabled() }

// onReaderChanged 在 hls 观看人数变化时调用：先决定要不要继续生成，再通知 Muxer 重新汇总各协议的观看人数。
func (r *Recorder) onReaderChanged(size int) {
	r.demand.OnReaderChanged(size)
	if mx := r.muxer.Load(); mx != nil {
		mx.OnReaderChanged(nil, size)
	}
}

// Close 结束 HLS 输出：先把封装器里剩下的最后一个访问单元写出，再给最后一个切片收尾（索引带 ENDLIST），
// 直播的文件在 hls.deleteDelaySec 之后删除（点播和一直保留的保留，并写出当前目录的 vod.m3u8），最后注销 hls 流。
func (r *Recorder) Close() {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.mux.flush()
	r.clearCache(false, true)
	if !r.mk.isLive() || r.mk.isKeep() {
		r.files.saveCurrentDir()
	}
	r.closed = true
	r.mu.Unlock()
	r.media.close()
}

// clearCache 给当前切片收尾并清空切片状态。直播时删除索引和所有还在的切片：immediately 为真立即删，
// 否则按 hls.deleteDelaySec 延迟删；点播和一直保留时只收尾，不删。调用方持有 mu。
func (r *Recorder) clearCache(immediately, eof bool) {
	r.mk.flushLastSegment(eof)
	if !r.mk.isLive() || r.mk.isKeep() {
		return
	}
	r.files.removeFiles(r.files.pendingFiles(), immediately)
	r.mk.reset()
	r.files.reset()
}

// recordTs 在一个切片完成后异步发 on_record_ts；回调要等对端响应，不能卡住出帧。
func (r *Recorder) recordTs(info hook.RecordInfo) {
	if h := r.env.Hooks; h != nil {
		go h.RecordTs(context.Background(), info)
	}
}
