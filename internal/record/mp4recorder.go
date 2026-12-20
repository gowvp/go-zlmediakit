package record

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/media"
)

const (
	// recordNameAttempts 限制单帧尝试的文件名数量，避免大量重名文件长时间占用推流线程。
	recordNameAttempts = 10
	// keyMP4MaxSecond 是单个 MP4 文件的默认最长时长（秒）的配置键，startRecord 的 max_second 为 0 时用它。
	keyMP4MaxSecond = "protocol.mp4_max_second"
	// keyFastStart 是「写完后把 moov 挪到文件开头」开关的配置键。
	keyFastStart = "record.fastStart"
	// keyEnableFMP4 控制录像是否使用带独立媒体分片的单个 MP4 文件。
	keyEnableFMP4 = "record.enableFmp4"
	// minFileSize 是录像文件的最小字节数：小于它说明里面没有有效内容，删掉且不通知。
	minFileSize = 1024
	// tmpPrefix 是正在写的临时文件名前缀，写完才改成正式文件名，避免被当成完整录像访问。
	tmpPrefix = "."
	// dirMode 是自动创建的录像目录权限。
	dirMode = 0o755
	// msPerSecond 把秒折算成毫秒。
	msPerSecond = 1000
)

// Hooks 是录像用到的回调：一个 MP4 文件完成时通知。由 hook.Client 实现；测试里换成假的。
// 方法会同步等待对端响应，所以只在单独的 goroutine 里调用。
type Hooks interface {
	RecordMp4(ctx context.Context, info hook.RecordInfo)
}

// Env 是 MP4 录像输出用到的外部对象，由 main（或测试）创建后传入。
type Env struct {
	// Config 是配置中心，必填。
	Config *config.Config
	// Hooks 为空时不发 on_record_mp4。
	Hooks Hooks
	// AbsolutePath 把相对路径接在根目录后面得到绝对路径，必填。
	AbsolutePath AbsolutePathFunc
	// Clock 为空时用系统时钟；测试传入假时钟。
	Clock func() time.Time
}

// now 返回当前时间。
func (e *Env) now() time.Time {
	if e.Clock != nil {
		return e.Clock()
	}
	return time.Now()
}

// Factory 返回给 Muxer 登记的输出工厂：每路流按转协议选项创建一个 MP4 录像输出。
func (e *Env) Factory() media.OutputFactory {
	return func(tuple media.MediaTuple, opt media.ProtocolOption) media.Output {
		return e.newRecorder(tuple, opt)
	}
}

// mp4Settings 是创建录像输出时读一次的配置，运行中不再变化（和官方一致）。
type mp4Settings struct {
	folder    string // 录像目录，以 / 结尾
	appName   string // record.appName，拼进 url
	maxSecond uint64 // 单个文件最长时长（秒）
}

// newRecorder 创建一路流的 MP4 录像输出：目录、最长时长在创建时定下来。
func (e *Env) newRecorder(tuple media.MediaTuple, opt media.ProtocolOption) *MP4Recorder {
	snap := e.Config.Snapshot()
	set := mp4Settings{
		folder:    MP4Dir(snap, e.AbsolutePath, tuple, opt.MP4SavePath),
		appName:   snap.Get(keyAppName),
		maxSecond: opt.MP4MaxSecond,
	}
	if set.maxSecond == 0 {
		set.maxSecond = snap.Uint64(keyMP4MaxSecond)
	}
	return &MP4Recorder{env: e, set: set, tuple: tuple, delta: map[media.TrackType]*media.DeltaStamp{}}
}

// MP4Recorder 是一路流的 MP4 录像输出，实现 media.Output。轨道和帧由 Muxer 按固定顺序送进来：
// 第一帧（含视频时是第一个关键帧）创建文件，之后每超过最长时长遇到关键帧就换新文件；
// 文件先写成「.」开头的临时文件，写完改成正式名并发 on_record_mp4。所有状态由一把锁保护。
type MP4Recorder struct {
	env   *Env
	set   mp4Settings
	tuple media.MediaTuple

	mu        sync.Mutex
	tracks    []media.Track
	haveVideo bool
	delta     map[media.TrackType]*media.DeltaStamp // 每类轨道自上一个文件起的相对时间，用来判断何时换文件
	cur       *openFile
	fileIndex int
	closed    bool // 停止后不再接受已经取到旧输出快照的分发协程。
}

// 编译期检查：MP4Recorder 是 Muxer 能创建的输出。
var _ media.Output = (*MP4Recorder)(nil)

// openFile 是正在写的一个文件和它将来要通知出去的信息。
type openFile struct {
	start time.Time
	file  *os.File
	mux   *MP4Muxer
	tmp   string
	info  hook.RecordInfo
}

// AddTrack 记下轨道，等第一个文件创建时一起加进封装器；总是接受。
func (r *MP4Recorder) AddTrack(t media.Track) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.tracks = append(r.tracks, t)
	if t.Codec().TrackType() == media.TrackVideo {
		r.haveVideo = true
	}
	return true
}

// AddTrackCompleted 无事可做：文件在第一个可录的帧到来时才创建。
func (r *MP4Recorder) AddTrackCompleted() {}

// ReaderCount 录像不算观看者，恒为 0。
func (r *MP4Recorder) ReaderCount() int { return 0 }

// IsEnabled 录像开着就一直需要数据，不受按需转协议影响。
func (r *MP4Recorder) IsEnabled() bool { return true }

// ResetTracks 在轨道被重置（比如换了推流端）时关掉当前文件并清空轨道，等新轨道到来后再开新文件。
func (r *MP4Recorder) ResetTracks() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closeFile()
	r.tracks, r.haveVideo = nil, false
}

// Close 停止录像：把当前文件收尾。
func (r *MP4Recorder) Close() {
	r.mu.Lock()
	r.closed = true
	defer r.mu.Unlock()
	r.closeFile()
}

// InputFrame 输入一帧：需要新文件且条件满足（没有视频，或这一帧是关键帧）时先换文件，再写进当前文件。
// 返回这一帧是否被写入。条件规则和官方一致：首个文件也要等关键帧，开始时间才不会早于可播放的起点。
func (r *MP4Recorder) InputFrame(f media.Frame) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return false
	}
	pts := f.PTS
	if pts == 0 {
		pts = f.DTS
	}
	inc := r.deltaFor(f.Codec.TrackType()).RelativeStamp(int64(pts), false)
	needNew := r.cur == nil || inc > int64(r.set.maxSecond)*msPerSecond
	if needNew && (!r.haveVideo || f.IsKey()) {
		r.createFile()
		for _, d := range r.delta {
			d.Reset()
		}
	}
	if r.cur == nil {
		return false
	}
	ok, err := r.cur.mux.InputFrame(f)
	if err != nil {
		slog.Warn("写 MP4 录像帧失败", "file", r.cur.tmp, "err", err)
	}
	return ok
}

// deltaFor 取某类轨道的相对时间计算器，没有就新建。
func (r *MP4Recorder) deltaFor(t media.TrackType) *media.DeltaStamp {
	d := r.delta[t]
	if d == nil {
		d = media.NewDeltaStamp()
		r.delta[t] = d
	}
	return d
}

// createFile 先独占临时文件再创建封装器，失败时让下一帧继续尝试。
func (r *MP4Recorder) createFile() {
	r.closeFile()
	of, err := r.reserveFile(r.env.now())
	if err != nil {
		slog.Warn("创建 MP4 录像文件失败", "folder", r.set.folder, "err", err)
		return
	}
	of.mux, err = newRecordMuxer(of.file, r.env.Config.Snapshot())
	if err != nil {
		slog.Warn("创建 MP4 封装器失败", "file", of.tmp, "err", errors.Join(err, of.discard()))
		return
	}
	for _, t := range r.tracks {
		if err := of.mux.AddTrack(t); err != nil {
			slog.Warn("MP4 录像添加轨道失败", "codec", t.Codec().Name(), "err", err)
		}
	}
	r.cur = of
}

// reserveFile 事件和连续录像共用同一个临时路径，拿到独占权后再确认没有同名成片。
// 每次最多检查 recordNameAttempts 个序号，回调使用实际占用的文件名。
func (r *MP4Recorder) reserveFile(now time.Time) (*openFile, error) {
	date := now.Format("2006-01-02")
	dir := r.set.folder + date + "/"
	if err := os.MkdirAll(filepath.FromSlash(dir), dirMode); err != nil {
		return nil, err
	}
	prefix := now.Format("2006-01-02-15-04-05-")
	for range recordNameAttempts {
		name := prefix + strconv.Itoa(r.fileIndex) + ".mp4"
		r.fileIndex++
		tmp := filepath.FromSlash(dir + tmpPrefix + name)
		file, err := os.OpenFile(tmp, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0644)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		of := &openFile{file: file, tmp: tmp, start: now, info: hook.RecordInfo{
			Tuple: r.tuple, StartTime: uint64(now.Unix()), FileName: name, FilePath: dir + name, Folder: r.set.folder,
			URL: r.set.appName + "/" + r.tuple.App + "/" + r.tuple.Stream + "/" + date + "/" + name,
		}}
		if _, err = os.Lstat(filepath.FromSlash(of.info.FilePath)); errors.Is(err, os.ErrNotExist) {
			return of, nil
		}
		if err = errors.Join(err, of.discard()); err != nil {
			return nil, err
		}
	}
	return nil, &os.PathError{Op: "create", Path: dir + prefix, Err: os.ErrExist}
}

// newRecordMuxer 在每次开文件时读取两个开关，运行中修改配置不会改变已经在写的文件。
// 分片录像自带前置 moov，文件模式在关闭时写入 mfra，只有普通 MP4 需要处理 fastStart。
func newRecordMuxer(file *os.File, snap *config.Snapshot) (*MP4Muxer, error) {
	if snap.Bool(keyEnableFMP4) {
		return NewFMP4Muxer(file, false), nil
	}
	return NewMP4Muxer(file, snap.Bool(keyFastStart))
}

// closeFile 只有写入成功且文件足够大才发布，收尾后才通知真实的成片路径。
func (r *MP4Recorder) closeFile() {
	of := r.cur
	if of == nil {
		return
	}
	r.cur = nil
	err := of.mux.Close()
	// 合并器在关闭时才写入最后一幅画面，回调时长需要包含这一帧。
	of.info.TimeLen = float32(of.mux.Duration()) / msPerSecond
	size, closeErr := of.closeOwned()
	if err != nil || closeErr != nil || size < minFileSize {
		if closeErr == nil {
			err = errors.Join(err, os.Remove(of.tmp))
		}
		if err = errors.Join(err, closeErr); err != nil {
			slog.Warn("收尾 MP4 录像文件失败", "file", of.tmp, "err", err)
		}
		return
	}
	if err := r.publish(of); err != nil {
		slog.Warn("发布 MP4 录像文件失败", "file", of.tmp, "err", err)
		return
	}
	of.info.FileSize = size
	if r.env.Hooks != nil {
		go r.env.Hooks.RecordMp4(context.Background(), of.info)
	}
}

// closeOwned 在关闭后检查临时文件身份，防止后续删除或发布其他任务换进来的文件。
func (of *openFile) closeOwned() (uint64, error) {
	written, err := of.file.Stat()
	if err = errors.Join(err, of.file.Close()); err != nil {
		return 0, err
	}
	current, err := os.Lstat(of.tmp)
	if err != nil {
		return 0, err
	}
	if !os.SameFile(written, current) {
		return 0, &os.PathError{Op: "close", Path: of.tmp, Err: os.ErrExist}
	}
	return uint64(written.Size()), nil
}

// discard 仅释放自己预留的文件，保留已由其他任务接管的路径。
func (of *openFile) discard() error {
	if _, err := of.closeOwned(); err != nil {
		return err
	}
	return os.Remove(of.tmp)
}

// publish 录制期间若有人写入同名成片，重新独占下一个序号并同步回调信息。
func (r *MP4Recorder) publish(of *openFile) error {
	target := filepath.FromSlash(of.info.FilePath)
	if _, err := os.Lstat(target); errors.Is(err, os.ErrNotExist) {
		return os.Rename(of.tmp, target)
	} else if err != nil {
		return err
	}
	next, err := r.reserveFile(of.start)
	if err != nil {
		return err
	}
	err = os.Rename(of.tmp, filepath.FromSlash(next.info.FilePath))
	if cleanupErr := next.discard(); cleanupErr != nil {
		slog.Warn("释放 MP4 录像临时文件失败", "file", next.tmp, "err", cleanupErr)
	}
	of.info.FileName, of.info.FilePath, of.info.URL = next.info.FileName, next.info.FilePath, next.info.URL
	return err
}
