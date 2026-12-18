package rtpserver

import (
	"bytes"
	"io"
	"log/slog"
	"sync"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/mpegts"
)

// annexBStartCode 是 NAL 之间的四字节起始码。
var annexBStartCode = []byte{0, 0, 0, 1}

// tsEvent 是 TS 解析协程产出的一个事件：确定了视频编码，或者读出了一帧。
type tsEvent struct {
	codec string
	frame *mpegts.AccessUnit
}

// tsDecoder 把 TS 字节流解成视频帧。底层解析器是拉模式（要自己读数据），所以放在独立协程里读管道；
// 协程只把事件放进队列，不碰收流对象，由调用方在自己的 goroutine 里 drain 后再输出，避免和收流锁互相等待。
// 只支持 H.264、H.265 视频（官方在这条路径上同样只处理视频）。
type tsDecoder struct {
	sink    frameSink
	factory *media.Factory

	pw   *io.PipeWriter
	done chan struct{}

	mu     sync.Mutex
	events []tsEvent
	codec  media.CodecID
}

// newTSDecoder 创建 TS 解码器并启动解析协程。
func newTSDecoder(sink frameSink, factory *media.Factory) *tsDecoder {
	pr, pw := io.Pipe()
	d := &tsDecoder{sink: sink, factory: factory, pw: pw, done: make(chan struct{})}
	go d.run(pr)
	return d
}

// run 是解析协程：读到末尾或出错后结束。
func (d *tsDecoder) run(pr *io.PipeReader) {
	defer close(d.done)
	_, err := mpegts.ReadVideoStream(pr,
		func(codec string) { d.push(tsEvent{codec: codec}) },
		func(au mpegts.AccessUnit) { d.push(tsEvent{frame: &au}) })
	if err != nil {
		slog.Warn("TS 解析结束", "err", err)
	}
	if cerr := pr.CloseWithError(io.EOF); cerr != nil {
		slog.Debug("关闭 TS 管道失败", "err", cerr)
	}
}

// push 把事件放进队列。
func (d *tsDecoder) push(e tsEvent) {
	d.mu.Lock()
	d.events = append(d.events, e)
	d.mu.Unlock()
}

// input 喂入一块 TS 数据。解析协程已经结束（流损坏）时直接丢弃。
func (d *tsDecoder) input(data []byte) {
	select {
	case <-d.done:
		return
	default:
	}
	if _, err := d.pw.Write(data); err != nil {
		slog.Debug("写入 TS 管道失败", "err", err)
	}
	d.drain()
}

// drain 取出队列里的事件并输出：先建轨道，再输出帧。
func (d *tsDecoder) drain() {
	d.mu.Lock()
	events := d.events
	d.events = nil
	d.mu.Unlock()
	for _, e := range events {
		if e.codec != "" {
			d.onCodec(e.codec)
		} else if e.frame != nil {
			d.onFrame(*e.frame)
		}
	}
}

// onCodec 按视频编码建轨道并宣布轨道加完。
func (d *tsDecoder) onCodec(name string) {
	d.codec = media.CodecH264
	if name == "H265" {
		d.codec = media.CodecH265
	}
	t, err := d.factory.NewTrack(d.codec, media.TrackParams{}, nil)
	if err != nil {
		slog.Warn("TS 视频轨道创建失败", "err", err)
		return
	}
	d.sink.AddTrack(t)
	d.sink.AddTrackCompleted()
}

// onFrame 把一个访问单元拼成带起始码的一帧，时间戳从 90kHz 换成毫秒。
func (d *tsDecoder) onFrame(au mpegts.AccessUnit) {
	if d.codec == media.CodecInvalid {
		return
	}
	var buf bytes.Buffer
	for _, n := range au.NALUs {
		buf.Write(annexBStartCode)
		buf.Write(n)
	}
	d.sink.InputFrame(media.Frame{
		Codec: d.codec, DTS: uint64(max(au.DTS/90, 0)), PTS: uint64(max(au.PTS/90, 0)),
		Data: buf.Bytes(), Prefix: len(annexBStartCode),
	})
}

// close 结束解析协程，并把已经解出的帧输出。
func (d *tsDecoder) close() {
	if err := d.pw.Close(); err != nil {
		slog.Debug("关闭 TS 管道失败", "err", err)
	}
	<-d.done
	d.drain()
}
