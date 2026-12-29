//go:build zlmsoak

package harness

import (
	"context"
	"path/filepath"
	"testing"
)

// PushM5Sample 使用固定的双轨无 B 帧样片和当前测试的独立端口，让十路源只做封装，不争用编码器。
func PushM5Sample(t *testing.T, srv Server, stream string) *Pusher {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	input := filepath.Join(ModuleRoot(t), "testdata", "media", "h264_aac_nob.mp4")
	url := "rtmp://" + ServerAddr(srv, srv.Ports().RTMP) + "/live/" + stream
	p, err := startPusher(ctx, "ffmpeg", "-nostdin", "-v", "error", "-re", "-stream_loop", "-1", "-i", input, "-c", "copy", "-f", "flv", url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Stop(); err != nil {
			t.Errorf("回收推流 %s 失败 %v %s", stream, err, p.Logs())
		}
	})
	return p
}
