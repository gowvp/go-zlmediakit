package httpx

import "testing"

// TestFileContentType 按扩展名查类型：不区分大小写、取最后一个点之后、没有点或不认识时是 text/plain。
func TestFileContentType(t *testing.T) {
	cases := map[string]string{
		"a.html":        "text/html",
		"A.HTML":        "text/html",
		"x/y.tar.gz":    FileContentType("z.gz"),
		"noext":         "text/plain",
		"a.unknownext":  "text/plain",
		"a.":            "text/plain",
		"/dir.d/noext":  "text/plain",
		"clip.mp4":      "video/mp4",
		"playlist.m3u8": "application/vnd.apple.mpegurl",
		"pic.JPG":       "image/jpeg",
	}
	for name, want := range cases {
		if got := FileContentType(name); got != want {
			t.Errorf("FileContentType(%q) = %q，期望 %q", name, got, want)
		}
	}
}
