package httplive

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"

	"github.com/gowvp/go-zlmediakit/internal/hls"
	"github.com/gowvp/go-zlmediakit/internal/httpx"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/record"
)

// serveContainer 用 HTTP 核心的长响应发送媒体，管道写失败时同步结束订阅。
func (h *Handler) serveContainer(w http.ResponseWriter, r *httpx.Request, src *media.Source, flow *liveFlow) {
	mime := "video/mp2t"
	if src.Schema() == media.SchemaFMP4 {
		mime = "video/mp4"
	}
	reader, writer := io.Pipe()
	go func() {
		err := pumpContainer(r.Context(), src, func(data []byte) error {
			_, err := writer.Write(data)
			return err
		})
		if err != nil {
			slog.Debug("HTTP 直播结束", "err", err)
		}
		_ = writer.CloseWithError(err) // 尽力清理：解除响应复制的阻塞
	}()
	h.hs.Respond(w, r.Request, httpx.Reply{
		Status: http.StatusOK, ContentType: mime,
		Headers:    []httpx.Header{{Name: "Cache-Control", Value: "no-store"}},
		BodyReader: streamReader{reader, flow}, NoContentLength: true,
		OnBodyWritten: flow.traffic.Writer(),
	})
}

// pumpContainer 按协议的观看状态从真实推流的帧环取回可重放的 GOP，再跟随实时帧。每个读者独立封装，慢连接不会堵住推流。
// 允许超长：取轨道、订阅和两种退出信号共用同一个读者生命周期。
func pumpContainer(ctx context.Context, src *media.Source, write func([]byte) error) error {
	mux, err := media.MuxerFromSource(src)
	if err != nil {
		return err
	}
	tracks := mux.Tracks(true)
	// 官方自动输出先写视频。手动开启时按 getTracks 的顺序补轨道，视频先到时反而先写音频。
	dynamic, done := src.ContainerInfo()
	if !dynamic {
		// 查询列表是加入的逆序。自动封装时同类型按原顺序写入，双音轨和官方 fMP4 一致。
		slices.Reverse(tracks)
		slices.SortStableFunc(tracks, func(a, b media.Track) int { return int(a.Codec().TrackType()) - int(b.Codec().TrackType()) })
	}
	sub := mux.SubscribeLive(src.Schema())
	src.AddReader()
	defer src.RemoveReader()
	defer sub.Close() // 先摘除订阅再公布零读者，避免立即复接时回放上一轮缓存。
	var writeErr error
	emit := func(data []byte, _ uint64, _ bool) {
		if writeErr == nil {
			writeErr = write(data)
		}
	}
	input, err := containerInput(src.Schema(), tracks, emit, write)
	if err != nil {
		return err
	}
	for writeErr == nil {
		select {
		case <-done:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		case item, ok := <-sub.C():
			if !ok {
				return sub.Err()
			}
			if err := input(item.Data.Value()); err != nil {
				return err
			}
		}
	}
	return writeErr
}

// containerInput 共用切片用的 TS 和 fMP4 封装器。fMP4 必须在送出首个媒体分片之前先发送初始化段。
func containerInput(schema string, tracks []media.Track, emit func([]byte, uint64, bool), write func([]byte) error) (func(media.Frame) error, error) {
	if schema == media.SchemaTS {
		ts := hls.NewRTPTransportStream(emit)
		added := false
		for _, t := range tracks {
			added = ts.AddTrack(t) || added
		}
		if !added {
			return nil, fmt.Errorf("没有 TS 可用轨道")
		}
		return func(f media.Frame) error { ts.InputFrame(f); return nil }, nil
	}
	var buf bytes.Buffer
	mp4 := record.NewLiveFMP4Muxer(&buf, emit)
	for _, t := range tracks {
		if err := mp4.AddTrack(t); err != nil {
			return nil, err
		}
	}
	if err := mp4.InitSegment(); err != nil {
		return nil, err
	}
	if err := write(buf.Bytes()); err != nil {
		return nil, err
	}
	buf.Reset()
	return func(f media.Frame) error { _, err := mp4.InputFrame(f); return err }, nil
}
