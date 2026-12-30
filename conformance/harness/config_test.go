package harness

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// overlayBase 是几个覆盖用例共用的底稿：有注释行、值以 ] 结尾的普通行、空行、
// 前缀相同的两个键（port 与 port_range），以及排在文件最后的章节。
const overlayBase = "[api]\n#secret=comment\nsecret=old\nsnap=a]\n\n[http]\nport=80\nport_range=1-2\n\n[last]\na=1\n"

// overlayValidateCase 是一条 Validate 用例：want 为空表示应当合法，否则是错误文字里应有的片段。
type overlayValidateCase struct {
	name string
	ov   ConfigOverlay
	want string
}

// overlayValidateCases 覆盖项的长度上限、字符集、空值和换行注入。
var overlayValidateCases = []overlayValidateCase{
	{"最短的合法写法", ConfigOverlay{Section: "a", Key: "k", Value: ""}, ""},
	{"真实配置的写法", ConfigOverlay{Section: "rtp_proxy", Key: "port_range", Value: "30000-30500"}, ""},
	{"键名带点", ConfigOverlay{Section: "general", Key: "a.b", Value: "1"}, ""},
	{"章节名恰好到上限", ConfigOverlay{Section: strings.Repeat("s", maxIniSectionLen), Key: "k"}, ""},
	{"章节名超上限一个字节", ConfigOverlay{Section: strings.Repeat("s", maxIniSectionLen+1), Key: "k"}, "无效 INI section"},
	{"键名恰好到上限", ConfigOverlay{Section: "s", Key: strings.Repeat("k", maxIniKeyLen)}, ""},
	{"键名超上限一个字节", ConfigOverlay{Section: "s", Key: strings.Repeat("k", maxIniKeyLen+1)}, "无效 INI key"},
	{"值恰好到上限", ConfigOverlay{Section: "s", Key: "k", Value: strings.Repeat("v", maxIniValueLen)}, ""},
	{"值超上限一个字节", ConfigOverlay{Section: "s", Key: "k", Value: strings.Repeat("v", maxIniValueLen+1)}, "INI 值过长: s.k"},
	{"章节名为空", ConfigOverlay{Section: "", Key: "k"}, "无效 INI section"},
	{"键名为空", ConfigOverlay{Section: "s", Key: ""}, "无效 INI key"},
	{"章节名含右方括号", ConfigOverlay{Section: "a]b", Key: "k"}, "无效 INI section"},
	{"章节名含空格", ConfigOverlay{Section: "a b", Key: "k"}, "无效 INI section"},
	{"章节名含换行", ConfigOverlay{Section: "a\nb", Key: "k"}, "无效 INI section"},
	{"键名含等号", ConfigOverlay{Section: "s", Key: "a=b"}, "无效 INI key"},
	{"键名以井号开头", ConfigOverlay{Section: "s", Key: "#k"}, "无效 INI key"},
	{"键名含空格", ConfigOverlay{Section: "s", Key: "a b"}, "无效 INI key"},
	{"键名含换行", ConfigOverlay{Section: "s", Key: "a\nb"}, "无效 INI key"},
	{"值含换行", ConfigOverlay{Section: "s", Key: "k", Value: "1\n[evil]\nx=2"}, "INI 值含换行: s.k"},
	{"值含回车", ConfigOverlay{Section: "s", Key: "k", Value: "1\rx"}, "INI 值含换行: s.k"},
	{"值里的等号和空格原样允许", ConfigOverlay{Section: "s", Key: "k", Value: "a=b c d"}, ""},
}

// TestConfigOverlayValidate 覆盖项的长度恰好到上限算合法、多一个字节就不合法；
// 章节名和键名只许字母、数字、下划线和点，值不许换行，免得把配置文件写坏。
func TestConfigOverlayValidate(t *testing.T) {
	for _, c := range overlayValidateCases {
		t.Run(c.name, func(t *testing.T) {
			err := c.ov.Validate()
			switch {
			case c.want == "" && err != nil:
				t.Fatalf("应当合法，得到错误: %v", err)
			case c.want != "" && err == nil:
				t.Fatalf("应当报错 %q", c.want)
			case c.want != "" && !strings.Contains(err.Error(), c.want):
				t.Fatalf("错误 %q 里没有 %q", err, c.want)
			}
		})
	}
}

// overlayExactCase 是一条逐字核对的覆盖用例：对 overlayBase 依次应用 overlays，结果必须等于 want。
type overlayExactCase struct {
	name     string
	overlays []ConfigOverlay
	want     string
}

// overlayExactCases 覆盖替换、前缀相同的键、追加位置、重复覆盖和值里的特殊字符。
var overlayExactCases = []overlayExactCase{
	{
		"替换已有键，同名的注释行不动",
		[]ConfigOverlay{{Section: "api", Key: "secret", Value: "NEW"}},
		"[api]\n#secret=comment\nsecret=NEW\nsnap=a]\n\n[http]\nport=80\nport_range=1-2\n\n[last]\na=1\n",
	},
	{
		"port 不会误改 port_range",
		[]ConfigOverlay{{Section: "http", Key: "port", Value: "8080"}},
		"[api]\n#secret=comment\nsecret=old\nsnap=a]\n\n[http]\nport=8080\nport_range=1-2\n\n[last]\na=1\n",
	},
	{
		"新键追加在章节最后一个非空行之后",
		[]ConfigOverlay{{Section: "api", Key: "added", Value: "1"}},
		"[api]\n#secret=comment\nsecret=old\nsnap=a]\nadded=1\n\n[http]\nport=80\nport_range=1-2\n\n[last]\na=1\n",
	},
	{
		"新键追加到文件最后一个章节，保留结尾换行",
		[]ConfigOverlay{{Section: "last", Key: "added", Value: "2"}},
		"[api]\n#secret=comment\nsecret=old\nsnap=a]\n\n[http]\nport=80\nport_range=1-2\n\n[last]\na=1\nadded=2\n",
	},
	{
		"先追加后替换，后面章节的行号变化不影响定位",
		[]ConfigOverlay{{Section: "api", Key: "added", Value: "1"}, {Section: "http", Key: "port", Value: "9"}},
		"[api]\n#secret=comment\nsecret=old\nsnap=a]\nadded=1\n\n[http]\nport=9\nport_range=1-2\n\n[last]\na=1\n",
	},
	{
		"同一个新键覆盖两次只留最后一个值",
		[]ConfigOverlay{{Section: "last", Key: "x", Value: "1"}, {Section: "last", Key: "x", Value: "2"}},
		"[api]\n#secret=comment\nsecret=old\nsnap=a]\n\n[http]\nport=80\nport_range=1-2\n\n[last]\na=1\nx=2\n",
	},
	{
		"值里的等号和空格原样写入",
		[]ConfigOverlay{{Section: "api", Key: "secret", Value: "a=b c d"}},
		"[api]\n#secret=comment\nsecret=a=b c d\nsnap=a]\n\n[http]\nport=80\nport_range=1-2\n\n[last]\na=1\n",
	},
}

// TestApplyConfigOverlays_exactOutput 逐字核对覆盖结果：只改目标章节里的目标键，
// 注释、空行、前缀相同的键、值以 ] 结尾的普通行都原样保留；新键放在章节最后一个非空行之后。
func TestApplyConfigOverlays_exactOutput(t *testing.T) {
	for _, c := range overlayExactCases {
		t.Run(c.name, func(t *testing.T) {
			got, err := ApplyConfigOverlays(overlayBase, c.overlays)
			if err != nil {
				t.Fatal(err)
			}
			if got != c.want {
				t.Fatalf("结果不对:\n got=%q\nwant=%q", got, c.want)
			}
		})
	}
}

// TestApplyConfigOverlays_onlyHeaderSection 只有标题行的章节，新键紧跟在标题后面。
func TestApplyConfigOverlays_onlyHeaderSection(t *testing.T) {
	got, err := ApplyConfigOverlays("[a]\n\n[b]\nx=1\n", []ConfigOverlay{{Section: "a", Key: "k", Value: "v"}})
	if err != nil {
		t.Fatal(err)
	}
	if want := "[a]\nk=v\n\n[b]\nx=1\n"; got != want {
		t.Fatalf("got=%q want=%q", got, want)
	}
}

// TestApplyConfigOverlays_errors 缺章节和非法覆盖项都要返回错误，并且不返回半成品文本。
func TestApplyConfigOverlays_errors(t *testing.T) {
	cases := []struct {
		name string
		ov   ConfigOverlay
		want string
	}{
		{"底稿缺少章节", ConfigOverlay{Section: "nope", Key: "k", Value: "v"}, "底稿缺少章节 [nope]"},
		{"覆盖项非法", ConfigOverlay{Section: "api", Key: "bad key", Value: "v"}, "无效 INI key"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := ApplyConfigOverlays(overlayBase, []ConfigOverlay{c.ov})
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("错误 = %v，期望含 %q", err, c.want)
			}
			if got != "" {
				t.Fatalf("出错时不应返回文本: %q", got)
			}
		})
	}
}

// TestDefaultPortOverlays_onRealConfig 对真实底稿覆盖后每个键恰好出现一次且值正确。
func TestDefaultPortOverlays_onRealConfig(t *testing.T) {
	root := ModuleRoot(t)
	base, err := LoadBaseConfig(root)
	if err != nil {
		t.Fatal(err)
	}
	p := blockAt(3)
	overlays := DefaultPortOverlays(p)
	out, err := ApplyConfigOverlays(base, overlays)
	if err != nil {
		t.Fatal(err)
	}
	for _, ov := range overlays {
		line := ov.Key + "=" + ov.Value
		if strings.Count(out, line) != 1 {
			t.Fatalf("键 %s.%s 应恰好出现 1 次，got count=%d", ov.Section, ov.Key, strings.Count(out, line))
		}
	}
}

// TestHookKeysFromConfig_synthetic 只列 [hook] 章节里以 on_ 开头的键，按出现顺序：
// 注释行、没有等号的行、别的章节里的 on_ 键都不算；值以 ] 结尾的行和只有左方括号的行不是章节标题；
// [hook] 重复出现时两处都算。
func TestHookKeysFromConfig_synthetic(t *testing.T) {
	base := "# c\n[general]\non_wrong=1\n\n[hook]\nenable=0\n#on_commented=1\non_publish=http://x/[1]\nnoequal\n[broken\non_after=1\non_stream_changed=\n  on_indented = v\n[http]\non_http=1\n[hook]\non_second=2\n"
	got := HookKeysFromConfig(base)
	want := []string{"on_publish", "on_after", "on_stream_changed", "on_indented", "on_second"}
	if !slices.Equal(got, want) {
		t.Fatalf("got=%v want=%v", got, want)
	}
}

// TestHookKeysFromConfig_realIni 真实 conf/config.ini 的 [hook] 应列出 17 个 on_ 键。
func TestHookKeysFromConfig_realIni(t *testing.T) {
	root := ModuleRoot(t)
	base, err := LoadBaseConfig(root)
	if err != nil {
		t.Fatal(err)
	}
	keys := HookKeysFromConfig(base)
	if len(keys) != 17 {
		t.Fatalf("键数量=%d want 17: %v", len(keys), keys)
	}
	for _, want := range []string{"on_record_mp4", "on_server_keepalive", "on_server_started"} {
		if !slices.Contains(keys, want) {
			t.Fatalf("缺少 %s in %v", want, keys)
		}
	}
}

// TestHookOverlays 每个 Hook 名生成一条回调地址覆盖项，前面固定有 enable=1；
// 前缀地址末尾的斜杠只去一个；名字不是 on_ 加小写字母数字下划线就报错。
func TestHookOverlays(t *testing.T) {
	got, err := HookOverlays("http://127.0.0.1:9/index/hook/", []string{"on_publish", "on_play"})
	if err != nil {
		t.Fatal(err)
	}
	want := []ConfigOverlay{
		{Section: "hook", Key: "enable", Value: "1"},
		{Section: "hook", Key: "on_publish", Value: "http://127.0.0.1:9/index/hook/on_publish"},
		{Section: "hook", Key: "on_play", Value: "http://127.0.0.1:9/index/hook/on_play"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got=%v want=%v", got, want)
	}
	for _, name := range []string{"publish", "on_Publish", "on_a/b", "on_", "", "on_a b"} {
		if _, err := HookOverlays("http://x", []string{name}); err == nil {
			t.Fatalf("name=%q 应失败", name)
		}
	}
}

// TestLoadBaseConfig 写入含 CRLF 的临时 conf 后加载结果应去掉 \r 且其余不变；
// 根目录为空、文件不存在、文件为空都要报明确的错误。
func TestLoadBaseConfig(t *testing.T) {
	t.Run("去掉回车", func(t *testing.T) {
		root := writeConfigFile(t, "[api]\r\nsecret=abc\r\n\r\n[http]\r\nport=80\r\n")
		base, err := LoadBaseConfig(root)
		if err != nil {
			t.Fatal(err)
		}
		if want := "[api]\nsecret=abc\n\n[http]\nport=80\n"; base != want {
			t.Fatalf("got=%q want=%q", base, want)
		}
	})
	errCases := []struct{ name, want string }{
		{"根目录为空", "moduleRoot 为空"},
		{"文件不存在", "读取底稿 config.ini"},
		{"文件为空", "底稿 config.ini 为空"},
	}
	for _, c := range errCases {
		t.Run(c.name, func(t *testing.T) {
			root := ""
			switch c.name {
			case "文件不存在":
				root = t.TempDir()
			case "文件为空":
				root = writeConfigFile(t, "")
			}
			if _, err := LoadBaseConfig(root); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("错误 = %v，期望含 %q", err, c.want)
			}
		})
	}
}

// writeConfigFile 在临时目录里写出 conf/config.ini，返回作为模块根目录的临时目录。
func writeConfigFile(t *testing.T, content string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "conf"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "conf", "config.ini"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

// TestComparisonCacheWindow 固定旧金样的配置，同时允许具体用例选择其他缓存容量。
func TestComparisonCacheWindow(t *testing.T) {
	base, err := LoadBaseConfig(ModuleRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []Target{TargetGo, TargetOracle} {
		for _, size := range []string{"2048", "512", "0"} {
			opt := StartOptions{}
			if size != "2048" {
				opt.ExtraOverlays = []ConfigOverlay{{Section: "rtc", Key: "maxRtpCacheSize", Value: size}}
			}
			got, err := buildMergedConfig(base, opt, blockAt(2), target)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(got, "maxRtpCacheSize="+size+"\n") || strings.Count(got, "maxRtpCacheSize=") != 1 {
				t.Fatalf("target=%v size=%s，配置为 %s", target, size, got)
			}
		}
	}
}
