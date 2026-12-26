package conformance

import (
	"fmt"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
)

// opusFourCC 是增强 RTMP 元数据中 Opus 的四字符编码。
const opusFourCC = 0x4f707573

// publishDomain 给两个同名流送不同音轨，保证查询确实按域名隔离。
func publishDomain(t *testing.T, srv harness.Server, host string, opus bool) {
	t.Helper()
	s := rtmpPublisher(t, srv, "shared?vhost="+host)
	meta, config := w.Metadata(), w.AACConfig()
	if opus {
		meta = w.MetadataFor(w.P("videocodecid", w.Num(7)), w.P("audiocodecid", w.Num(opusFourCC)))
		config = w.OpusConfigEnhanced()
	}
	s.Send(w.Msg{Type: w.TypeData, Stream: w.MediaStream, Payload: w.SetDataFrame(meta)}, 4)
	s.Send(w.Msg{Type: w.TypeVideo, Stream: w.MediaStream, Payload: w.H264Config()}, 7)
	s.Send(w.Msg{Type: w.TypeAudio, Stream: w.MediaStream, Payload: config}, 6)
	s.Send(w.Msg{Type: w.TypeVideo, Stream: w.MediaStream, Payload: w.H264Key()}, 7)
	for i := range 3 {
		frame := w.AACFrame()
		if opus {
			frame = w.OpusFrameEnhanced(i + 1)
		}
		s.Send(w.Msg{Type: w.TypeAudio, Stream: w.MediaStream, Timestamp: uint32(i * 20), Payload: frame}, 6)
	}
	s.Drain("写入", w.Quiet(rtmpQuiet))
	if s.Closed() || s.Err() != nil {
		t.Fatalf("%s 发布失败 %v", host, s.Err())
	}
}

// domainTracks 同时检查域名、音视频编码和采样率，不把列表条数当作内容正确的依据。
func domainTracks(t *testing.T, srv harness.Server, host string) []any {
	t.Helper()
	r := shellAPI(t, srv, "getMediaList", "schema", "rtmp", "vhost", host, "app", "live", "stream", "shared")
	rows, ok := r["data"].([]any)
	if !ok || len(rows) != 1 {
		t.Fatalf("%s 查询失败 %v", host, r)
	}
	src := rows[0].(map[string]any)
	if src["vhost"] != host {
		t.Fatalf("查到另一域名 %v", src)
	}
	var tracks []any
	for _, raw := range src["tracks"].([]any) {
		tr := raw.(map[string]any)
		tracks = append(tracks, []any{tr["codec_id_name"], tr["sample_rate"], tr["ready"]})
	}
	if len(tracks) != 2 {
		t.Fatalf("%s 不是双轨 %v", host, tracks)
	}
	return tracks
}

// TestRTMPDomains 逐一关掉同名流，重复关闭不能影响另一域名的播放和查询。
func TestRTMPDomains(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "打开虚拟主机并按域名关流", Start: harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("general", "enableVhost", "1")}}})
	c.Doc("同名流隔离和 Opus 轨道", func(srv harness.Server) (any, error) {
		const first, second = "a.example", "b.example"
		publishDomain(t, srv, first, false)
		publishDomain(t, srv, second, true)
		out := []any{domainTracks(t, srv, first), domainTracks(t, srv, second)}
		for _, host := range []string{first, first, second} {
			res := shellAPI(t, srv, "close_streams", "schema", "rtmp", "vhost", host, "app", "live", "stream", "shared", "force", "1")
			if res["code"] != float64(0) {
				return nil, fmt.Errorf("关闭 %s 失败 %v", host, res)
			}
			out = append(out, res)
			if host == first {
				out = append(out, domainTracks(t, srv, second), playbackTracks(t, srv, "shared?vhost="+second))
			}
		}
		return out, srv.Alive()
	})
}
