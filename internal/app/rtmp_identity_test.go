package app

import (
	"crypto/tls"
	"net"
	"regexp"
	"strconv"
	"testing"

	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
)

// TestRTMPSIdentity 在同一条真实 TLS 推流上核对 API 类型名和来源标识，只约束动态描述符的格式。
func TestRTMPSIdentity(t *testing.T) {
	hp, rp, sp := freePort(t), freePort(t), freePort(t)
	p := startProc(t, rtmpConf(t, hp, rp, sp), hp, 0)
	p.waitReady()
	pub, err := w.DialTLS(net.JoinHostPort("127.0.0.1", strconv.Itoa(sp)), &tls.Config{InsecureSkipVerify: true}) // 本机自签名测试证书
	if err != nil {
		t.Fatal(err)
	}
	defer pub.Close()
	if !publishTestStream(pub, "identity") || pub.Err() != nil {
		t.Fatalf("TLS 推流失败 %v", pub.Err())
	}
	var id string
	p.eventually("媒体源关联到活动的 TLS 推流会话", func() bool {
		info := p.api("getMediaInfo", "&schema=rtmp&vhost=__defaultVhost__&app=live&stream=identity")
		sock, _ := info["originSock"].(map[string]any)
		id, _ = sock["identifier"].(string)
		return id != ""
	})
	if !regexp.MustCompile(`^[1-9][0-9]*-[0-9]+$`).MatchString(id) {
		t.Errorf("系统套接字应提供真实描述符，得到 %q", id)
	}
	rows, _ := p.api("getAllSession", "")["data"].([]any)
	for _, r := range rows {
		item := r.(map[string]any)
		if item["id"] == id {
			if item["typeid"] != "toolkit::SessionWithSSL<mediakit::RtmpSession>" {
				t.Errorf("TLS 会话类型不符 %v", item["typeid"])
			}
			return
		}
	}
	t.Fatal("会话列表没有媒体源的标识")
}
