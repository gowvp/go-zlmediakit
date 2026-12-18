package media

import (
	"errors"
	"testing"
)

// TestMediaInfoParseAccumulates 在同一个对象上反复解析：地址里没出现的部分保留上一次的值，
// 这是官方版 RTMP 会话先解析 tcUrl、再解析流名的行为（官方版实测，见 internal/rtmp 的回放用例）。
func TestMediaInfoParseAccumulates(t *testing.T) {
	var m MediaInfo
	if err := m.Parse("rtmp://example.com:1935/live/first?token=1", true); err != nil {
		t.Fatal(err)
	}
	if err := m.Parse("rtmp://example.com/live", true); err != nil {
		t.Fatal(err)
	}
	if m.Stream != "first" || m.Params != "token=1" || m.App != "live" || m.Port != 0 || m.FullURL != "rtmp://example.com/live" {
		t.Errorf("没出现的流和参数应该保留，出现的主机端口应该更新: %+v", m)
	}
	if err := m.Parse("rtmp://example.com/live/second?", true); err != nil {
		t.Fatal(err)
	}
	if m.Stream != "second" || m.Params != "" {
		t.Errorf("问号后面为空应该清空参数: %+v", m)
	}
}

// TestMediaInfoParseErrors 解析失败时 Parse 返回 ErrBadMediaURL，ParseMediaInfo 返回空对象。
func TestMediaInfoParseErrors(t *testing.T) {
	var m MediaInfo
	if err := m.Parse("rtmp://:80/live/x", false); !errors.Is(err, ErrBadMediaURL) {
		t.Errorf("Parse 的错误 = %v", err)
	}
	info, err := ParseMediaInfo("rtmp://h:abc/live/x", false)
	if !errors.Is(err, ErrBadMediaURL) || info != (MediaInfo{}) {
		t.Errorf("ParseMediaInfo = %+v, %v", info, err)
	}
}

// TestParseMediaInfoMatchesParseOnZero 新建对象的解析结果和在空对象上调用 Parse 一致。
func TestParseMediaInfoMatchesParseOnZero(t *testing.T) {
	const url = "rtmps://[::1]:443/a/b/c?vhost=v.com&x=1"
	got, err := ParseMediaInfo(url, true)
	if err != nil {
		t.Fatal(err)
	}
	var want MediaInfo
	if err := want.Parse(url, true); err != nil {
		t.Fatal(err)
	}
	if got != want || got.Vhost != "v.com" || got.Stream != "b/c" || got.Host != "::1" || got.Port != 443 {
		t.Errorf("得到 %+v，期望 %+v", got, want)
	}
}
