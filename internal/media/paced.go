package media

import (
	"slices"
	"sync"
	"time"
)

// 帧平滑发送（protocol.paced_sender_ms）用到的固定值，和官方 FramePacedSender 一致。
const (
	// pacedLowMS 是缓存的时长低于它就放慢发送。
	pacedLowMS = 100
	// pacedTargetMS 是正常速度区间的上界。
	pacedTargetMS = 200
	// pacedHighMS 是缓存超过它就用最快速度发送。
	pacedHighMS = 500
	// pacedMinSpeed、pacedMaxSpeed 是发送速度倍率的下限和上限。
	pacedMinSpeed = 0.5
	pacedMaxSpeed = 1.5
	// pacedMaxCache 是缓存的帧数上限，超过就全部冲出去。
	pacedMaxCache = 25 * 5
)

// pacedSender 把收到的帧按时间戳攒起来，由定时器按「缓存了多久的数据」调节速度匀速放出，
// 平滑推流端的抖动。缓存太深或时间戳回退时直接全部放出。所有方法互相串行。
type pacedSender struct {
	mu       sync.Mutex
	clock    func() time.Time
	out      func(Frame)
	started  bool
	virtual  uint64
	lastTick time.Time
	lastDTS  [2]uint64 // 下标是 TrackVideo、TrackAudio
	cache    []Frame   // 按 dts 升序，dts 相同的保持到达顺序
}

// newPacedSender 创建平滑发送器，out 在放出每一帧时被调用（持有内部锁，不能回调本对象）。
func newPacedSender(clock func() time.Time, out func(Frame)) *pacedSender {
	return &pacedSender{clock: clock, out: out}
}

// input 放入一帧，返回这是不是第一帧（调用方据此启动定时器）。
func (p *pacedSender) input(f Frame) (first bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.started {
		p.started = true
		first = true
		p.setStamp(f.DTS)
	}
	typ := f.Codec.TrackType()
	if p.lastDTS[typ] > f.DTS {
		p.flush(f.DTS)
	}
	at, _ := slices.BinarySearchFunc(p.cache, f.DTS, func(c Frame, dts uint64) int {
		if c.DTS <= dts {
			return -1
		}
		return 1
	})
	p.cache = slices.Insert(p.cache, at, f)
	p.lastDTS[typ] = f.DTS
	if len(p.cache) > pacedMaxCache {
		p.flush(f.DTS)
	}
	return first
}

// speed 按缓存的时长（毫秒）算发送速度倍率：太少放慢，正常 1 倍，太多加速，超过上限用最快。
func pacedSpeed(bufMS int) float64 {
	switch {
	case bufMS < pacedLowMS:
		return pacedMinSpeed + float64(bufMS)/pacedLowMS*(1-pacedMinSpeed)
	case bufMS <= pacedTargetMS:
		return 1
	case bufMS <= pacedHighMS:
		return 1 + float64(bufMS-pacedTargetMS)/(pacedHighMS-pacedTargetMS)*(pacedMaxSpeed-1)
	}
	return pacedMaxSpeed
}

// tick 由定时器周期调用：虚拟时间按墙上走过的时间乘速度往前走，把到点的帧放出去。
func (p *pacedSender) tick() {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.clock()
	wall := max(now.Sub(p.lastTick).Milliseconds(), 0)
	p.lastTick = now
	buf := 0
	if len(p.cache) >= 2 {
		buf = int(p.cache[len(p.cache)-1].DTS - p.cache[0].DTS)
	}
	p.virtual += uint64(float64(wall) * pacedSpeed(buf))
	n := 0
	for n < len(p.cache) && p.cache[n].DTS <= p.virtual {
		p.out(p.cache[n])
		n++
	}
	p.cache = p.cache[n:]
	if buf > pacedHighMS*2 {
		dts := p.virtual
		if len(p.cache) > 0 {
			dts = p.cache[len(p.cache)-1].DTS
		}
		p.flush(dts)
	}
}

// flush 把缓存全部放出，并把虚拟时间对齐到 dts。
func (p *pacedSender) flush(dts uint64) {
	for _, f := range p.cache {
		p.out(f)
	}
	p.cache = p.cache[:0]
	p.setStamp(dts)
}

// setStamp 把虚拟时间设为 stamp 并重新计时。
func (p *pacedSender) setStamp(stamp uint64) {
	p.virtual = stamp
	p.lastTick = p.clock()
}
