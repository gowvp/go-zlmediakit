package probe

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// TestReadBoxes_h264aac 读样片的盒子结构：顶层有 ftyp、moov、mdat，moov 下有两条 trak，
// 每条 trak 的 stbl 里有 stsd 和它的样本描述盒子。
func TestReadBoxes_h264aac(t *testing.T) {
	boxes, err := ReadBoxes(repoFile("testdata", "media", "h264_aac.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, b := range boxes {
		paths = append(paths, b.Path)
	}
	for _, want := range []string{"ftyp", "moov", "mdat", "moov/mvhd", "moov/trak/mdia/minf/stbl/stsd", "moov/trak/mdia/minf/stbl/stsd/avc1", "moov/trak/mdia/minf/stbl/stsd/mp4a"} {
		if !slices.Contains(paths, want) {
			t.Errorf("盒子列表里缺少 %s: %v", want, paths)
		}
	}
	if n := countOf(paths, "moov/trak"); n != 2 {
		t.Errorf("trak 个数 = %d，期望 2", n)
	}
	top := topLevel(paths)
	if top[0] != "ftyp" {
		t.Errorf("第一个顶层盒子 = %s，期望 ftyp", top[0])
	}
}

// countOf 统计路径出现的次数。
func countOf(paths []string, p string) int {
	n := 0
	for _, x := range paths {
		if x == p {
			n++
		}
	}
	return n
}

// topLevel 取出所有顶层（路径里没有斜杠）的盒子。
func topLevel(paths []string) []string {
	var out []string
	for _, p := range paths {
		if filepath.Base(p) == p {
			out = append(out, p)
		}
	}
	return out
}

// TestReadBoxes_missingFile 文件不存在时返回错误，不是空列表。
func TestReadBoxes_missingFile(t *testing.T) {
	if _, err := ReadBoxes(filepath.Join(t.TempDir(), "none.mp4")); err == nil {
		t.Fatal("文件不存在应当报错")
	}
}

// TestReadBoxes_notMP4 内容不是 MP4 时返回错误。
func TestReadBoxes_notMP4(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.mp4")
	if err := os.WriteFile(p, []byte("not an mp4 file at all"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadBoxes(p); err == nil {
		t.Fatal("不是 MP4 应当报错")
	}
}

// TestReadFileType_h264aac 样片的 ftyp 主品牌是 isom，兼容品牌里有 isom。
func TestReadFileType_h264aac(t *testing.T) {
	ft, err := ReadFileType(repoFile("testdata", "media", "h264_aac.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	if ft.Major != "isom" || !slices.Contains(ft.Compatible, "isom") {
		t.Fatalf("ftyp = %+v", ft)
	}
}

// TestReadConfigBoxes_h264aac 样片里有一个 avcC 和一个 esds，内容不为空，且 avcC 以 configurationVersion=1 开头，
// 路径都在各自的样本描述盒子下面。
func TestReadConfigBoxes_h264aac(t *testing.T) {
	cfgs, err := ReadConfigBoxes(repoFile("testdata", "media", "h264_aac.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, c := range cfgs {
		got[c.Path] = c.Hex
	}
	avcc := got["moov/trak/mdia/minf/stbl/stsd/avc1/avcC"]
	if len(avcc) < 2 || avcc[:2] != "01" {
		t.Errorf("avcC = %q，期望以 01 开头", avcc)
	}
	if got["moov/trak/mdia/minf/stbl/stsd/mp4a/esds"] == "" {
		t.Errorf("缺少 esds: %v", got)
	}
	if len(cfgs) != 2 {
		t.Errorf("配置盒子个数 = %d，期望 2", len(cfgs))
	}
}

// TestReadConfigBoxes_missingFile 文件不存在时返回错误，不能返回空列表。
func TestReadConfigBoxes_missingFile(t *testing.T) {
	if _, err := ReadConfigBoxes(filepath.Join(t.TempDir(), "none.mp4")); err == nil {
		t.Fatal("文件不存在应当报错")
	}
}

// TestReadFileType_missing 文件不存在时报错。
func TestReadFileType_missing(t *testing.T) {
	if _, err := ReadFileType(filepath.Join(t.TempDir(), "none.mp4")); err == nil {
		t.Fatal("文件不存在应当报错")
	}
}
