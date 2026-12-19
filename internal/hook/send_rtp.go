package hook

import (
	"context"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

const keyOnSendRtpStopped = "hook.on_send_rtp_stopped"

// SendRtpStopped 发送 on_send_rtp_stopped：某路 RTP 外发停止时通知，字段与官方 WebHook.cpp 一致。
func (c *Client) SendRtpStopped(ctx context.Context, t media.MediaTuple, ssrc string, origin media.OriginType, originURL, msg string, errCode int) {
	if !c.Enabled(keyOnSendRtpStopped) {
		return
	}
	body := tupleBody("", t)
	delete(body, "schema") // 停止通知只含媒体标识，官方没有下发 schema。
	body["ssrc"] = ssrc
	body["originType"] = int(origin)
	body["originTypeStr"] = origin.String()
	body["originUrl"] = originURL
	body["msg"] = msg
	body["err"] = errCode
	c.report(ctx, c.cfg.Snapshot().Get(keyOnSendRtpStopped), body)
}
