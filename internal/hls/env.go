// Package hls 实现 HLS：把推流的轨道封装成 TS 或 fMP4 切片，按关键帧和时长切片，
// 维护 m3u8 索引（内存里一份、磁盘上一份），管理切片文件的保存与过期删除，登记 hls 协议的流，
// 并记录通过 Cookie 播放的会话（观看人数、流量统计）。对外效果和官方版 HlsRecorder、HlsMakerImp、
// HlsMediaSource 一致：m3u8 文本、切片文件名和目录、on_record_ts 通知、观看人数和播放列表。
package hls

import (
	"context"
	"sync"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/media"
)

// Settings 是 config.ini 里 [hls] 段和相关开关的取值，创建输出时读一次快照，运行中不再变化（和官方一致）。
type Settings struct {
	FMP4SegExt        string        // hls.fmp4SegExt 只影响媒体片，初始化段始终使用 init.mp4。
	SegDuration       float32       // hls.segDur：切片时长（秒）
	SegNumber         uint32        // hls.segNum：m3u8 里保留的切片个数，0 表示点播
	SegDelay          uint32        // hls.segDelay：延迟窗口多包含的切片个数
	SegRetain         uint32        // hls.segRetain：磁盘上比 m3u8 多保留的切片个数
	SegKeep           bool          // hls.segKeep：一直保留切片文件
	FileBufSize       int           // hls.fileBufSize：写切片文件的缓冲大小（字节）
	DeleteDelay       time.Duration // hls.deleteDelaySec：流结束后延迟多久删文件，0 表示立即
	FastRegister      bool          // hls.fastRegister：第二个切片也遇到关键帧就切，让流更快注册
	ProgramDateTime   bool          // hls.programDateTime：m3u8 里写每个切片的开始时间
	BroadcastRecordTs bool          // hls.broadcastRecordTs：每个切片完成时发 on_record_ts
	EnableVhost       bool          // general.enableVhost：保存路径里带 vhost 目录
	fmp4              bool          // 由输出工厂决定本录制器的封装类型，两种格式可同时存在。
}

// LoadSettings 从配置快照读出 HLS 设置，键名和官方 config.ini 一致。
func LoadSettings(snap *config.Snapshot) Settings {
	return Settings{
		FMP4SegExt:        segmentExtension(snap.Get("hls.fmp4SegExt")),
		SegDuration:       float32(snap.Float64("hls.segDur")),
		SegNumber:         snap.Uint32("hls.segNum"),
		SegDelay:          snap.Uint32("hls.segDelay"),
		SegRetain:         snap.Uint32("hls.segRetain"),
		SegKeep:           snap.Bool("hls.segKeep"),
		FileBufSize:       snap.Int("hls.fileBufSize"),
		DeleteDelay:       snap.Duration("hls.deleteDelaySec", time.Second),
		FastRegister:      snap.Bool("hls.fastRegister"),
		ProgramDateTime:   snap.Bool("hls.programDateTime"),
		BroadcastRecordTs: snap.Bool("hls.broadcastRecordTs"),
		EnableVhost:       snap.Bool("general.enableVhost"),
	}
}

// Hooks 是 HLS 用到的回调：切片完成通知和播放会话的流量统计。由 hook.Client 实现；测试里换成假的。
// 这些方法都会同步等待对端响应，所以 HLS 都放在单独的 goroutine 里调用。
type Hooks interface {
	RecordTs(ctx context.Context, info hook.RecordInfo)
	FlowThresholdReached(totalBytes uint64) bool
	FlowReport(ctx context.Context, info media.MediaInfo, s hook.Session, totalBytes, duration uint64, isPlayer bool)
}

// Env 是 HLS 输出用到的外部对象，由 main（或测试）创建后传入。
type Env struct {
	// Config 是配置中心，必填。
	Config *config.Config
	// Registry 是流注册表，必填：第一份 m3u8 写出后 hls 流登记在里面。
	Registry *media.Registry
	// Hooks 为空时不发 on_record_ts 和 on_flow_report。
	Hooks Hooks
	// AbsolutePath 把相对路径接在根目录后面得到绝对路径（相对根目录以可执行文件所在目录为基准，不允许越出根目录），
	// 规则和官方 File::absolutePath 一致，必填。
	AbsolutePath func(rel, root string) string
	// Clock 为空时用系统时钟；测试传入假时钟。
	Clock func() time.Time
	// AfterFunc 安排一个延迟任务（流结束后删文件）；为空时用真实定时器。测试里替换成可控的。
	AfterFunc func(d time.Duration, f func())

	// 切片写入者按协议和完整流名区分。第一份索引登记前也必须保护写入者。
	writerMu sync.Mutex
	writers  map[string]*Recorder

	// 延迟清理按路径和批次区分，同一路流重开后不能误删新文件。
	cleanupMu sync.Mutex
	batch     uint64
	pending   map[string]uint64
}

// now 返回当前时间。
func (e *Env) now() time.Time {
	if e.Clock != nil {
		return e.Clock()
	}
	return time.Now()
}

// afterFunc 安排延迟任务。
func (e *Env) afterFunc(d time.Duration, f func()) {
	if e.AfterFunc != nil {
		e.AfterFunc(d, f)
		return
	}
	time.AfterFunc(d, f)
}
