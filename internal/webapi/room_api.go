package webapi

import (
	"net"
	"strconv"
	"strings"

	"github.com/gowvp/go-zlmediakit/internal/config"
)

// maxKeeperHost 限制信令服务器地址的长度，避免构造非法的连接目标。
const maxKeeperHost = 253

// registerRoomAPIs 将所有房间管理接口放在同一处，与不校验管理密钥的 SDP 接口分开。
func (a *API) registerRoomAPIs() {
	a.register("/index/api/addWebrtcRoomKeeper", (*call).addWebrtcRoomKeeper)
	a.register("/index/api/delWebrtcRoomKeeper", (*call).delWebrtcRoomKeeper)
	a.register("/index/api/listWebrtcRoomKeepers", (*call).listWebrtcRoomKeepers)
	a.register("/index/api/listWebrtcRooms", (*call).listWebrtcRooms)
	a.register("/index/api/broadcastMessage", (*call).broadcastMessage)
}

// addWebrtcRoomKeeper 先校验管理权限和参数，等远端完成注册再返回地址键。
func (c *call) addWebrtcRoomKeeper() error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	if err := c.require(`"server_host", "server_port", "room_id", "ssl"`); err != nil {
		return err
	}
	host := c.Value("server_host")
	port := config.Uint16(c.Value("server_port"))
	if port == 0 || strings.ContainsAny(host, "/@?#\\ \t\r\n") || len(host) > maxKeeperHost {
		return &apiError{code: codeOtherFailed, msg: "invalid server address"}
	}
	key := net.JoinHostPort(host, strconv.Itoa(int(port)))
	if err := c.api.opts.Rooms.AddKeeper(c.r.Context(), key, c.Value("room_id"), config.Bool(c.Value("ssl"))); err != nil {
		c.val["code"], c.val["msg"] = codeOtherFailed, err.Error()
		return nil
	}
	c.val["msg"] = "success"
	c.val["data"] = map[string]string{"room_key": key}
	return nil
}

// delWebrtcRoomKeeper 注销失败也走异步接口的正常响应出口，以保留官方响应头。
func (c *call) delWebrtcRoomKeeper() error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	if err := c.require(`"room_key"`); err != nil {
		return err
	}
	if err := c.api.opts.Rooms.DeleteKeeper(c.r.Context(), c.Value("room_key")); err != nil {
		c.val["code"], c.val["msg"] = codeOtherFailed, err.Error()
	}
	return nil
}

// listWebrtcRoomKeepers 只在有注册信息时附加 data，空时和官方版一样仅有 code。
func (c *call) listWebrtcRoomKeepers() error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	if data := c.api.opts.Rooms.ListKeepers(); len(data) > 0 {
		c.val["data"] = data
	}
	return nil
}

// listWebrtcRooms 列出信令服务端的连接，避免将主动建立的保活任务混进来。
func (c *call) listWebrtcRooms() error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	if data := c.api.opts.Rooms.ListRooms(); len(data) > 0 {
		c.val["data"] = data
	}
	return nil
}

// broadcastMessage 按 WebApi.cpp 查指定的媒体源，只有订阅该源的播放器会收到业务消息。
func (c *call) broadcastMessage() error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	if err := c.require(argsMediaSpaced + `, "msg"`); err != nil {
		return err
	}
	src := c.api.opts.Media.Find(c.Value("schema"), c.Value("vhost"), c.Value("app"), c.Value("stream"))
	if src == nil {
		return notFound(msgStreamNotFound)
	}
	if c.api.opts.RTC != nil {
		c.api.opts.RTC.BroadcastMessage(src, c.Value("msg"))
	}
	return nil
}
