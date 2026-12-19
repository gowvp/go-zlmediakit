package ffmpeg

import "testing"

// TestWindowsProgram Windows 上要执行的程序取命令行的第一段：双引号开头取到下一个双引号，否则取到第一个空白。
func TestWindowsProgram(t *testing.T) {
	t.Parallel()
	cases := []struct{ in, want string }{
		{`ffmpeg.exe -i x`, "ffmpeg.exe"},
		{`"C:\Program Files\ffmpeg\ffmpeg.exe" -i "a b"`, `C:\Program Files\ffmpeg\ffmpeg.exe`},
		{"  \tffmpeg\t-i x", "ffmpeg"},
		{`"C:\no closing quote.exe -i x`, `C:\no closing quote.exe -i x`},
		{`ffmpeg`, "ffmpeg"},
		{``, ""},
		{`   `, ""},
	}
	for _, tc := range cases {
		if got := windowsProgram(tc.in); got != tc.want {
			t.Errorf("%q -> %q，期望 %q", tc.in, got, tc.want)
		}
	}
}
