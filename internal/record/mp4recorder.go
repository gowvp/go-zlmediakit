package record

import (
	"context"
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
	// keyMP4MaxSecond 是单个 MP4 文件的默认最长时长（秒）的配置键，startRecord 的 max_second 为 0 时用它。
	keyMP4MaxSecond = "protocol.mp4_max_second"
	// keyFastStart 是「写完后把 moov 挪到文件开头」开关的配置键。
	keyFastStart = "record.fastStart"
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
	fastStart bool
}

// newRecorder 创建一路流的 MP4 录像输出：目录、最长时长在创建时定下来。
func (e *Env) newRecorder(tuple media.MediaTuple, opt media.ProtocolOption) *MP4Recorder {
	snap := e.Config.Snapshot()
	set := mp4Settings{
		folder:    MP4Dir(snap, e.AbsolutePath, tuple, opt.MP4SavePath),
		appName:   snap.Get(keyAppName),
		maxSecond: opt.MP4MaxSecond,
		fastStart: snap.Bool(keyFastStart),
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
	file *os.File
	mux  *MP4Muxer
	tmp  string
	info hook.RecordInfo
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

// createFile 关掉上一个文件，创建新的临时文件并把轨道加进封装器；失败只记日志，
// 下一帧到来时会再尝试（和官方一致）。文件名是 <日期>-<时分秒>-<序号>.mp4，放在 <目录>/<日期>/ 下。
func (r *MP4Recorder) createFile() {
	r.closeFile()
	now := r.env.now()
	date := now.Format("2006-01-02")
	name := date + "-" + now.Format("15-04-05") + "-" + strconv.Itoa(r.fileIndex) + ".mp4"
	r.fileIndex++
	dir := r.set.folder + date + "/"
	info := hook.RecordInfo{
		Tuple: r.tuple, StartTime: uint64(now.Unix()), FileName: name, FilePath: dir + name, Folder: r.set.folder,
		URL: r.set.appName + "/" + r.tuple.App + "/" + r.tuple.Stream + "/" + date + "/" + name,
	}
	of, err := r.openMuxer(dir, name, info)
	if err != nil {
		slog.Warn("创建 MP4 录像文件失败", "path", info.FilePath, "err", err)
		return
	}
	r.cur = of
}

// openMuxer 创建临时文件和封装器，并把已有轨道加进去；添加失败的轨道（编码不支持、参数不全）只记日志。
func (r *MP4Recorder) openMuxer(dir, name string, info hook.RecordInfo) (*openFile, error) {
	local := filepath.FromSlash(dir)
	if err := os.MkdirAll(local, dirMode); err != nil {
		return nil, err
	}
	tmp := filepath.Join(local, tmpPrefix+name)
	file, err := os.OpenFile(tmp, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, err
	}
	mux, err := NewMP4Muxer(file, r.set.fastStart)
	if err != nil {
		_ = file.Close() // 尽力清理：封装器创建失败，文件已无用
		return nil, err
	}
	for _, t := range r.tracks {
		if err := mux.AddTrack(t); err != nil {
			slog.Warn("MP4 录像添加轨道失败", "codec", t.Codec().Name(), "err", err)
		}
	}
	return &openFile{file: file, mux: mux, tmp: tmp, info: info}, nil
}

// closeFile 收尾当前文件：写完 moov、关文件；小于 1024 字节的删掉不通知，其余改成正式名后异步发 on_record_mp4。
func (r *MP4Recorder) closeFile() {
	of := r.cur
	if of == nil {
		return
	}
	r.cur = nil
	of.info.TimeLen = float32(of.mux.Duration()) / msPerSecond
	if err := of.mux.Close(); err != nil {
		slog.Warn("收尾 MP4 录像文件失败", "file", of.tmp, "err", err)
	}
	size := fileSize(of.file)
	if err := of.file.Close(); err != nil {
		slog.Warn("关闭 MP4 录像文件失败", "file", of.tmp, "err", err)
	}
	if size < minFileSize {
		_ = os.Remove(of.tmp) // 尽力清理：录像太小，没有有效内容
		return
	}
	if err := os.Rename(of.tmp, filepath.FromSlash(of.info.FilePath)); err != nil {
		slog.Warn("录像文件改名失败", "file", of.tmp, "err", err)
		return
	}
	of.info.FileSize = size
	if r.env.Hooks != nil {
		go r.env.Hooks.RecordMp4(context.Background(), of.info)
	}
}

// fileSize 返回已写入文件的字节数，读不出来按 0 处理（会被当成空文件删掉）。
func fileSize(f *os.File) uint64 {
	st, err := f.Stat()
	if err != nil {
		return 0
	}
	return uint64(st.Size())
}
