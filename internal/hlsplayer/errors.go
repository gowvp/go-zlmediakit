package hlsplayer

import "errors"

var (
	errNotM3U8      = errors.New("不是 m3u8 文件")
	errSegmentLimit = errors.New("ts segment download failed")
)
