package ffmpeg

import "testing"

// TestParseShellLike_cases 覆盖典型 ffmpeg 命令与引号转义，保证和上游切分一致。
func TestParseShellLike_cases(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in   string
		want []string
	}{
		{`/usr/bin/ffmpeg -i http://h/a.mp4 -y -f mjpeg -frames:v 1 -an /tmp/o.jpeg`, []string{
			"/usr/bin/ffmpeg", "-i", "http://h/a.mp4", "-y", "-f", "mjpeg", "-frames:v", "1", "-an", "/tmp/o.jpeg",
		}},
		{`"/usr/bin/ffmpeg" -i "http://h/a b.mp4" -y /tmp/o.jpeg`, []string{
			"/usr/bin/ffmpeg", "-i", "http://h/a b.mp4", "-y", "/tmp/o.jpeg",
		}},
		{`'a b' c`, []string{"a b", "c"}},
	}
	for _, tc := range cases {
		got := ParseShellLike(tc.in)
		if !got.OK {
			t.Fatalf("%q 解析失败: %s", tc.in, got.ErrorMsg)
		}
		if len(got.Args) != len(tc.want) {
			t.Fatalf("%q -> %v, 期望 %v", tc.in, got.Args, tc.want)
		}
		for i := range tc.want {
			if got.Args[i] != tc.want[i] {
				t.Fatalf("%q arg[%d]=%q 期望 %q", tc.in, i, got.Args[i], tc.want[i])
			}
		}
	}
}
