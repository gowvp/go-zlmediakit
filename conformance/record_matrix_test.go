package conformance

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/tools/mediadiff/probe"
)

// matrixPause 跨过事件录制的直播兜底超时，确认点播使用媒体时间。
const (
	matrixPause = 4600 * time.Millisecond
	// PLAY 的秒数保留两位小数，在 90kHz 下舍入误差不超过 450 个刻度。
	matrixNTPClock = 90000
	matrixRounding = matrixNTPClock / 200
	// 44.1kHz 的 1024 个样点约 23.22ms，换成整数毫秒后相邻两包最多差 24ms。
	matrixMaxAudioGap = 24
	// 固定 18 秒的输入必须跨过默认 15 秒的 RTMP 保活期。
	matrixDuration  = 18 * time.Second
	matrixKeepalive = 15 * time.Second
)

// TestRecordMatrixVOD 让跳转和暂停用不同进程，避免两个读者共用一条点播时间线。
func TestRecordMatrixVOD(t *testing.T) {
	harness.RequireFFmpeg(t)
	t.Run("seek", matrixSeek)
	t.Run("pause", matrixPauseResume)
}

// matrixSeek 用亮度递增的纯视频源，核对整秒、非关键帧和倒回三个位置的实际画面。
func matrixSeek(t *testing.T) {
	srv := harness.StartServer(t, harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{
		hlsOverlay("protocol", "mp4_save_path", "./fixture"), hlsOverlay("record", "sampleMS", "40"), hlsOverlay("protocol", "add_mute_audio", "0"),
	}})
	installMarker(t, srv)
	p := openMarker(t, harness.ServerAddr(srv, srv.Ports().RTSP), "/record/control.mp4")
	p.play("", "")
	p.frames(3)
	for _, step := range []struct {
		query string
		want  float64
	}{{"10", 10}, {"5.3", 6}, {"2", 2}} {
		if got := p.play(step.query, ""); got != step.want {
			t.Fatalf("请求 %s，响应 %g，期望 %g", step.query, got, step.want)
		}
		p.frames(3)
		p.check(step.want + 0.2)
	}
	p.request("TEARDOWN", 200)
}

// 允许超长：在一个会话里依次记录暂停、录制、续播与解码，避免重连改变时间基准。
// matrixPauseResume 先从同一双轨源读取真实视频，再让事件录像跨过暂停区间。
func matrixPauseResume(t *testing.T) {
	srv, h := taskServer(t)
	dir := filepath.Join(t.TempDir(), "fixture")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(dir, "pause.mp4")
	if err := harness.GenerateFile(t.Context(), src, harness.StreamSpec{Video: "h264", Audio: "aac", FPS: taskFPS, Duration: 5 * time.Second}); err != nil {
		t.Fatal(err)
	}
	if err := harness.InstallFixture(t.Context(), srv, dir); err != nil {
		t.Fatal(err)
	}
	taskAPI(t, srv, "loadMP4File", "file_path", "fixture/pause.mp4", "enable_hls", "0")
	waitTracksReady(t, srv, recordLiveStream)
	p := openMarker(t, harness.ServerAddr(srv, srv.Ports().RTSP), "/live/"+recordLiveStream)
	p.request("PLAY", 200)
	p.frames(3)
	p.request("PAUSE", 200)
	begin := time.Now()
	before := recordPosition(t, srv)
	taskClip(t, srv, "paused", 3000, 900)
	latest := matrixPendingPackets(t, p)
	if after := recordPosition(t, srv); after != before {
		t.Fatalf("暂停后仍在推进 %v → %v", before, after)
	}
	resume := p.request("PLAY", 200)
	span, found := resume.Header("Range")
	var pos float64
	if _, err := fmt.Sscanf(span, "npt=%f-", &pos); !found || err != nil || float64(latest) > pos*matrixNTPClock+matrixRounding {
		t.Fatalf("暂停点之后仍有视频 RTP=%d，恢复 %q %v", latest, span, err)
	}
	t.Logf("暂停点 %v，持续 %s，恢复范围 %q", before, time.Since(begin), span)
	p.frames(3)
	clip := taskDecode(t, srv, "paused", 0.9, 3)
	checkPausedAudio(t, src, clip)
	p.request("TEARDOWN", 200)
	if len(h.Records()) != 0 {
		t.Fatal("事件录像触发了连续录像回调")
	}
}

// recordPosition 用视频和音频的累计帧数定位操作时刻，不依赖 HTTP 调用延迟。
func recordPosition(t *testing.T, srv harness.Server) [2]int {
	t.Helper()
	tracks, ok := taskAPI(t, srv, "getMediaInfo")["tracks"].([]any)
	if !ok || len(tracks) != 2 {
		t.Fatalf("双轨状态缺失 %v", tracks)
	}
	var n [2]int
	for _, tr := range tracks {
		m := tr.(map[string]any)
		idx := int(m["codec_type"].(float64))
		if idx < 0 || idx >= len(n) {
			t.Fatalf("轨道类型异常 %v", idx)
		}
		n[idx] = int(m["frames"].(float64))
	}
	return n
}

// packetSeries 对短片的每个音频包取摘要和 PTS，O(n) 扫描以定位中途缺样。
func packetSeries(t *testing.T, file string) ([][32]byte, []int64) {
	t.Helper()
	m, err := probe.Run(t.Context(), file, probe.Options{ShowData: true})
	if err != nil {
		t.Fatal(err)
	}
	audio := muteFirstIndex(m, "audio")
	var hashes [][32]byte
	var pts []int64
	for _, p := range m.Packets {
		if p.Stream != audio {
			continue
		}
		if !p.HasPTS || len(p.Data) == 0 {
			t.Fatalf("音频包内容或 PTS 缺失 %+v", p)
		}
		hashes = append(hashes, sha256.Sum256(p.Data))
		pts = append(pts, p.PTSMs)
	}
	return hashes, pts
}

// checkPausedAudio 从源片定位首包后逐一检查，区分预卷变化和中途丢包。
func checkPausedAudio(t *testing.T, src, clip string) {
	t.Helper()
	want, sourcePTS := packetSeries(t, src)
	got, pts := packetSeries(t, clip)
	if len(got) < 2 {
		t.Fatal("恢复后音频包不足")
	}
	start := slices.Index(want, got[0])
	if start < 0 || start+len(got) > len(want) || !slices.Equal(want[start:start+len(got)], got) {
		t.Fatalf("音频不连续，源片起点 %d，包数 %d", start, len(got))
	}
	t.Logf("源 AAC 首末 PTS=%d..%dms", sourcePTS[start], sourcePTS[start+len(got)-1])
	for i := 1; i < len(pts); i++ {
		if gap := pts[i] - pts[i-1]; gap < 0 || gap > matrixMaxAudioGap {
			t.Fatalf("第 %d 个 AAC 间距 %dms", i, gap)
		}
	}
	pcm := segmentOutput(t, clip, "-map", "0:a", "-f", "s16le", "-")
	t.Logf("AAC 命中源 %d..%d，PTS(ms)=%v，解码 %d 样点，逐包摘要 %x", start, start+len(got)-1, pts, len(pcm)/2, got)
	// 把原 AAC 载荷从毫秒时基的 MP4 中取出，确认所有样本都能按真实采样率解码。
	adts := filepath.Join(t.TempDir(), "payload.aac")
	data := segmentOutput(t, clip, "-map", "0:a", "-c:a", "copy", "-f", "adts", "-")
	if err := os.WriteFile(adts, data, 0o600); err != nil {
		t.Fatal(err)
	}
	raw := segmentOutput(t, adts, "-map", "0:a", "-f", "s16le", "-")
	offset := bytes.Index(raw, pcm)
	t.Logf("原始 ADTS %d 样点，默认播放剪除头 %d 尾 %d", len(raw)/2, offset/2, (len(raw)-len(pcm)-offset)/2)
	if len(raw) != len(got)*segmentSamples*2 || offset < 0 || len(raw)-len(pcm) >= segmentSamples*2 {
		t.Fatalf("AAC 解码样点数不符 %d 包 %d 字节", len(got), len(pcm))
	}
}

// TestRecordMatrixTLS 在双轨输入上同时打开四类输出。停推后按原名再发，不能读到前一轮文件或残留状态。
func TestRecordMatrixTLS(t *testing.T) {
	harness.RequireFFmpeg(t)
	h := harness.StartHookServer(t)
	srv := harness.StartServer(t, harness.StartOptions{Hook: h, HookNames: []string{"on_record_mp4"}, ExtraOverlays: []harness.ConfigOverlay{
		hlsOverlay("protocol", "enable_hls_fmp4", "0"), hlsOverlay("protocol", "enable_ts", "0"),
		hlsOverlay("protocol", "enable_fmp4", "0"), hlsOverlay("protocol", "continue_push_ms", "0"),
		hlsOverlay("hls", "segDur", "1"), hlsOverlay("hls", "deleteDelaySec", "0"),
	}})
	for round := range 2 {
		matrixOutputs(t, srv)
		calls, err := h.WaitFor(recordHookPath, round+1, recordLiveWait)
		if err != nil || len(calls) != round+1 {
			t.Fatalf("第 %d 轮回调数 %d，错误 %v", round+1, len(calls), err)
		}
		clip := checkRecordFile(t, srv, "flv41", calls[round].Body)
		checkRecordClock(t, clip)
	}
}

// matrixOutputs 在录像未停止时打开 HTTPS 和 WSS 读者，随后逐一关闭，核对原始流状态。
func matrixOutputs(t *testing.T, srv harness.Server) {
	t.Helper()
	p := recordLivePush(t, srv, "flv41")
	for _, typ := range []string{"1", "2", "3", "4"} {
		recordLiveControl(t, srv, "flv41", typ, "off")
		recordLiveControl(t, srv, "flv41", typ, "startRecord")
		recordLiveControl(t, srv, "flv41", typ, "on")
	}
	for _, schema := range []string{"hls.fmp4", "ts", "fmp4"} {
		waitRecordSource(t, srv, "flv41", schema, true)
	}
	matrixTLSReaders(t, srv)
	recordLiveDecode(t, srv, "/live/flv41/hls.fmp4.m3u8")()
	for _, typ := range []string{"4", "3", "2", "1"} {
		recordLiveControl(t, srv, "flv41", typ, "stopRecord")
		recordLiveControl(t, srv, "flv41", typ, "off")
	}
	for _, schema := range []string{"hls.fmp4", "ts", "fmp4"} {
		waitRecordSource(t, srv, "flv41", schema, false)
	}
	if err := p.Stop(); err != nil {
		t.Fatal(err)
	}
	waitRecordSource(t, srv, "flv41", "rtmp", false)
}

// matrixPendingPackets 读完 PAUSE 前已排队的视频，再要求连续静默 4.6 秒。
// PLAY 把秒保留两位，调用方用半个末位单位（450 个视频时钟刻度）核对残留帧没有越过暂停点。
func matrixPendingPackets(t *testing.T, p *markerReader) uint32 {
	t.Helper()
	var latest uint32
	start := time.Now()
	for {
		f, err := p.ReadFrame(matrixPause)
		var timeout net.Error
		if errors.As(err, &timeout) && timeout.Timeout() {
			return latest
		}
		if err != nil || time.Since(start) > matrixPause {
			t.Fatalf("暂停后超时仍在发包或断开 %v", err)
		}
		if f.Channel == 0 {
			pkt := p.packet(f)
			latest = max(latest, pkt.Timestamp)
			t.Logf("PAUSE 应答后 %v 收到 RTP seq=%d ts=%d", time.Since(start), pkt.SequenceNumber, pkt.Timestamp)
		}
	}
}

// TestRecordMatrixCleanup 让双轨输入跨过默认 15 秒保活期，断流后等两个 HLS 索引和目录按默认回收期清理。
func TestRecordMatrixCleanup(t *testing.T) {
	harness.RequireFFmpeg(t)
	srv := harness.StartServer(t, harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{
		hlsOverlay("protocol", "continue_push_ms", "0"), hlsOverlay("protocol", "enable_hls_fmp4", "1"),
		hlsOverlay("protocol", "hls_save_path", "./www"), hlsOverlay("hls", "segDur", "1"),
	}})
	const dir = "/opt/media/bin/www/live/flv41/"
	start := time.Now()
	p, err := harness.PushRTMP(t.Context(), "rtmp://"+harness.ServerAddr(srv, srv.Ports().RTMP)+"/live/flv41", harness.StreamSpec{Video: "h264", Audio: "aac", Duration: matrixDuration})
	if err != nil {
		t.Fatal(err)
	}
	waitTracksReady(t, srv, "flv41")
	for _, name := range []string{"hls.m3u8", "hls.fmp4.m3u8"} {
		if _, err := checkHLSContainer(t, srv, name); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.Wait(); err != nil {
		t.Fatalf("有限源中断 %v %s", err, p.Logs())
	}
	if time.Since(start) < matrixKeepalive {
		t.Fatal("尚未跨过保活期")
	}
	end := time.Now()
	waitRecordSource(t, srv, "flv41", "rtmp", false)
	for _, name := range []string{"hls.m3u8", "hls.fmp4.m3u8"} {
		index := hlsWaitFile(t, srv, dir+name, func(s string) bool { return strings.Contains(s, "#EXT-X-ENDLIST") })
		t.Logf("断流后 %s 末尾索引 %s", name, index)
	}
	if err := hlsWaitGone(t, srv, dir+"hls.m3u8"); err != nil {
		t.Fatal(err)
	}
	t.Logf("推流 %v，断开至目录消失 %v", end.Sub(start), time.Since(end))
}

// matrixTLSReaders 按协议逐路检查真实转封装内容，四个输出在整个期间保持打开。
func matrixTLSReaders(t *testing.T, srv harness.Server) {
	t.Helper()
	for _, scheme := range []string{"https", "wss"} {
		for _, ext := range []string{"ts", "mp4"} {
			clip := tsClip
			if ext == "mp4" {
				clip = mp4Clip
			}
			sample, err := liveSample(t.Context(), srv, scheme, ext, clip)
			if err != nil {
				t.Fatal(err)
			}
			tracks, err := flvProbe(t, sample)
			if err != nil || len(tracks) != 2 || tracks[0].CodecName != "aac" || tracks[0].SampleRate != 44100 || tracks[1].CodecName != "h264" || tracks[1].Width != 320 || tracks[1].Height != 240 {
				t.Fatalf("%s %s 实解错误 %v %v", scheme, ext, tracks, err)
			}
			t.Logf("%s %s 实解 %d 字节 %v", scheme, ext, len(sample), tracks)
		}
	}
}
