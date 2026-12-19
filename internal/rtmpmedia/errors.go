package rtmpmedia

import (
	"errors"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// errNotObject 表示元数据既不是对象也不是 ECMA 数组。
var errNotObject = errors.New("rtmpmedia: 元数据不是对象")

// errBadPacket 表示 RTMP 包无法被当前轨道接受（官方版此处会抛异常并断开推流）。
var errBadPacket = errors.New("rtmpmedia: 包与已声明编码不一致")

// errNoCodec 表示无法从包或元数据识别编码。
var errNoCodec = errors.New("rtmpmedia: 无法识别编码")

// errShortVideoPacket 表示还没建出视频轨时收到的视频包短到无法解析编码（空包，或带增强标志却不比 5 字节的增强头更长），
// 官方版此处校验失败会抛异常并断开推流。
var errShortVideoPacket = errors.New("rtmpmedia: 视频包太短，无法解析编码")

// errSourceExists 表示同名的媒体源已经被别的推流连接抢先登记：官方版此处抛「media source already existed」，
// 后登记的这一路推流连接随之被断开，先登记的不受影响。
var errSourceExists = media.ErrSourceExists
