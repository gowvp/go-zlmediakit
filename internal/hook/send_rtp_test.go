package hook

import (
	"context"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// TestSendRtpStopped on_send_rtp_stopped 请求体字段与官方一致。
func TestSendRtpStopped(t *testing.T) {
	r := newReceiver(t)
	conf := map[string]string{"hook.enable": "1", "hook.retry": "0", "hook.timeoutSec": "1"}
	New(newConfig(t, conf), nil).SendRtpStopped(context.Background(), testInfo().MediaTuple, "42", media.OriginRTPPush, "rtp://x", "bye", 1)
	if r.count() != 0 {
		t.Fatal("未配置地址不应发送")
	}
	conf["hook.on_send_rtp_stopped"] = r.srv.URL + "/on_send_rtp_stopped"
	New(newConfig(t, conf), nil).SendRtpStopped(context.Background(), testInfo().MediaTuple, "42", media.OriginRTPPush, "rtp://x", "bye", 1)
	r.waitN(t, 1)
	got := r.at(0).body
	wantKeys(t, "on_send_rtp_stopped", got, "vhost", "app", "stream", "params", "ssrc", "originType", "originTypeStr", "originUrl", "msg", "err")
	if got["ssrc"] != "42" || got["msg"] != "bye" {
		t.Fatalf("体不对: %#v", got)
	}
}
