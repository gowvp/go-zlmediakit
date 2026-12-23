package hook

import (
	"context"
	"net/http/httptrace"
	"sync"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

const (
	// streamOrderWait 是一条通知从事件发生起，最多为同一条流的前一条通知等多久。
	// 接收端连不上时到点就各发各的，避免越积越多。
	streamOrderWait = 2 * time.Second
	// streamOrderGap 是前一条写出后、还没收到应答时，隔多久放行后一条。
	// 标准库的「已写出」事件发生在数据真正进入连接之前，接收端各连接又是并发读取，
	// 所以要留一点间隔才能保证先发先到；接收端应答得比它快时不会等满。
	streamOrderGap = 20 * time.Millisecond
)

// streamKey 标识一条流，不含协议：同一条流的 rtsp、rtmp、hls 等通知也要保持先后。
type streamKey struct{ vhost, app, stream string }

// streamKeyOf 取出来源所属的流。
func streamKeyOf(src *media.Source) streamKey {
	t := src.Tuple()
	return streamKey{vhost: t.Vhost, app: t.App, stream: t.Stream}
}

// streamOrder 让同一条流的通知按事件先后发出，不同的流互不等待。
// 官方版在同一个事件线程里依次发起请求，不等应答；Go 版每条通知一个协程，协程的调度先后不固定，
// 所以要显式排好先后。前一条收到应答、或写出后满 streamOrderGap 就放行后一条，慢接收端不会拖住后面的通知。
type streamOrder struct {
	limit time.Duration
	mu    sync.Mutex
	last  map[streamKey]*orderTicket // 每条流最近一条还没放行的通知
}

// newStreamOrder 创建排序器；limit 是等前一条的时限。
func newStreamOrder(limit time.Duration) *streamOrder {
	return &streamOrder{limit: limit, last: map[streamKey]*orderTicket{}}
}

// orderTicket 是一条通知的排队凭证。
type orderTicket struct {
	prev     <-chan struct{} // 前一条放行后关闭；没有前一条时为 nil
	deadline time.Time
	done     chan struct{}
	release  func() // 放行后一条，可以重复调用
}

// enter 登记一条通知，必须在事件回调里同步调用，登记的先后就是发出的先后。
func (o *streamOrder) enter(key streamKey) *orderTicket {
	t := &orderTicket{deadline: time.Now().Add(o.limit), done: make(chan struct{})}
	t.release = sync.OnceFunc(func() {
		close(t.done)
		o.mu.Lock()
		defer o.mu.Unlock()
		if o.last[key] == t {
			delete(o.last, key)
		}
	})
	o.mu.Lock()
	defer o.mu.Unlock()
	if p := o.last[key]; p != nil {
		t.prev = p.done
	}
	o.last[key] = t
	return t
}

// wait 等前一条放行；到时限或 ctx 结束也返回。
func (t *orderTicket) wait(ctx context.Context) {
	if t.prev == nil {
		return
	}
	timer := time.NewTimer(time.Until(t.deadline))
	defer timer.Stop()
	select {
	case <-t.prev:
	case <-timer.C:
	case <-ctx.Done():
	}
}

// firstSentKey 是 ctx 里「第一次请求已送出」回调的键。
type firstSentKey struct{}

// onFirstSent 让用这个 ctx 发出的 Hook 在第一次请求送出后调用 f：收到应答、尝试失败，
// 或者写出后满 streamOrderGap，以先到的为准。f 必须允许重复调用。
func onFirstSent(ctx context.Context, f func()) context.Context {
	return context.WithValue(ctx, firstSentKey{}, f)
}

// traceSent 给一次请求挂上送出回调，返回新的 ctx 和请求结束时要调用的函数；ctx 里没有回调时原样返回。
// 请求结束也要调用一次，是因为连接失败时不会有「写出」事件，应答很快时也不必等满间隔。
func traceSent(ctx context.Context) (context.Context, func()) {
	f, ok := ctx.Value(firstSentKey{}).(func())
	if !ok {
		return ctx, func() {}
	}
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		WroteRequest: func(httptrace.WroteRequestInfo) { time.AfterFunc(streamOrderGap, f) },
	}), f
}
