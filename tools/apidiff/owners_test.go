package apidiff

import (
	"strings"
	"testing"
)

// goodOwners 返回与 goodSpec 对应的负责卡表：getThing 已实现，zeta 待实现。
func goodOwners() Owners {
	return Owners{Version: OwnersVersion, APIs: map[string]Owner{
		"getThing": {Card: "ZLM-57"},
		"zeta":     {Card: "ZLM-60", Pending: "实现 zeta 后删除本行"},
	}}
}

// TestOwnersValidate_accepts 验证自洽的负责卡表通过，并能区分已实现和待实现。
func TestOwnersValidate_accepts(t *testing.T) {
	o := goodOwners()
	if err := o.Validate(goodSpec()); err != nil {
		t.Fatal(err)
	}
	if o.APIs["getThing"].State() != StateDone || o.APIs["zeta"].State() != StatePending {
		t.Errorf("状态不对: %v %v", o.APIs["getThing"].State(), o.APIs["zeta"].State())
	}
	if own, ok := o.Lookup("zeta"); !ok || own.Card != "ZLM-60" {
		t.Errorf("Lookup(zeta) = %+v, %v", own, ok)
	}
	if _, ok := o.Lookup("nope"); ok {
		t.Error("没登记的接口不该找到")
	}
}

// TestOwnersValidate_rejects 验证各种坏登记：版本不对、少一个接口、多一个接口、卡号格式不对、待实现条件是空白或超过 200 个字符。
func TestOwnersValidate_rejects(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Owners)
		want   string
	}{
		{"版本", func(o *Owners) { o.Version = 2 }, "版本"},
		{"缺接口", func(o *Owners) { delete(o.APIs, "zeta") }, "没有登记"},
		{"多接口", func(o *Owners) { o.APIs["ghost"] = Owner{Card: "ZLM-1"} }, "不在规格表里"},
		{"卡号没有前缀", func(o *Owners) { o.APIs["zeta"] = Owner{Card: "57"} }, "卡片编号"},
		{"卡号有前导零", func(o *Owners) { o.APIs["zeta"] = Owner{Card: "ZLM-057"} }, "卡片编号"},
		{"卡号为空", func(o *Owners) { o.APIs["getThing"] = Owner{} }, "卡片编号"},
		{"条件是空白", func(o *Owners) { o.APIs["zeta"] = Owner{Card: "ZLM-60", Pending: "  \t"} }, "空白"},
		{"条件超过 200 个字符", func(o *Owners) {
			o.APIs["zeta"] = Owner{Card: "ZLM-60", Pending: strings.Repeat("实", maxPendingChars+1)}
		}, "不能是空白，也不能超过"},
	}
	for _, c := range cases {
		o := goodOwners()
		c.mutate(&o)
		if err := o.Validate(goodSpec()); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: 错误 = %v，期望包含 %q", c.name, err, c.want)
		}
	}
}

// TestOwnersValidate_never 验证永不实现的登记：可以不写卡号，写了就要合法；原因不能是空白；不能和 pending 同时写。
func TestOwnersValidate_never(t *testing.T) {
	spec := goodSpec()
	set := func(o Owner) error {
		own := goodOwners()
		own.APIs["zeta"] = o
		return own.Validate(spec)
	}
	if err := set(Owner{Never: "永久不做 ONVIF"}); err != nil {
		t.Errorf("没有卡号的永不实现应当允许: %v", err)
	}
	if err := set(Owner{Card: "ZLM-9", Never: "永久不做 ONVIF"}); err != nil {
		t.Errorf("带卡号的永不实现应当允许: %v", err)
	}
	for name, o := range map[string]Owner{
		"原因是空白":           {Never: "  "},
		"原因过长":            {Never: strings.Repeat("x", maxTextLen+1)},
		"卡号不合法":           {Card: "9", Never: "原因"},
		"pending 和 never": {Card: "ZLM-9", Pending: "条件", Never: "原因"},
	} {
		if err := set(o); err == nil {
			t.Errorf("%s 应当被拒绝", name)
		}
	}
	if (Owner{Never: "原因"}).State() != StateNever {
		t.Error("State 应为 never")
	}
}

// TestOwnersValidate_pendingLengthCountsCharacters 验证条件的长度按字符数而不是字节数算：200 个汉字允许。
func TestOwnersValidate_pendingLengthCountsCharacters(t *testing.T) {
	o := goodOwners()
	o.APIs["zeta"] = Owner{Card: "ZLM-60", Pending: strings.Repeat("实", maxPendingChars)}
	if err := o.Validate(goodSpec()); err != nil {
		t.Fatalf("200 个汉字应当允许: %v", err)
	}
}

// TestParseOwners_strictAndRoundTrip 验证解析很严格（未知字段、多余内容、空内容报错），并且写出再读回一致、键按字节序排列。
func TestParseOwners_strictAndRoundTrip(t *testing.T) {
	data, err := MarshalOwners(goodOwners())
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if strings.Index(text, `"getThing"`) > strings.Index(text, `"zeta"`) || !strings.HasSuffix(text, "\n") {
		t.Fatalf("格式不对:\n%s", text)
	}
	back, err := ParseOwners(data, goodSpec())
	if err != nil || back.APIs["zeta"].Pending != "实现 zeta 后删除本行" {
		t.Fatalf("读回: %+v, %v", back, err)
	}
	for name, bad := range map[string]string{
		"未知字段": strings.Replace(text, `"card"`, `"cardd"`, 1),
		"多余内容": text + "{}",
		"空内容":  " ",
	} {
		if _, err := ParseOwners([]byte(bad), goodSpec()); err == nil {
			t.Errorf("%s 应当报错", name)
		}
	}
}

// TestLoadOwners 验证从文件读取：文件不存在报错，内容合法则成功。
func TestLoadOwners(t *testing.T) {
	if _, err := LoadOwners("testdata/不存在.json", goodSpec()); err == nil {
		t.Fatal("不存在的文件应当报错")
	}
	data, err := MarshalOwners(goodOwners())
	if err != nil {
		t.Fatal(err)
	}
	path := t.TempDir() + "/owners.json"
	if err := writeFile(path, string(data)); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOwners(path, goodSpec()); err != nil {
		t.Fatal(err)
	}
}
