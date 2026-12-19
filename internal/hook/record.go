package hook

import (
	"context"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

const (
	// keyOnRecordTs 是 HLS 切片录制完成通知的地址配置键。
	keyOnRecordTs = "hook.on_record_ts"
	// keyOnRecordMp4 是 MP4 录像文件完成通知的地址配置键。
	keyOnRecordMp4 = "hook.on_record_mp4"
)

// RecordInfo 是一个录制文件（HLS 的一个 TS 切片，或一个 MP4 文件）完成时的信息，
// 字段对应请求体里的 start_time、file_size、time_len、file_path、file_name、folder、url 和流标识。
type RecordInfo struct {
	Tuple     media.MediaTuple
	StartTime uint64  // 开始录制的 Unix 时间（秒）
	FileSize  uint64  // 文件大小（字节）
	TimeLen   float32 // 时长（秒），官方是单精度浮点数，JSON 里会带出单精度换算成双精度的尾数
	FilePath  string  // 文件的绝对路径
	FileName  string  // 文件名（HLS 直播时带日期和小时目录）
	Folder    string  // 文件所在的流目录
	URL       string  // 相对访问地址，形如 app/stream/文件名，没有开头的斜杠
}

// recordBody 生成录制通知的请求体：文件信息加上 vhost、app、stream、params。
func recordBody(info RecordInfo) map[string]any {
	return map[string]any{
		"start_time": info.StartTime, "file_size": info.FileSize, "time_len": info.TimeLen,
		"file_path": info.FilePath, "file_name": info.FileName, "folder": info.Folder, "url": info.URL,
		"vhost": info.Tuple.Vhost, "app": info.Tuple.App, "stream": info.Tuple.Stream, "params": info.Tuple.Params,
	}
}

// RecordTs 发送 on_record_ts：一个 TS 切片录制完成。不看响应，失败只记日志；
// 总开关关闭或地址为空时什么也不做。同步等待响应，调用方要放在单独的 goroutine 里调用。
func (c *Client) RecordTs(ctx context.Context, info RecordInfo) {
	if !c.Enabled(keyOnRecordTs) {
		return
	}
	c.report(ctx, c.cfg.Snapshot().Get(keyOnRecordTs), recordBody(info))
}

// RecordMp4 发送 on_record_mp4：一个 MP4 录像文件已经写完并改成正式文件名。请求体和 on_record_ts 的字段一样，
// 不看响应，失败只记日志；总开关关闭或地址为空时什么也不做。同步等待响应，调用方要放在单独的 goroutine 里调用。
func (c *Client) RecordMp4(ctx context.Context, info RecordInfo) {
	if !c.Enabled(keyOnRecordMp4) {
		return
	}
	c.report(ctx, c.cfg.Snapshot().Get(keyOnRecordMp4), recordBody(info))
}
