package httpfile

import (
	"fmt"
	"slices"
	"strings"

	"github.com/gowvp/go-zlmediakit/internal/httpx"
)

const (
	// menuVirtualPrefix 是目录页根目录里虚拟目录条目的说明文字前缀。
	menuVirtualPrefix = "virtual path: "

	// 文件大小单位的换算界限。
	kib = 1 << 10
	mib = 1 << 20
	gib = 1 << 30
)

// menuEntry 是目录页里的一行：链接用的名字、显示的名字和磁盘路径。
type menuEntry struct {
	link string
	note string
	path string
}

// indexFile 在目录里找 index.html 或 index.htm（不分大小写，目录不算），没有返回空串。
// 两个都有时取 index.html，让结果固定。
func indexFile(dir string) string {
	var found []string
	for _, p := range scanDir(dir) {
		name := p[strings.LastIndex(p, "/")+1:]
		if (strings.EqualFold(name, "index.html") || strings.EqualFold(name, "index.htm")) && !isDir(p) {
			found = append(found, name)
		}
	}
	slices.Sort(found)
	if len(found) == 0 {
		return ""
	}
	return found[len(found)-1]
}

// sizeText 按官方版目录页的写法给出文件大小：不到 1KB 写字节数，之后依次是 KB、MB、GB，保留两位小数。
// 字节数那一行末尾是单独的 \n，其余行没有，和官方版一致。
func sizeText(size int64) string {
	switch {
	case size < kib:
		return fmt.Sprintf(" (%dB)\n", size)
	case size < mib:
		return fmt.Sprintf(" (%.2fKB)", float64(size)/kib)
	case size < gib:
		return fmt.Sprintf(" (%.2fMB)", float64(size>>10)/kib)
	default:
		return fmt.Sprintf(" (%.2fGB)", float64(size>>20)/kib)
	}
}

// menuEntries 收集目录下的条目，按链接名字节序排序（同名保持原顺序）；
// 在根目录页里再追加虚拟目录的条目。
func (h *Handler) menuEntries(dir, urlPath string) []menuEntry {
	var out []menuEntry
	for _, p := range scanDir(dir) {
		name := p[strings.LastIndex(p, "/")+1:]
		out = append(out, menuEntry{link: httpx.URLEncodePath(name), note: name, path: p})
	}
	if urlPath == "/" {
		for _, kv := range h.virtualPaths() {
			out = append(out, menuEntry{
				link: kv.Key, note: menuVirtualPrefix + kv.Key, path: absolutePath("", kv.Value, h.exeDir, false),
			})
		}
	}
	slices.SortStableFunc(out, func(a, b menuEntry) int { return strings.Compare(a.link, b.link) })
	return out
}

// folderMenu 生成目录页的 HTML；目录页关闭（http.dirMenu=0）或路径不是目录时返回 false。
// 不以 / 结尾的目录路径（比如 /a/b）里链接要带上最后一段目录名，这样相对链接才能指对地方。
func (h *Handler) folderMenu(urlPath, fullPath string) (string, bool) {
	if !h.cfg.Snapshot().Bool("http.dirMenu") {
		return "", false
	}
	prefix, lastDir := strings.TrimSuffix(fullPath, "/"), ""
	if prefix == fullPath {
		lastDir = prefix[strings.LastIndex(prefix, "/")+1:]
	}
	if !isDir(prefix) {
		return "", false
	}
	var b strings.Builder
	b.WriteString("<html>\r\n<head>\r\n<title>File Index</title>\r\n</head>\r\n<body>\r\n<h1>Index of ")
	b.WriteString(urlPath)
	b.WriteString("</h1>\r\n")
	if urlPath != "/" {
		b.WriteString("<li><a href=\"/\">root</a></li>\r\n")
		up := "../"
		if lastDir != "" {
			up = "./"
		}
		b.WriteString("<li><a href=\"" + up + "\">../</a></li>\r\n")
	}
	for i, e := range h.menuEntries(prefix, urlPath) {
		writeMenuEntry(&b, i, lastDir, e)
	}
	b.WriteString("<ul>\r\n</ul>\r\n</body></html>")
	return b.String(), true
}

// writeMenuEntry 写目录页里的一行：序号、链接、名字；目录名后加 /，文件后面跟大小。
func writeMenuEntry(b *strings.Builder, i int, lastDir string, e menuEntry) {
	dir := isDir(e.path)
	fmt.Fprintf(b, "<li><span>%d</span>\t<a href=\"", i)
	if lastDir != "" {
		b.WriteString(lastDir + "/")
	}
	b.WriteString(e.link)
	if dir {
		b.WriteString("/")
	}
	b.WriteString("\">" + e.note)
	if dir {
		b.WriteString("/</a></li>\r\n")
		return
	}
	b.WriteString(sizeText(fileSize(e.path)) + "</a></li>\r\n")
}
