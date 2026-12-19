package webapi

import "testing"

// TestSendRtpAPIValidation 流不存在和缺参时的响应与官方一致。
func TestSendRtpAPIValidation(t *testing.T) {
	e := startAPI(t, "", nil)
	sec := "secret=" + testSecret
	for _, p := range []struct {
		path string
		want float64
		msg  string
	}{
		{"/index/api/startSendRtp?" + sec + "&vhost=__defaultVhost__&app=live&stream=x&ssrc=1&dst_url=127.0.0.1&dst_port=1&is_udp=1", -500, msgSourceStreamNotFound},
		{"/index/api/stopSendRtp?" + sec + "&vhost=__defaultVhost__&app=live&stream=x", -500, msgStreamNotFound},
		{"/index/api/listRtpSender?" + sec + "&vhost=__defaultVhost__&app=live&stream=x", -500, msgSourceStreamNotFound},
	} {
		m := e.apiJSON(t, p.path)
		if m["code"] != p.want || m["msg"] != p.msg {
			t.Fatalf("%s => %#v", p.path, m)
		}
	}
	m := e.apiJSON(t, "/index/api/startSendRtp?"+sec+"&vhost=__defaultVhost__&app=live&stream=x")
	if m["code"] != float64(codeInvalidArgs) {
		t.Fatalf("缺参: %v", m)
	}
}
