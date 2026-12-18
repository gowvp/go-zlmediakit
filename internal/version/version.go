// Package version 提供对外可见的服务名与版本串，写进 HTTP 响应头 Server、404 页和 RTSP 等协议的标识里。
package version

const (
	// CommitHash 是对标的上游提交的短哈希。
	CommitHash = "874c96f"

	// CommitTime 是该提交的时间，格式和官方版 -v 输出里的一致。
	CommitTime = "2026-12-16T11:25:49+08:00"

	// Branch 是官方版镜像构建时所在的分支名。
	Branch = "master"

	// BuildTime 是官方版镜像的编译时间。
	BuildTime = "2026-12-16T12:43:58"
)

// ServerName 返回服务标识（官方版的 kServerName），形如
// ZLMediaKit(git hash:874c96f/2026-12-16T11:25:49+08:00,branch:master,build time:2026-12-16T12:43:58)。
// 值取自官方版镜像的 -v 输出，这样 Server 头和 404 页与官方版逐字节一致。
func ServerName() string {
	return "ZLMediaKit(git hash:" + CommitHash + "/" + CommitTime + ",branch:" + Branch + ",build time:" + BuildTime + ")"
}
