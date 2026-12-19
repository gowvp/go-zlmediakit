package record

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/media"
)

// TestRecordFastStart 在配置开关两侧各写一次真实录像，直接核对索引和媒体数据的先后。
// 允许超长：每个配置用同一段样片依次核对目录、停止后的关键帧和索引位置，便于定位对应的文件。
func TestRecordFastStart(t *testing.T) {
	src := loadFLVSource(t, filepath.Join(mediaDir, "h264_aac.mp4"))
	for _, flag := range []string{"0", "1"} {
		t.Run(flag, func(t *testing.T) {
			root := t.TempDir()
			cfg := config.New()
			if _, err := cfg.Update(map[string]string{keyFastStart: flag, keyAppName: "clips", keyMP4SavePath: root}, nil, filepath.Join(root, "config.ini")); err != nil {
				t.Fatal(err)
			}
			env := Env{Config: cfg, AbsolutePath: func(rel, base string) string { return filepath.ToSlash(filepath.Join(base, rel)) + "/" }}
			r := env.newRecorder(media.MediaTuple{App: "live", Stream: "cam"}, media.ProtocolOption{})
			for _, tr := range src.tracks {
				r.AddTrack(tr)
			}
			for _, item := range src.frames {
				r.InputFrame(item.frame)
			}
			r.Close()
			for _, item := range src.frames {
				if item.frame.IsKey() {
					r.InputFrame(item.frame)
					break
				}
			}
			if r.cur != nil {
				r.Close()
				t.Fatal("停止后迟到的关键帧重新创建了录像文件")
			}
			paths, err := filepath.Glob(filepath.Join(root, "clips", "live", "cam", "*", "*.mp4"))
			if err != nil || len(paths) != 1 {
				t.Fatalf("录像路径 %v %v", paths, err)
			}
			data, err := os.ReadFile(paths[0])
			if err != nil {
				t.Fatal(err)
			}
			moov, mdat := bytes.Index(data, []byte("moov")), bytes.Index(data, []byte("mdat"))
			if moov < 0 || mdat < 0 || (moov < mdat) != (flag == "1") {
				t.Fatalf("fastStart=%s moov=%d mdat=%d", flag, moov, mdat)
			}
		})
	}
}
