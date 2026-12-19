package hlsplayer

import "testing"

// TestParseM3U8_live 覆盖直播列表：EXTINF、TARGETDURATION、MEDIA-SEQUENCE、ENDLIST 缺失表示直播。
func TestParseM3U8_live(t *testing.T) {
	raw := "#EXTM3U\n#EXT-X-VERSION:4\n#EXT-X-TARGETDURATION:3\n#EXT-X-MEDIA-SEQUENCE:10\n#EXTINF:2.5,\nseg0.ts\n#EXTINF:3.0,\nseg1.ts\n"
	pl, err := ParseM3U8("http://h/live/hls.m3u8", raw)
	if err != nil || !pl.IsM3U8 || !pl.Live || pl.TargetDur != 3 || pl.Sequence != 10 {
		t.Fatalf("pl=%+v err=%v", pl, err)
	}
	if len(pl.Segments) != 2 || pl.Segments[0].URL != "http://h/live/seg0.ts" {
		t.Fatalf("segments=%+v", pl.Segments)
	}
}

// TestParseM3U8_vod ENDLIST 表示点播，累计总时长。
func TestParseM3U8_vod(t *testing.T) {
	raw := "#EXTM3U\n#EXT-X-TARGETDURATION:2\n#EXTINF:1,\na.ts\n#EXT-X-ENDLIST\n"
	pl, err := ParseM3U8("http://x/m.m3u8", raw)
	if err != nil || pl.Live || pl.TotalDuration != 1 {
		t.Fatalf("pl=%+v err=%v", pl, err)
	}
}

// TestParseM3U8_variant 主列表选最高带宽子 m3u8。
func TestParseM3U8_variant(t *testing.T) {
	raw := "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=128000\nlow.m3u8\n#EXT-X-STREAM-INF:BANDWIDTH=256000\nhigh.m3u8\n"
	pl, err := ParseM3U8("http://x/i.m3u8", raw)
	if err != nil || !pl.Inner || len(pl.Variants) != 2 || pl.Variants[1].URL != "http://x/high.m3u8" {
		t.Fatalf("pl=%+v err=%v", pl, err)
	}
}

// TestParseM3U8_discontinuity 记录 discontinuity 与 MAP。
func TestParseM3U8_discontinuity(t *testing.T) {
	raw := "#EXTM3U\n#EXT-X-MAP:URI=\"init.mp4\"\n#EXT-X-DISCONTINUITY\n#EXTINF:1,\ns.ts\n"
	pl, err := ParseM3U8("http://h/m.m3u8", raw)
	if err != nil || !pl.Discontinuity || pl.MapURI != "http://h/init.mp4" {
		t.Fatalf("pl=%+v err=%v", pl, err)
	}
}

// TestParseM3U8_notM3U8 没有 #EXTM3U 时报错。
func TestParseM3U8_notM3U8(t *testing.T) {
	_, err := ParseM3U8("http://h/", "not a playlist\n")
	if err != errNotM3U8 {
		t.Fatalf("err=%v", err)
	}
}
