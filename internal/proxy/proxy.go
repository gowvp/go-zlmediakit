package proxy

import (
	"context"
)

// MediaSink 是拉流客户端把媒体数据写入的目标端（例如本地媒体源的写入端）。
type MediaSink interface {
	// SetMetaData 设置流的元数据。
	SetMetaData(meta any) error

	// WritePacket 写入一帧音视频或数据包。
	WritePacket(typ uint8, timestamp uint32, payload []byte) error

	// Close 关闭接收端。
	Close() error
}

// MediaSource 是推流客户端读取本地媒体数据的来源。
type MediaSource interface {
	// MetaData 获取元数据。
	MetaData() (meta any, ok bool)

	// ReadPacket 阻塞读取下一包媒体数据；当源关闭或上下文结束时返回错误。
	ReadPacket(ctx context.Context) (typ uint8, timestamp uint32, payload []byte, err error)
}

// Puller 定义从远端拉取流并写入本地 sink 的接口。
type Puller interface {
	// Run 启动拉流循环；当 context 取消或断开时返回。
	Run(ctx context.Context, sink MediaSink) error
}

// Pusher 定义从本地源读取流并推送到远端的接口。
type Pusher interface {
	// Run 启动推流循环；当 context 取消或断开时返回。
	Run(ctx context.Context, src MediaSource) error
}
