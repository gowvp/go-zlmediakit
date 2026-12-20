package vod

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"sync"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtmpmedia"
)

const (
	// 官方 MP4Reader 接受的播放速率范围，边界也允许。
	minSpeed = 0.1
	maxSpeed = 20
)

// Options 把本次加载的文件、起播位置和协议开关放在一起，播放期间无需访问 HTTP 请求。
type Options struct {
	media.MediaTuple
	Path     string
	Repeat   bool
	SampleMS uint32
	SeekMS   uint32
	Speed    float32
	Protocol media.ProtocolOption
}

type player struct {
	*movie
	pub      *rtmpmedia.Publisher
	wake     chan struct{}
	mu       sync.Mutex
	start    time.Time
	position time.Duration
	speed    float32
	paused   bool
	next     int
}

// Load 在首批数据登记成功后返回，让后续的跳转或重名加载立即看得到这一路流。
func Load(ctx context.Context, streams *rtmpmedia.Registry, opt Options) (uint64, error) {
	m, err := openMovie(opt.Path)
	if err != nil {
		return 0, err
	}
	return start(ctx, streams, opt, m)
}

// start 绑定文件读取器与媒体发布权，只有首批数据被接受后才创建后台协程。
func start(ctx context.Context, streams *rtmpmedia.Registry, opt Options, m *movie) (uint64, error) {
	ctx, cancel := context.WithCancel(ctx)
	p := &player{movie: m, wake: make(chan struct{}, 1), speed: 1, start: time.Now()}
	pub, err := streams.PublishProxy(opt.MediaTuple, opt.Path, opt.Protocol, cancel)
	if err != nil {
		cancel()
		m.closeFiles()
		return 0, duplicate(opt)
	}
	p.pub = pub
	pub.SetPlayback(p, float64(m.duration)/1000)
	if err = p.prime(); err != nil {
		cancel()
		p.close()
		if errors.Is(err, media.ErrSourceExists) {
			return 0, duplicate(opt)
		}
		return 0, err
	}
	if opt.SeekMS != 0 {
		p.Seek(opt.SeekMS)
	}
	if opt.Speed != 0 {
		p.SetSpeed(opt.Speed)
	}
	go func() {
		defer cancel()
		defer p.close()
		if err := p.run(ctx, opt.Repeat, opt.SampleMS); err != nil {
			slog.Warn("点播读取失败", "stream", opt.Stream, "err", err)
		}
	}()
	return m.duration, nil
}

// duplicate 按官方登记顺序指出第一个发生冲突的协议。
func duplicate(opt Options) error {
	schema := media.SchemaRTMP
	switch {
	case opt.Protocol.EnableFMP4:
		schema = media.SchemaFMP4
	case opt.Protocol.EnableTS:
		schema = media.SchemaTS
	case opt.Protocol.EnableRTSP:
		schema = media.SchemaRTSP
	}
	return fmt.Errorf("media source already existed:%s://%s", schema, opt.ShortURL())
}

// prime 先发元数据、配置和首个媒体批次，播放器随后才能从关键帧开始读取。
func (p *player) prime() error {
	if err := p.pub.SetMetaData(p.meta); err != nil {
		return err
	}
	for _, pkt := range p.headers {
		if err := p.pub.WritePacket(pkt); err != nil {
			return err
		}
	}
	for i, s := range p.samples {
		p.next = i + 1
		if err := p.send(s); err != nil {
			return err
		}
		if p.pub.Source() != nil {
			break
		}
	}
	return nil
}

// send 只由播放协程读取文件，避免多个轨道同时移动文件偏移。
func (p *player) send(s sample) error {
	pkt, err := s.packet()
	if err != nil {
		return err
	}
	return p.pub.WritePacket(pkt)
}

// close 结束发布并关闭按需读取的文件，断开与正常播完走相同路径。
func (p *player) close() {
	p.pub.Stop(0)
	p.closeFiles()
}

// Seek 通过二分定位与目标最接近的同步样本，纯音频则取目标后的第一个样本，复杂度 O(log n)。
func (p *player) Seek(stamp uint32) bool {
	if uint64(stamp) >= p.duration {
		return false
	}
	pos := time.Duration(stamp) * time.Millisecond
	i := sort.Search(len(p.samples), func(i int) bool { return p.samples[i].dts >= pos })
	if len(p.keys) > 0 {
		i = p.nearestKey(pos)
	}
	if i == len(p.samples) {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.next = i
	p.paused = false
	p.reset(time.Now(), p.samples[i].dts)
	return true
}

// nearestKey 按官方 mov_stss_seek 的二分顺序比较距离，等距时保留最后探测到的样本，耗时 O(log n)。
func (p *player) nearestKey(pos time.Duration) int {
	lo, hi, best := 0, len(p.keys), 0
	for lo < hi {
		mid := (lo + hi) / 2
		best = p.keys[mid]
		stamp := p.samples[best].dts
		if stamp == pos {
			return best
		}
		if stamp < pos {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	for _, idx := range p.keys[max(0, lo-1):min(len(p.keys), lo+1)] {
		if (p.samples[idx].dts - pos).Abs() < (p.samples[best].dts - pos).Abs() {
			best = idx
		}
	}
	return best
}

// Pause 在切换时锁住文件时钟，所有协议读者看到同一个暂停位置。
func (p *player) Pause(paused bool) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.paused != paused {
		now := time.Now()
		p.reset(now, p.current(now))
		p.paused = paused
	}
	return true
}

// current 在控制锁内读取播放位置，恢复或调速时不把暂停时间算进进度。
func (p *player) current(now time.Time) time.Duration {
	if p.paused {
		return p.position
	}
	return p.position + time.Duration(float64(now.Sub(p.start))*float64(p.speed))
}

// SetSpeed 按原倍速计算切换瞬间的播放位置，避免变速时突然跳帧。
func (p *player) SetSpeed(speed float32) bool {
	if speed < minSpeed || speed > maxSpeed || math.IsNaN(float64(speed)) {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	p.reset(now, p.current(now))
	p.paused = false
	p.speed = speed
	return true
}

// reset 在持锁时重设单调时钟基准，只保留一次唤醒，连续控制时总是读最新状态。
func (p *player) reset(now time.Time, pos time.Duration) {
	p.start, p.position = now, pos
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// due 使用绝对截止时间消除逐帧等待误差，末帧播放完再回环或注销。
func (p *player) due(now time.Time, repeat bool) (sample, time.Duration, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.paused {
		// 暂停期间只等控制命令或来源关闭，避免空转。
		return sample{}, time.Duration(math.MaxInt64), true
	}
	if p.next == len(p.samples) {
		delay := p.delay(now, time.Duration(p.duration)*time.Millisecond)
		if delay > 0 || !repeat || p.duration == 0 {
			return sample{}, delay, delay > 0
		}
		p.start, p.position, p.next = now, 0, 0
	}
	s := p.samples[p.next]
	wait := p.delay(now, s.dts)
	if wait <= 0 {
		p.next++
	}
	return s, wait, true
}

// delay 将文件时间轴的间距换算到单调时钟，负值表示该帧应立即发送。
func (p *player) delay(now time.Time, stamp time.Duration) time.Duration {
	return time.Duration(float64(stamp-p.position)/float64(p.speed)) - now.Sub(p.start)
}

// run 每个读样周期按同一个时钟快照发出到期帧，控制请求可立即唤醒，耗时与帧数成正比。
func (p *player) run(ctx context.Context, repeat bool, sampleMS uint32) error {
	// 读样周期为零时按最小毫秒精度调度，避免空转。
	ticker := time.NewTicker(time.Duration(max(1, sampleMS)) * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		case <-p.wake:
		}
		now := time.Now()
		for ctx.Err() == nil {
			s, delay, ok := p.due(now, repeat)
			if !ok {
				return nil
			}
			if delay > 0 {
				break
			}
			if err := p.send(s); err != nil {
				return err
			}
		}
	}
}
