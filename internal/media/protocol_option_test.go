package media

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/config"
)

// defaultOption 是官方 config.ini 里 [protocol] 章节的默认值（max_track 不在配置里，是代码里的默认 2）。
var defaultOption = ProtocolOption{
	ModifyStamp: ModifyStampRelative, EnableAudio: true, AddMuteAudio: true, ContinuePushMS: 15000,
	EnableHLS: true, EnableRTSP: true, EnableRTMP: true, EnableTS: true, EnableFMP4: true,
	MP4MaxSecond: 3600, MP4SavePath: "./mp4_root", HLSSavePath: "./hls_root", MaxTrack: 2,
}

// TestProtocolOptionDefaults 用默认配置创建的选项和官方 config.ini 的 [protocol] 默认值一致。
func TestProtocolOptionDefaults(t *testing.T) {
	got := NewProtocolOption(config.New().Snapshot())
	if got != defaultOption {
		t.Errorf("\n got %+v\nwant %+v", got, defaultOption)
	}
}

// loadINI 把 ini 文本载入新建的配置中心，返回快照。
func loadINI(t *testing.T, text string) *config.Snapshot {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.ini")
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	c := config.New()
	if _, err := c.Load(path); err != nil {
		t.Fatal(err)
	}
	return c.Snapshot()
}

// TestProtocolOptionFromConfig 配置文件里改过的值体现在选项里：布尔值按配置规则读（2 是假、true 是真），
// 数字读不出来是 0，配置里写了空串的键就是空串（和 Hook 响应「空值不覆盖」不同）。
func TestProtocolOptionFromConfig(t *testing.T) {
	snap := loadINI(t, "[protocol]\nenable_hls=0\nenable_mp4=true\nenable_rtsp=2\nmodify_stamp=1\ncontinue_push_ms=abc\nmp4_save_path=\nhls_save_path=/data/hls\nmax_track=5\nstream_replace=abc\n")
	got := NewProtocolOption(snap)
	want := defaultOption
	want.EnableHLS, want.EnableMP4, want.EnableRTSP = false, true, false
	want.ModifyStamp, want.ContinuePushMS = ModifyStampSystem, 0
	want.MP4SavePath, want.HLSSavePath, want.MaxTrack, want.StreamReplace = "", "/data/hls", 5, "abc"
	if got != want {
		t.Errorf("\n got %+v\nwant %+v", got, want)
	}
}

// TestProtocolOptionLoad 用 Hook 响应的键值覆盖：只覆盖给出且非空的键，其余保持；各类型的读取规则与配置一致。
func TestProtocolOptionLoad(t *testing.T) {
	o := defaultOption
	o.Load(map[string]string{
		"enable_audio": "0", "enable_hls": "", "auto_close": "1", "modify_stamp": "0", "paced_sender_ms": "50",
		"mp4_max_second": "60", "mp4_save_path": "/rec", "stream_replace": "new", "unknown_key": "x",
		"hls_demand": "true", "rtsp_demand": "false", "max_track": "-1",
	})
	want := defaultOption
	want.EnableAudio, want.AutoClose, want.ModifyStamp, want.PacedSenderMS = false, true, ModifyStampOff, 50
	want.MP4MaxSecond, want.MP4SavePath, want.StreamReplace = 60, "/rec", "new"
	want.HLSDemand = true
	want.MaxTrack = ^uint64(0) // 负数按补码回绕，和官方 variant 转换一致
	if o != want {
		t.Errorf("\n got %+v\nwant %+v", o, want)
	}
}

// TestProtocolOptionAllKeys 每个键都能被 Load 单独覆盖，防止漏接线：逐个键设成与默认值不同的值，选项必须变化。
func TestProtocolOptionAllKeys(t *testing.T) {
	flip := map[string]string{
		"modify_stamp": "0", "enable_audio": "0", "add_mute_audio": "0", "auto_close": "1", "continue_push_ms": "1", "paced_sender_ms": "1",
		"enable_hls": "0", "enable_hls_fmp4": "1", "enable_mp4": "1", "enable_rtsp": "0", "enable_rtmp": "0", "enable_ts": "0", "enable_fmp4": "0",
		"hls_demand": "1", "rtsp_demand": "1", "rtmp_demand": "1", "ts_demand": "1", "fmp4_demand": "1",
		"mp4_as_player": "1", "mp4_max_second": "1", "mp4_save_path": "x", "hls_save_path": "x", "stream_replace": "x", "max_track": "9",
	}
	if len(flip) != 24 {
		t.Fatalf("键数 = %d，官方 ProtocolOption 有 24 项", len(flip))
	}
	for k, v := range flip {
		o := defaultOption
		o.Load(map[string]string{k: v})
		if o == defaultOption {
			t.Errorf("键 %s 没有生效", k)
		}
	}
}
