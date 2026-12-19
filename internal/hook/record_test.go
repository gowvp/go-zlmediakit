package hook

import (
	"context"
	"strconv"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// number 取 JSON 数字的原文；不是数字时返回空串。
func number(v any) string {
	if n, ok := v.(interface{ String() string }); ok {
		return n.String()
	}
	return ""
}

// recordSample 是测试用的一个切片完成信息。
func recordSample() RecordInfo {
	return RecordInfo{
		Tuple:     media.MediaTuple{Vhost: "__defaultVhost__", App: "live", Stream: "s", Params: "a=1"},
		StartTime: 1700000000, FileSize: 20680, TimeLen: 2.87,
		FilePath: "/srv/hls_root/live/s/2026-12-18/23/28-06_0.ts", FileName: "2026-12-18/23/28-06_0.ts",
		Folder: "/srv/hls_root/live/s", URL: "live/s/2026-12-18/23/28-06_0.ts",
	}
}

// TestRecordTsBody on_record_ts 的请求体带切片信息和流标识：文字原样，数字是整数；
// time_len 是单精度浮点数换算成双精度的值（官方版是 float）；请求头带 X-VHOST。
func TestRecordTsBody(t *testing.T) {
	r := newReceiver(t)
	cfg := newConfig(t, map[string]string{"hook.enable": "1", "hook.on_record_ts": r.srv.URL + "/ts", "hook.retry": "0"})
	New(cfg, nil).RecordTs(context.Background(), recordSample())
	r.waitN(t, 1)
	got := r.at(0)
	want := map[string]string{
		"app": "live", "stream": "s", "vhost": "__defaultVhost__", "params": "a=1",
		"file_path": "/srv/hls_root/live/s/2026-12-18/23/28-06_0.ts", "file_name": "2026-12-18/23/28-06_0.ts",
		"folder": "/srv/hls_root/live/s", "url": "live/s/2026-12-18/23/28-06_0.ts",
	}
	for k, v := range want {
		if got.body[k] != v {
			t.Errorf("%s = %v，期望 %q", k, got.body[k], v)
		}
	}
	if number(got.body["start_time"]) != "1700000000" || number(got.body["file_size"]) != "20680" {
		t.Errorf("start_time、file_size = %v、%v", got.body["start_time"], got.body["file_size"])
	}
	if f, err := strconv.ParseFloat(number(got.body["time_len"]), 64); err != nil || f != float64(float32(2.87)) {
		t.Errorf("time_len = %v（%v），期望单精度 2.87 换算成双精度", got.body["time_len"], err)
	}
	if got.header.Get("X-VHOST") != "__defaultVhost__" || got.body["mediaServerId"] == nil {
		t.Errorf("请求头或 mediaServerId 不对：%v %v", got.header, got.body["mediaServerId"])
	}
}

// TestRecordTsDisabled 总开关关闭或地址为空时不发请求。
func TestRecordTsDisabled(t *testing.T) {
	r := newReceiver(t)
	off := newConfig(t, map[string]string{"hook.enable": "0", "hook.on_record_ts": r.srv.URL + "/ts"})
	New(off, nil).RecordTs(context.Background(), recordSample())
	empty := newConfig(t, map[string]string{"hook.enable": "1", "hook.on_record_ts": ""})
	New(empty, nil).RecordTs(context.Background(), recordSample())
	if r.count() != 0 {
		t.Fatalf("不该发请求：%d", r.count())
	}
}

// TestRecordMp4Body on_record_mp4 的请求体字段和 on_record_ts 一致，发往 hook.on_record_mp4 配置的地址。
func TestRecordMp4Body(t *testing.T) {
	r := newReceiver(t)
	cfg := newConfig(t, map[string]string{"hook.enable": "1", "hook.on_record_mp4": r.srv.URL + "/mp4", "hook.retry": "0"})
	New(cfg, nil).RecordMp4(context.Background(), recordSample())
	r.waitN(t, 1)
	got := r.at(0)
	if got.body["file_name"] != "2026-12-18/23/28-06_0.ts" || got.body["stream"] != "s" || number(got.body["file_size"]) != "20680" {
		t.Errorf("请求体不对：%v", got.body)
	}
}

// TestRecordMp4Disabled 总开关关闭或地址为空时不发请求。
func TestRecordMp4Disabled(t *testing.T) {
	r := newReceiver(t)
	off := newConfig(t, map[string]string{"hook.enable": "0", "hook.on_record_mp4": r.srv.URL + "/mp4"})
	New(off, nil).RecordMp4(context.Background(), recordSample())
	empty := newConfig(t, map[string]string{"hook.enable": "1", "hook.on_record_mp4": ""})
	New(empty, nil).RecordMp4(context.Background(), recordSample())
	if r.count() != 0 {
		t.Fatalf("不该发请求：%d", r.count())
	}
}
