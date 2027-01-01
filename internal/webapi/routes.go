package webapi

// officialPaths 是官方版 getApiList 返回的全部 74 个路径，按官方版的顺序排列；
// 每个都必须有路由：已实现的用真实处理函数，其余先登记「未实现」占位。
var officialPaths = []string{
	"/index/",
	"/index/api/addFFmpegSource",
	"/index/api/addProbe",
	"/index/api/addStreamProxy",
	"/index/api/addStreamPusherProxy",
	"/index/api/addWebrtcRoomKeeper",
	"/index/api/broadcastMessage",
	"/index/api/close_stream",
	"/index/api/close_streams",
	"/index/api/closeRtpServer",
	"/index/api/connectRtpServer",
	deleteRTCPath,
	"/index/api/deleteRecordDirectory",
	"/index/api/deleteSnapDirectory",
	"/index/api/delFFmpegSource",
	"/index/api/delStreamProxy",
	"/index/api/delStreamPusherProxy",
	"/index/api/delWebrtcRoomKeeper",
	"/index/api/downloadBin",
	"/index/api/downloadFile",
	"/index/api/getAllSession",
	"/index/api/getApiList",
	"/index/api/getMediaInfo",
	"/index/api/getMediaList",
	"/index/api/getMediaPlayerList",
	"/index/api/getMP4RecordFile",
	"/index/api/getProxyInfo",
	"/index/api/getProxyPusherInfo",
	"/index/api/getRtpInfo",
	"/index/api/getServerConfig",
	"/index/api/getSnap",
	"/index/api/getStatistic",
	"/index/api/getStreamUrl",
	"/index/api/getThreadsLoad",
	"/index/api/getWebrtcProxyPlayerInfo",
	"/index/api/getWorkThreadsLoad",
	"/index/api/isMediaOnline",
	"/index/api/isRecording",
	"/index/api/kick_session",
	"/index/api/kick_sessions",
	"/index/api/listFFmpegSource",
	"/index/api/listRtpSender",
	"/index/api/listRtpServer",
	"/index/api/listStreamProxy",
	"/index/api/listStreamPusherProxy",
	"/index/api/listWebrtcRoomKeepers",
	"/index/api/listWebrtcRooms",
	"/index/api/loadMP4File",
	"/index/api/login",
	"/index/api/logout",
	"/index/api/openRtpServer",
	"/index/api/openRtpServerMultiplex",
	"/index/api/pauseRtpCheck",
	"/index/api/pauseStream",
	"/index/api/restartServer",
	"/index/api/resumeRtpCheck",
	"/index/api/searchOnvifDevice",
	"/index/api/seekRecordStamp",
	"/index/api/seekStream",
	"/index/api/setRecordSpeed",
	"/index/api/setServerConfig",
	"/index/api/setStreamSpeed",
	"/index/api/startRecord",
	"/index/api/startRecordTask",
	"/index/api/startSendRtp",
	"/index/api/startSendRtpPassive",
	"/index/api/startSendRtpTalk",
	"/index/api/stopRecord",
	"/index/api/stopSendRtp",
	"/index/api/updateRtpServerSSRC",
	"/index/api/version",
	rtcPath,
	whepPath,
	whipPath,
}

// registerAll 登记全部路由：先登记已实现的接口，再给剩余的官方路径补占位，最后整理 getApiList 的输出顺序。
func (a *API) registerAll() {
	a.registerImplemented()
	for _, p := range officialPaths {
		a.register(p, placeholder(p))
	}
	a.sortPaths()
	// 扩展接口保留官方 getApiList 兼容性，不混入其固定路径集合。
	const trafficPath = "/index/api/getTrafficStats"
	a.routes[lowerASCII(trafficPath)] = route{path: trafficPath, fn: (*call).getTrafficStats}
}

// registerImplemented 登记本包已经实现的接口。
func (a *API) registerImplemented() {
	a.register("/index/api/version", (*call).version)
	a.register("/index/api/getStatistic", (*call).getStatistic)
	a.register("/index/api/getThreadsLoad", a.threadsLoad(a.eventLoad))
	a.register("/index/api/getWorkThreadsLoad", a.threadsLoad(a.workLoad))
	a.register("/index/api/getServerConfig", (*call).getServerConfig)
	a.register("/index/api/setServerConfig", (*call).setServerConfig)
	a.register("/index/api/getApiList", (*call).getAPIList)
	a.register("/index/", (*call).getAPIList)
	a.register("/index/api/restartServer", (*call).restartServer)
	a.register("/index/api/downloadBin", (*call).downloadBin)
	a.register("/index/api/downloadFile", (*call).downloadFile)
	a.register("/index/api/login", (*call).login)
	a.register("/index/api/logout", (*call).logout)
	a.register(rtcPath, (*call).playWebRTC)
	a.register(whipPath, (*call).whipWhep)
	a.register(whepPath, (*call).whipWhep)
	a.register(deleteRTCPath, (*call).deleteRTC)
	a.registerRoomAPIs()
	a.registerMediaAPIs()
	a.registerRtpAPIs()
	a.registerSnapAPIs()
	a.registerFFmpegAPIs()
	a.registerProxyAPIs()
	a.registerPusherAPIs()
	a.registerRecordAPIs()
	a.registerVODAPIs()
}

// placeholder 返回占位处理函数：回 -1 和固定前缀加路径，让对照工具能认出这个接口还没实现。
func placeholder(p string) func(c *call) error {
	return func(c *call) error {
		c.val["code"] = codeOtherFailed
		c.val["msg"] = notImplementedPrefix + p
		return nil
	}
}
