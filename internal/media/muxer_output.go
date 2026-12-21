package media

import "sync"

// OutputKind 是一种协议输出的类型，也是 Muxer 里登记输出的键。
type OutputKind string

// 各协议输出类型，名字对应 protocol.enable_* 开关。
const (
	OutputRTMP    OutputKind = "rtmp"
	OutputRTSP    OutputKind = "rtsp"
	OutputTS      OutputKind = "ts"
	OutputFMP4    OutputKind = "fmp4"
	OutputHLS     OutputKind = "hls"
	OutputHLSFMP4 OutputKind = "hls_fmp4"
	OutputMP4     OutputKind = "mp4"
)

// 三个固定的调用顺序，和官方 MultiMediaSourceMuxer 一致：轨道就绪时、全部就绪时、转发每一帧时，
// 各输出被调用的先后不同。顺序会影响可观察的行为（比如 mp4 总是最后一个收到轨道），所以写死。
var (
	trackReadyOrder = []OutputKind{OutputRTMP, OutputRTSP, OutputTS, OutputFMP4, OutputHLS, OutputHLSFMP4, OutputMP4}
	completedOrder  = []OutputKind{OutputRTMP, OutputRTSP, OutputTS, OutputMP4, OutputFMP4, OutputHLS, OutputHLSFMP4}
	frameOrder      = []OutputKind{OutputRTMP, OutputRTSP, OutputTS, OutputHLS, OutputHLSFMP4, OutputMP4, OutputFMP4}
)

// Output 是一路协议输出（RTSP、RTMP、HLS、TS、fMP4、MP4 录制）。各协议在自己的功能里实现它，
// 再用 OutputFactory 登记给 Muxer；Muxer 只负责按开关创建、按顺序喂轨道和帧、汇总观看人数。
type Output interface {
	// AddTrack 在一条轨道就绪时调用，返回这个输出是否接受了它。
	AddTrack(t Track) bool
	// AddTrackCompleted 在全部轨道就绪后调用一次。
	AddTrackCompleted()
	// InputFrame 输入一帧，返回是否被这个输出处理（按需转协议且没人看时返回 false）。
	InputFrame(f Frame) bool
	// ResetTracks 在轨道被重置（比如重新推流）时调用。
	ResetTracks()
	// ReaderCount 返回这个输出当前的观看人数。
	ReaderCount() int
	// IsEnabled 返回这个输出现在是否需要数据：开了按需转协议且没人看时为假。
	IsEnabled() bool
	// Close 关闭输出，释放资源。
	Close()
}

// MuxerAttacher 是需要回头找 Muxer 的输出（比如 HLS：观看者变化要通知 Muxer 重新统计人数、取来源信息）。
// Muxer 创建输出后立即调用一次 AttachMuxer。
type MuxerAttacher interface{ AttachMuxer(m *Muxer) }

// OutputFactory 按流标识和转协议选项创建一路输出，返回 nil 表示这种输出不可用（比如编译时没带）。
type OutputFactory func(tuple MediaTuple, opt ProtocolOption) Output

// Demand 是实现「按需转协议」的小工具，供各协议输出内嵌：开了 xxx_demand 后，没有人观看时
// 输出停止处理帧，并在下一帧到来时先清掉旧缓存，这样下一个观众看到的是新数据。
// 规则和官方 RtmpMediaSourceMuxer、HlsRecorder 等里的 _enabled、_clear_cache 一致。
type Demand struct {
	mu         sync.Mutex
	demand     bool
	enabled    bool
	clearCache bool
}

// NewDemand 创建一个按需开关，demand 对应 protocol.*_demand。
func NewDemand(demand bool) *Demand { return &Demand{demand: demand, enabled: true} }

// OnReaderChanged 在输出自己的观看人数变化时调用：有人看就启用；没人看且开了按需，
// 停止处理并标记「下一帧先清缓存」。
func (d *Demand) OnReaderChanged(size int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.enabled = !d.demand || size > 0
	if size == 0 && d.demand {
		d.clearCache = true
	}
}

// Admit 在输入一帧之前调用，返回这帧是否要处理。需要清缓存时调用 clear 清一次（不再处理旧数据）。
// clear 在释放 Demand 锁之后才调用：它通常要拿输出自己的锁，而输出持锁时会反过来通知 OnReaderChanged，
// 在持有 Demand 锁时回调会造成两把锁次序相反而互等。Admit 由推流协程逐帧串行调用，标记在解锁前已复位，所以不会重复清。
func (d *Demand) Admit(clear func()) bool {
	d.mu.Lock()
	needClear := d.clearCache && d.demand
	if needClear {
		d.clearCache = false
	}
	admit := d.enabled || !d.demand
	d.mu.Unlock()
	if needClear && clear != nil {
		clear()
	}
	return admit
}

// Enabled 返回输出现在是否需要数据：缓存还没清掉时仍返回真，好让帧进来触发清理。
func (d *Demand) Enabled() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.demand {
		return true
	}
	return d.clearCache || d.enabled
}
