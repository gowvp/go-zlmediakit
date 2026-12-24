package conformance

import (
	"context"
	"os/exec"
	"regexp"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// TestRTMPSharedNALCodecs 验证原始RTMP及跨协议RTSP都能真实解码共享NAL，覆盖AVC和HEVC。
func TestRTMPSharedNALCodecs(t *testing.T) {
	harness.RequireFFmpeg(t)
	for _, codec := range []string{"h264", "h265"} {
		t.Run(codec, func(t *testing.T) {
			srv := harness.StartServer(t, harness.StartOptions{})
			stream := "shared-" + codec
			u := "rtmp://" + harness.ServerAddr(srv, srv.Ports().RTMP) + "/live/" + stream
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			p, err := harness.PushRTMP(ctx, u, harness.StreamSpec{Video: codec, Audio: "aac", Width: 640, Height: 360, FPS: 25})
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := p.Stop(); err != nil {
					t.Errorf("停止推流: %v %s", err, p.Logs())
				}
			}()
			if ok, tracks := waitMediaInfoTracks(srv, stream); !ok {
				t.Fatalf("RTSP源未就绪（%v）: %s", tracks, p.Logs())
			}
			for _, dst := range []string{u, "rtsp://" + harness.ServerAddr(srv, srv.Ports().RTSP) + "/live/" + stream} {
				args := []string{"-v", "error", "-analyzeduration", "1000000", "-read_intervals", "%+1", "-count_frames", "-show_entries", "stream=codec_name,width,height,nb_read_frames", "-of", "compact"}
				if dst != u {
					args = append(args, "-rtsp_transport", "tcp")
				}
				out, err := exec.CommandContext(ctx, "ffprobe", append(args, dst)...).CombinedOutput()
				video := codec
				if codec == "h265" {
					video = "hevc"
				}
				if err != nil || !regexp.MustCompile(`codec_name=`+video+`\|width=640\|height=360\|nb_read_frames=[1-9][0-9]+`).Match(out) || !regexp.MustCompile(`codec_name=aac\|nb_read_frames=[1-9][0-9]+`).Match(out) {
					t.Fatalf("%s %s 双轨解码失败：%v %s", codec, dst, err, out)
				}
				t.Logf("%s %s %s", codec, dst, out)
			}
		})
	}
}
