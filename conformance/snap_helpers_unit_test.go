package conformance

import (
	"bytes"
	"image"
	"image/jpeg"
	"image/png"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// secretServer 只实现 Secret，用来测拼请求目标的函数；调用别的方法会因为内嵌的接口为空而 panic，正好暴露误用。
type secretServer struct{ harness.Server }

// Secret 返回一个带空格和特殊字符的密钥，检查编码。
func (secretServer) Secret() string { return "a b&c=d" }

// snapImageBytes 生成一张 w 乘 h 的图片，按 format（jpeg 或 png）编码。
func snapImageBytes(t *testing.T, format string, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	var err error
	if format == "jpeg" {
		err = jpeg.Encode(&buf, img, nil)
	} else {
		err = png.Encode(&buf, img)
	}
	if err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestSnapTarget 请求目标里参数按给定顺序排列、空格编成 %20（不是加号）、特殊字符被转义，secret 总在最前面。
func TestSnapTarget(t *testing.T) {
	got := snapTarget(secretServer{}, "getSnap", "url", "http://h/a b?x=1&y=2", "timeout_sec", "-1")
	want := "/index/api/getSnap?secret=a%20b%26c%3Dd&url=http%3A%2F%2Fh%2Fa%20b%3Fx%3D1%26y%3D2&timeout_sec=-1"
	if got != want {
		t.Fatalf("目标 = %q，期望 %q", got, want)
	}
	if got := snapTarget(secretServer{}, "deleteSnapDirectory"); got != "/index/api/deleteSnapDirectory?secret=a%20b%26c%3Dd" {
		t.Fatalf("没有参数时的目标 = %q", got)
	}
}

// TestSnapKind 能认出 JPEG、PNG（带尺寸）、UTF-8 文本（含中文和换行）；二进制、含控制字符的、空内容都算 other。
func TestSnapKind(t *testing.T) {
	cases := []struct {
		name         string
		body         []byte
		kind         string
		width, heigh int
	}{
		{"jpeg", snapImageBytes(t, "jpeg", 7, 5), "jpeg", 7, 5},
		{"png", snapImageBytes(t, "png", 3, 9), "png", 3, 9},
		{"文本", []byte("wait work poller\r\n中文\t结尾"), "text", 0, 0},
		{"含控制字符", []byte("abc\x00def"), "other", 0, 0},
		{"非法 UTF-8", []byte{0xff, 0xfe, 'a'}, "other", 0, 0},
		{"空", nil, "other", 0, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			kind, w, h := snapKind(c.body)
			if kind != c.kind || w != c.width || h != c.heigh {
				t.Fatalf("得到 %s %dx%d，期望 %s %dx%d", kind, w, h, c.kind, c.width, c.heigh)
			}
		})
	}
}

// TestSnapMaskRange 只有整体大小等于完整截图大小时才换成占位；星号区间也要换；别的头和对不上的大小原样保留。
func TestSnapMaskRange(t *testing.T) {
	cases := []struct{ name, header, value, want string }{
		{"区间", "Content-Range", "bytes 0-9/1234", "bytes 0-9/<size>"},
		{"星号", "Content-Range", "bytes */1234", "bytes */<size>"},
		{"大小对不上", "Content-Range", "bytes 0-9/999", "bytes 0-9/999"},
		{"不是 Content-Range", "Content-Type", "bytes 0-9/1234", "bytes 0-9/1234"},
		{"格式不对", "Content-Range", "items 0-9/1234", "items 0-9/1234"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := snapMaskRange(c.header, c.value, 1234); got != c.want {
				t.Fatalf("得到 %q，期望 %q", got, c.want)
			}
		})
	}
	if got := snapMaskRange("Content-Range", "bytes 0-9/1234", 0); got != "bytes 0-9/1234" {
		t.Fatalf("没给完整大小时不应替换，得到 %q", got)
	}
}

// TestSnapHeaderDoc Date、Connection、Keep-Alive 不记；成功的 JPEG 不记 Content-Length；别的响应头照记。
func TestSnapHeaderDoc(t *testing.T) {
	f := snapFetched{header: http.Header{
		"Date": {"x"}, "Connection": {"close"}, "Keep-Alive": {"t"}, "Content-Length": {"5"},
		"Content-Type": {"image/jpeg"}, "Server": {"ZLM"},
	}}
	if got, want := snapHeaderDoc(f, "jpeg", 0), map[string]any{"Content-Type": "image/jpeg", "Server": "ZLM"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("jpeg: %v，期望 %v", got, want)
	}
	if got := snapHeaderDoc(f, "text", 0); got["Content-Length"] != "5" || len(got) != 3 {
		t.Fatalf("文本应当保留 Content-Length，得到 %v", got)
	}
}

// TestSnapHeaderDocSetCookie 未登录的 Set-Cookie（随机值和过期时间）要抹成占位后记进文档，
// 这样官方版金样里能看到「接口响应带 Cookie」这个对外表现；结构不对的 Set-Cookie 原样记，不会被悄悄抹掉。
func TestSnapHeaderDocSetCookie(t *testing.T) {
	f := snapFetched{header: http.Header{"Set-Cookie": {"ZLM_UNLOGIN=0123abcd;expires=Fri, Dec 18 2026 04:59:16 GMT;path=/"}}}
	if got := snapHeaderDoc(f, "text", 0)["Set-Cookie"]; got != "ZLM_UNLOGIN=<cookie>;expires=<date>;path=/" {
		t.Fatalf("未登录 Cookie 应当抹成占位，得到 %v", got)
	}
	other := snapFetched{header: http.Header{"Set-Cookie": {"session=abc; HttpOnly"}}}
	if got := snapHeaderDoc(other, "text", 0)["Set-Cookie"]; got != "session=abc; HttpOnly" {
		t.Fatalf("别的 Cookie 应当原样记录，得到 %v", got)
	}
	if got := snapMaskUnloginCookie("ZLM_UNLOGIN=x;expires=y;path=/sub"); got != "ZLM_UNLOGIN=x;expires=y;path=/sub" {
		t.Fatalf("path 不是根目录的 Cookie 不应被抹掉，得到 %v", got)
	}
}

// TestSnapDoc JPEG 只记格式和尺寸；默认截图和仓库里的 logo 一样才记 default_snap 为真；文本原样记；超长文本截断并注明长度。
func TestSnapDoc(t *testing.T) {
	logo := snapImageBytes(t, "png", 4, 4)
	logoSum := snapSum(logo)
	jpegDoc := snapDoc(snapFetched{status: 200, body: snapImageBytes(t, "jpeg", 8, 6)}, logoSum)
	if jpegDoc["image"] != "8x6" || jpegDoc["kind"] != "jpeg" || jpegDoc["default_snap"] != nil {
		t.Fatalf("jpeg 文档 = %v", jpegDoc)
	}
	if doc := snapDoc(snapFetched{status: 200, body: logo}, logoSum); doc["default_snap"] != true || doc["image"] != "4x4" {
		t.Fatalf("默认截图文档 = %v", doc)
	}
	if doc := snapDoc(snapFetched{status: 200, body: logo[:len(logo)-1]}, logoSum); doc["kind"] != "png" || doc["default_snap"] != false {
		t.Fatalf("少一个字节的 PNG 能读出尺寸，但不是默认截图，得到 %v", doc)
	}
	other := snapImageBytes(t, "png", 5, 5)
	if doc := snapDoc(snapFetched{status: 200, body: other}, logoSum); doc["default_snap"] != false {
		t.Fatalf("别的 PNG 不是默认截图，得到 %v", doc)
	}
	long := strings.Repeat("x", snapTextLimit+10)
	doc := snapDoc(snapFetched{status: 404, body: []byte(long)}, logoSum)
	if text, _ := doc["text"].(string); !strings.HasSuffix(text, "（共 1034 字节）") || !strings.HasPrefix(text, strings.Repeat("x", 10)) {
		t.Fatalf("长文本 = %q", text)
	}
}

// TestSnapWalk 目录整理：md5 目录名换成标签，截图文件名里的时间戳换成占位并收集起来，空文件加（空），
// 临时文件保留 .tmp 后缀但不算截图时间戳，没有登记的目录名原样保留，条目按文本排序。
func TestSnapWalk(t *testing.T) {
	root := t.TempDir()
	write := func(rel, content string) {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("aaa/200.jpeg", "x")
	write("aaa/100.jpeg", "x")
	write("aaa/300.jpeg.tmp", "x")
	write("bbb/400.jpeg", "")
	write("other/readme.txt", "x")
	tree, err := snapWalk(root, map[string]string{"aaa": "first", "bbb": "second"})
	if err != nil {
		t.Fatal(err)
	}
	wantEntries := []string{
		"first/", "first/<ts>.jpeg", "first/<ts>.jpeg", "first/<ts>.jpeg.tmp",
		"other/", "other/readme.txt", "second/", "second/<ts>.jpeg（空）",
	}
	if !tree.exists || !reflect.DeepEqual(tree.entries, wantEntries) {
		t.Fatalf("条目 = %q，期望 %q", tree.entries, wantEntries)
	}
	if want := map[string][]int64{"first": {100, 200}, "second": {400}}; !reflect.DeepEqual(tree.stamps, want) {
		t.Fatalf("时间戳 = %v，期望 %v", tree.stamps, want)
	}
	if got := firstStamp(tree, "first"); got != 100 || firstStamp(tree, "none") != 0 {
		t.Fatalf("firstStamp = %d", got)
	}
}

// TestSnapLogDoc 日志头按回车换行拆开且保留空行，进程号、截图临时文件的时间戳、已知的地址和路径都换成占位；
// 头部之后是 ffmpeg 输出记成 ffmpeg，没有输出记成 none，别的短文本原样记；没有头部的文件整体当原文记。
func TestSnapLogDoc(t *testing.T) {
	norm := newSnapNormalizer("/usr/bin/ffmpeg", "<bin>", "http://h:1/a.mp4", "<url:a>")
	head := "\r\n#### pid=19,cmd=/usr/bin/ffmpeg -i http://h:1/a.mp4 /w/1234567890.jpeg.tmp #####\r\n\r\n#### args #####\r\narg[0]: /usr/bin/ffmpeg\r\narg[1]: null\r\n\r\n"
	wantHead := []string{
		"", "#### pid=<pid>,cmd=<bin> -i <url:a> /w/<ts>.jpeg.tmp #####", "", "#### args #####",
		"arg[0]: <bin>", "arg[1]: null", "", "",
	}
	doc := snapLogDoc("ffmpeg.log.19", head+snapLogEnd+"ffmpeg version 6.1.1 ...", norm)
	if doc["name"] != "ffmpeg.log.<pid>" || doc["output"] != "ffmpeg" || !reflect.DeepEqual(doc["header"], wantHead) {
		t.Fatalf("文档 = %#v", doc)
	}
	if doc := snapLogDoc("custom.log.7", head+snapLogEnd, norm); doc["output"] != "none" || doc["name"] != "custom.log.<pid>" {
		t.Fatalf("没有输出: %#v", doc)
	}
	if doc := snapLogDoc("x.1", head+snapLogEnd+"execv process failed:-2\r\n", norm); doc["output"] != "execv process failed:-2\r\n" {
		t.Fatalf("启动失败原因: %#v", doc)
	}
	if doc := snapLogDoc("x.2", "no header at /usr/bin/ffmpeg", norm); doc["raw"] != "no header at <bin>" || doc["header"] != nil {
		t.Fatalf("没有头部: %#v", doc)
	}
}

// TestSnapDistinctQueries 检查查询串会被解码、排序、去重：同一段中文，原样发出和转成 %XX 发出得到同样的结果。
func TestSnapDistinctQueries(t *testing.T) {
	got := snapDistinctQueries([]string{"v=A102", "", "%E5%90%8D=%E4%B8%AD%E6%96%87", "名=中文", "a=1&b=$(id);c", "v=A102"})
	want := []string{"", "a=1&b=$(id);c", "v=A102", "名=中文"}
	if !slices.Equal(got, want) {
		t.Fatalf("得到 %q，期望 %q", got, want)
	}
	if got := snapDistinctQueries([]string{"%zz=1"}); !slices.Equal(got, []string{"%zz=1"}) {
		t.Fatalf("解码不了的查询串应原样保留，得到 %q", got)
	}
	if got := snapDistinctQueries(nil); len(got) != 0 {
		t.Fatalf("没有查询串时应得到空列表，得到 %q", got)
	}
}
