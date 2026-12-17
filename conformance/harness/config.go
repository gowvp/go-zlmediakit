package harness

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// ConfigOverlay 表示要对 config.ini 某章节某键做的覆盖；名字和值的长度、字符都做校验防止失控输入。
type ConfigOverlay struct {
	Section string
	Key     string
	Value   string
}

const (
	maxIniSectionLen = 64
	maxIniKeyLen     = 128
	maxIniValueLen   = 4096
)

// iniNamePattern 限定章节名和键名只含字母、数字、下划线和点，和 conf/config.ini 里的写法一致；
// 这样名字里不会混进方括号、等号、井号、空白或换行，把配置文件写坏。
var iniNamePattern = regexp.MustCompile(`^[A-Za-z0-9_.]+$`)

// Validate 检查覆盖项的章节名、键名和值是否合法：名字不能为空、不能超长、只许 iniNamePattern 里的字符，
// 值不能超长、不能带换行（带换行会在配置里多出别的键或章节）。
func (o ConfigOverlay) Validate() error {
	if len(o.Section) > maxIniSectionLen || !iniNamePattern.MatchString(o.Section) {
		return fmt.Errorf("无效 INI section: %q", o.Section)
	}
	if len(o.Key) > maxIniKeyLen || !iniNamePattern.MatchString(o.Key) {
		return fmt.Errorf("无效 INI key: %q", o.Key)
	}
	if len(o.Value) > maxIniValueLen {
		return fmt.Errorf("INI 值过长: %s.%s", o.Section, o.Key)
	}
	if strings.ContainsAny(o.Value, "\r\n") {
		return fmt.Errorf("INI 值含换行: %s.%s", o.Section, o.Key)
	}
	return nil
}

// LoadBaseConfig 读取仓库 conf/config.ini 全文，作为合并底稿保留全部注释与空行。
func LoadBaseConfig(moduleRoot string) (string, error) {
	if len(moduleRoot) == 0 {
		return "", fmt.Errorf("moduleRoot 为空")
	}
	path := filepath.Join(moduleRoot, "conf", "config.ini")
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("读取底稿 config.ini: %w", err)
	}
	if len(raw) == 0 {
		return "", fmt.Errorf("底稿 config.ini 为空")
	}
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	return text, nil
}

// ApplyConfigOverlays 在保持章节结构与注释的前提下，用行级替换写入键值；
// 未出现的键追加到所在章节最后一个非空行之后，章节之间的空行不动。
func ApplyConfigOverlays(base string, overlays []ConfigOverlay) (string, error) {
	lines := strings.Split(base, "\n")
	for _, ov := range overlays {
		var err error
		if lines, err = applyOverlay(lines, ov); err != nil {
			return "", err
		}
	}
	return strings.Join(lines, "\n"), nil
}

// applyOverlay 把一个覆盖项写进行列表：章节里已有这个键就原地替换，没有就追加到章节最后一个非空行之后。
// 一次只处理一个覆盖项，这样每个覆盖项都在上一个覆盖项改完的文本上重新定位章节。
func applyOverlay(lines []string, ov ConfigOverlay) ([]string, error) {
	if err := ov.Validate(); err != nil {
		return nil, err
	}
	start, ok := findSection(lines, ov.Section)
	if !ok {
		return nil, fmt.Errorf("底稿缺少章节 [%s]", ov.Section)
	}
	end := sectionEnd(lines, start)
	newLine := ov.Key + "=" + ov.Value
	for i := start + 1; i < end; i++ {
		if strings.HasPrefix(lines[i], ov.Key+"=") {
			lines[i] = newLine
			return lines, nil
		}
	}
	insertAt := end
	for insertAt > start+1 && strings.TrimSpace(lines[insertAt-1]) == "" {
		insertAt--
	}
	return slices.Insert(lines, insertAt, newLine), nil
}

// isSectionHeader 判断去掉首尾空白后的一行是不是章节标题，也就是以 [ 开头、以 ] 结尾。
// 值以 ] 结尾的普通键值行不算。
func isSectionHeader(trim string) bool {
	return strings.HasPrefix(trim, "[") && strings.HasSuffix(trim, "]")
}

// findSection 返回名为 name 的章节标题所在行号；标题重复出现时取最后一个，没有则 ok 为假。
func findSection(lines []string, name string) (start int, ok bool) {
	header := "[" + name + "]"
	for i, line := range lines {
		if strings.TrimSpace(line) == header {
			start, ok = i, true
		}
	}
	return start, ok
}

// sectionEnd 返回 sectionStart 所在章节的结束行（不含下一章节标题行）。
func sectionEnd(lines []string, sectionStart int) int {
	for i := sectionStart + 1; i < len(lines); i++ {
		if isSectionHeader(strings.TrimSpace(lines[i])) {
			return i
		}
	}
	return len(lines)
}

// DefaultPortOverlays 根据已分配端口块生成标准端口相关覆盖项，供 oracle 与 Go 共用同一套数字。
func DefaultPortOverlays(ports Ports) []ConfigOverlay {
	rng := fmt.Sprintf("%d-%d", ports.RTPProxyRangeStart, ports.RTPProxyRangeEnd)
	rtcRng := fmt.Sprintf("%d-%d", ports.RTCPortRangeStart, ports.RTCPortRangeEnd)
	return []ConfigOverlay{
		{Section: "api", Key: "secret", Value: ConformanceSecret},
		{Section: "general", Key: "mediaServerId", Value: ConformanceMediaServerID},
		{Section: "http", Key: "port", Value: fmt.Sprintf("%d", ports.HTTP)},
		{Section: "http", Key: "sslport", Value: fmt.Sprintf("%d", ports.HTTPS)},
		{Section: "rtmp", Key: "port", Value: fmt.Sprintf("%d", ports.RTMP)},
		{Section: "rtsp", Key: "port", Value: fmt.Sprintf("%d", ports.RTSP)},
		{Section: "rtp_proxy", Key: "port", Value: fmt.Sprintf("%d", ports.RTPProxy)},
		{Section: "rtp_proxy", Key: "port_range", Value: rng},
		{Section: "rtc", Key: "port", Value: fmt.Sprintf("%d", ports.RTCUDP)},
		{Section: "rtc", Key: "tcpPort", Value: fmt.Sprintf("%d", ports.RTCTCP)},
		{Section: "rtc", Key: "port_range", Value: rtcRng},
		{Section: "srt", Key: "port", Value: fmt.Sprintf("%d", ports.SRT)},
	}
}

var hookNamePattern = regexp.MustCompile(`^on_[a-z0-9_]+$`)

// HookKeysFromConfig 列出底稿 [hook] 章节里以 on_ 开头的键名，顺序与文件一致。
// 注释行的键名以 # 开头，不会被当成 on_ 键，所以不用单独跳过注释。
func HookKeysFromConfig(base string) []string {
	inHook := false
	var keys []string
	for line := range strings.SplitSeq(base, "\n") {
		if trim := strings.TrimSpace(line); isSectionHeader(trim) {
			inHook = trim == "[hook]"
			continue
		}
		if !inHook {
			continue
		}
		key, _, found := strings.Cut(line, "=")
		if key = strings.TrimSpace(key); found && strings.HasPrefix(key, "on_") {
			keys = append(keys, key)
		}
	}
	return keys
}

// HookOverlays 为每个 Hook 名生成 enable 与回调 URL 覆盖项。
func HookOverlays(hookBaseURL string, names []string) ([]ConfigOverlay, error) {
	out := []ConfigOverlay{{Section: "hook", Key: "enable", Value: "1"}}
	base := strings.TrimSuffix(hookBaseURL, "/")
	for _, name := range names {
		if !hookNamePattern.MatchString(name) {
			return nil, fmt.Errorf("非法 Hook 名 %q", name)
		}
		out = append(out, ConfigOverlay{
			Section: "hook",
			Key:     name,
			Value:   base + "/" + name,
		})
	}
	return out, nil
}
