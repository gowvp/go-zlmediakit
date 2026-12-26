package hls

import (
	"bytes"
	"context"
	"log/slog"
	"sync"
	"sync/atomic"

	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/record"
)

const (
	// m3u8Name 是索引文件名：保存目录/app/流名/hls.m3u8。
	m3u8Name = "hls.m3u8"
	// fmp4Name 和 initName 是 fMP4 播放器请求的独立索引和初始化段。
	fmp4Name = "hls.fmp4.m3u8"
	initName = "init.mp4"
	// savePathKey 是默认保存根目录所在的配置键，转协议选项里没有指定时用它。
	savePathKey = "protocol.hls_save_path"
)

// Recorder 是一路流的 HLS 输出：接收轨道和帧，封装成 TS 或 fMP4，按关键帧和时长切片写到磁盘，
// 同时在内存里维护 m3u8 供 HTTP 直接回复。实现 media.Output，由 Muxer 按各自的转协议选项创建。
// 所有状态由一把锁保护，帧输入、轨道重置和关闭都串行执行；观看人数的变化不经过这把锁。
type Recorder struct {
	env      *Env
	set      Settings
	tuple    media.MediaTuple
	savePath string // 转协议选项里的 hls_save_path 原值，可能为空
	demand   *media.Demand
	muxer    atomic.Pointer[media.Muxer]

	mu            sync.Mutex
	closed        bool
	writing       bool // 轨道就绪后才取得写入权，未取得前不能写文件或安排删除。
	deferredClear bool // 同名输出要等到取得写入权才能清理旧索引。
	mux           *mpegMuxer
	frag          *record.MP4Muxer
	buf           bytes.Buffer
	initialized   bool
	mk            *maker
	files         *fileSink
	media         *Media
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
	return e.recorder(tuple, opt, false)
}

// FMP4Factory 只在转协议选项启用 HLS-fMP4 时创建独立切片器，保留原 TS 索引。
func (s *Service) FMP4Factory() media.OutputFactory {
	return func(tuple media.MediaTuple, opt media.ProtocolOption) media.Output {
		return s.env.recorder(tuple, opt, true)
	}
}

// recorder 让两种封装各自维护索引、滑动窗口和读者，轨道输入仍然来自同一个推流。
func (e *Env) recorder(tuple media.MediaTuple, opt media.ProtocolOption, fmp4 bool) *Recorder {
	set := LoadSettings(e.Config.Snapshot())
	set.fmp4 = fmp4
	r := &Recorder{env: e, set: set, tuple: tuple, savePath: opt.HLSSavePath}
	r.demand = media.NewDemand(opt.HLSDemand && set.SegNumber != 0)
	r.media = newMedia(r, e.Registry, tuple, set.EnableVhost, e.Clock)
	r.files = newFileSink(e, set, tuple, r.indexPath(), r.segmentParams())
	r.files.onIndex = r.media.SetIndex
	r.files.onSegBytes = func(n int) { r.media.src.AddBytes(media.TrackVideo, uint64(n)) }
	r.files.onRecord = r.recordTs
	r.mk = newMaker(makerOptions{
		segDuration: set.SegDuration, segNumber: set.SegNumber, segDelay: set.SegDelay, segRetain: set.SegRetain,
		segKeep: set.SegKeep, fastRegister: set.FastRegister, programDateTime: set.ProgramDateTime, isFMP4: fmp4,
	}, r.files, e.now)
	if fmp4 {
		r.mk.opt.writeDASH = r.writeDASH
		r.frag = record.NewLiveFMP4Muxer(&r.buf, r.mk.inputData)
	} else {
		r.mux = newMPEGMuxer(r.mk.inputData)
	}
	r.deferredClear = opt.StreamReplace != ""
	if !r.deferredClear {
		e.writerMu.Lock()
		r.deferredClear = e.writers[r.media.src.URL()] != nil
		if !r.deferredClear {
			r.clearCache(true, false)
		}
		e.writerMu.Unlock()
	}
	return r
}

// indexPath 返回 m3u8 的磁盘路径：保存根目录下「app/流名/hls.m3u8」，开了虚拟主机时目录里多一层 vhost。
func (r *Recorder) indexPath() string {
	name := m3u8Name
	if r.set.fmp4 {
		name = fmp4Name
	}
	rel := r.tuple.App + "/" + r.tuple.Stream + "/" + name
	if r.set.EnableVhost {
		rel = r.tuple.ShortURL() + "/" + name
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
	if r.closed {
		return false
	}
	if r.frag != nil {
		if err := r.frag.AddTrack(t); err != nil {
			slog.Warn("添加 fMP4 轨道失败", "err", err)
			return false
		}
		if codec := dashCodec(t); codec != "" {
			if r.mk.opt.codecs != "" {
				r.mk.opt.codecs += ","
			}
			r.mk.opt.codecs += codec
		}
		r.mk.opt.haveVideo = r.frag.HaveVideo()
		return true
	}
	return r.mux.addTrack(t)
}

// startWriting 先确认写入权，再允许清理旧片、写初始化段和切片。调用方持有录制锁。
// 同一目标只接受先就绪的录制器，失败方只标记冲突，解包结束后再回收以免重入当前锁。
func (r *Recorder) startWriting() bool {
	if r.writing {
		return true
	}
	e, key := r.env, r.media.src.URL()
	e.writerMu.Lock()
	if e.writers == nil {
		e.writers = make(map[string]*Recorder)
	}
	t := r.media.src.Tuple()
	existing := e.Registry.Find(r.media.src.Schema(), t.Vhost, t.App, t.Stream)
	if e.writers[key] != nil || (existing != nil && existing != r.media.src) {
		e.writerMu.Unlock()
		r.closed = true
		r.media.detached.Store(true)
		r.media.close()
		if mx := r.muxer.Load(); mx != nil {
			if upstream, ok := mx.Origin().(interface{ HLSConflict() }); ok {
				upstream.HLSConflict()
			}
		}
		return false
	}
	e.writers[key] = r
	e.writerMu.Unlock()
	r.writing = true
	if r.deferredClear {
		r.clearCache(true, false)
	}
	return true
}

// AddTrackCompleted 在轨道就绪时先生成初始化段，确保索引不会指向一个尚不存在的文件。
func (r *Recorder) AddTrackCompleted() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || !r.startWriting() || r.frag == nil {
		return
	}
	r.initialized = false
	r.buf.Reset()
	if err := r.frag.InitSegment(); err != nil {
		slog.Warn("生成 fMP4 初始化段失败", "err", err)
		return
	}
	defer r.buf.Reset()
	path := r.files.prefix + "/" + initName
	r.files.reusePath(path)
	if err := writeFile(path, r.buf.Bytes()); err != nil {
		slog.Warn("保存 fMP4 初始化段失败", "err", err)
		return
	}
	if !r.mk.isLive() || r.mk.isKeep() {
		r.files.initSegment = bytes.Clone(r.buf.Bytes())
	}
	r.initialized = true
}

// InputFrame 输入一帧。开了 hls_demand 且没人观看时不处理；刚从「没人看」恢复时先清掉旧的切片和索引，
// 这样新观众看到的是现在的画面。
func (r *Recorder) InputFrame(f media.Frame) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || !r.startWriting() || !r.demand.Admit(r.dropStale) {
		return false
	}
	if r.frag != nil {
		if !r.initialized {
			return false
		}
		ok, err := r.frag.InputFrame(f)
		if err != nil {
			slog.Warn("写 fMP4 样本失败", "err", err)
			return false
		}
		return ok
	}
	return r.mux.inputFrame(f)
}

// dropStale 清掉旧的切片文件和内存里的索引，调用方持有 mu。
func (r *Recorder) dropStale() {
	r.clearCache(true, false)
	r.media.SetIndex("")
	if r.frag != nil {
		r.media.setDASH("")
	}
}

// ResetTracks 在轨道被重置（比如换了编码重新推流）时调用：当前切片收尾，换一个全新的封装上下文。
func (r *Recorder) ResetTracks() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	if r.frag != nil {
		r.flush()
		r.mk.flushLastSegment(false)
		r.mk.opt.codecs = ""
		r.mk.opt.haveVideo = false
		r.initialized = false
		r.frag = record.NewLiveFMP4Muxer(&r.buf, r.mk.inputData)
	} else {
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
	r.media.detached.Store(true)
	// 只有已经写入或直接生成过分片的录制器才收尾。空闲录制器不在关闭时争用写入权。
	if r.writing || r.mk.fileIndex != 0 {
		r.flush()
		r.clearCache(false, true)
		if !r.mk.isLive() || r.mk.isKeep() {
			r.files.saveCurrentDir()
		}
	}
	r.closed = true
	r.mu.Unlock()
	r.media.close()
	r.env.writerMu.Lock()
	if key := r.media.src.URL(); r.env.writers[key] == r {
		delete(r.env.writers, key)
	}
	r.env.writerMu.Unlock()
}

// flush 在切片收尾前送出合帧器里的最后一帧，两种封装都由调用方持锁。
func (r *Recorder) flush() {
	if r.frag == nil {
		r.mux.flush()
		return
	}
	if err := r.frag.Close(); err != nil {
		slog.Warn("关闭 fMP4 封装器失败", "err", err)
	}
}

// clearCache 给当前切片收尾并清空切片状态。直播时删除索引和所有还在的切片：immediately 为真立即删，
// 否则按 hls.deleteDelaySec 延迟删；点播和一直保留时只收尾，不删。调用方持有 mu。
func (r *Recorder) clearCache(immediately, eof bool) {
	r.mk.flushLastSegment(eof)
	if !r.mk.isLive() || r.mk.isKeep() {
		return
	}
	list := r.files.pendingFiles()
	if r.set.fmp4 && (eof || !r.initialized) {
		// deleteFiles 从最后一个文件的目录向上清理，初始化段必须排在日期子目录里的分片前。
		list = append([]string{r.files.prefix + "/" + initName}, list...)
	}
	r.files.removeFiles(list, immediately)
	r.mk.reset()
	r.files.reset()
}

// writeDASH 在切片收尾时同步落盘，片内刷新只更新内存。即使磁盘写失败也允许读取内存清单。
func (r *Recorder) writeDASH(text string, memoryOnly bool) {
	if !memoryOnly {
		path := r.files.prefix + "/" + dashName
		r.files.reusePath(path)
		if err := writeFile(path, []byte(text)); err != nil {
			slog.Warn("创建 DASH 清单失败", "path", path, "err", err)
		}
	}
	r.media.setDASH(text)
}

// recordTs 在一个切片完成后异步发 on_record_ts；回调要等对端响应，不能卡住出帧。
func (r *Recorder) recordTs(info hook.RecordInfo) {
	if h := r.env.Hooks; h != nil {
		go h.RecordTs(context.Background(), info)
	}
}
