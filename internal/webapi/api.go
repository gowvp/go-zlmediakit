// Package webapi 实现 /index/api/* 接口框架和系统类接口。
//
// 对外效果和官方版一致：路径不区分大小写；参数按「表单或 JSON 请求体、再被 URL 参数覆盖」合并，
// 取值时请求体和 URL 里为空的再去请求头里找；响应是 HTTP 200 加 jsoncpp 风格的 JSON，
// 业务异常用 code 区分（-100 鉴权、-300 参数、-400 异常），异常响应发完后连接被关闭；
// 官方版 getApiList 里的 74 个路径全部登记，本包没有实现的先回「未实现」占位响应。
package webapi

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/ffmpeg"
	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/httpcookie"
	"github.com/gowvp/go-zlmediakit/internal/httpx"
	"github.com/gowvp/go-zlmediakit/internal/jsonx"
	"github.com/gowvp/go-zlmediakit/internal/loadgroup"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/netx"
	"github.com/gowvp/go-zlmediakit/internal/proxy"
	"github.com/gowvp/go-zlmediakit/internal/rtmpmedia"
	"github.com/gowvp/go-zlmediakit/internal/rtpserver"
	"github.com/gowvp/go-zlmediakit/internal/snap"
	"github.com/gowvp/go-zlmediakit/internal/stat"
	"github.com/gowvp/go-zlmediakit/internal/vod"
	"github.com/gowvp/go-zlmediakit/internal/webrtc"
)

// 接口响应里 code 字段的取值，和官方版 API::ApiErr 一致。
const (
	codeSuccess     = 0
	codeOtherFailed = -1
	codeNotFound    = -500
	codeAuthFailed  = -100
	codeInvalidArgs = -300
	codeException   = -400
)

// notImplementedPrefix 是占位响应 msg 的前缀；api-diff 靠这段文字判断接口是否已经实现，不能改。
const notImplementedPrefix = "go-zlm: not implemented yet: "

// Options 是创建 API 需要的外部对象，由 main（或测试）创建后传入。
type Options struct {
	// Config 是配置中心，必填。
	Config *config.Config

	// ConfigPath 是 config.ini 的路径，setServerConfig 修改后写回这里。
	ConfigPath string

	// Cookies 是 Cookie 管理器；为空时新建一个。文件访问鉴权要共用同一个时由调用方创建后传入。
	Cookies *httpcookie.Manager

	// Stats 是对象计数注册表，getStatistic 读它；为空时新建一个（全部为 0）。
	Stats *stat.Registry

	// EventPool 和 WorkPool 是两组负载统计，getThreadsLoad、getWorkThreadsLoad 读它们；为空时按空数组返回。
	EventPool, WorkPool *loadgroup.Pool

	// Media 是流注册表，流与会话管理类接口读它；为空时新建一个空的。
	Media *media.Registry

	// LoadMP4 把文件发布到播放端共用的媒体注册表。
	LoadMP4 func(vod.Options) (uint64, error)

	// Proxy 由进程入口注入，与播放服务共用媒体表。
	Proxy *proxy.Manager

	// FFmpeg 是外部拉流源管理器；为空时新建一个。
	FFmpeg *ffmpeg.SourceManager

	// PushCtx 跟随服务器退出，不由发起任务的 HTTP 请求控制。
	PushCtx context.Context

	// Sessions 是会话登记表，getAllSession、kick_session(s) 读它；为空时新建一个空的。
	Sessions *netx.Registry

	// RTP 是 RTP 收流服务管理器，openRtpServer 等接口用它；为空时按本 Options 里的配置、流注册表和会话登记表新建一个
	// （没有 Hook，也没有任何协议输出）。
	RTP *rtpserver.Manager

	// RTC 是进程共享的播放管理器，独立的 HTTP 测试可以不启动监听。
	RTC *webrtc.Manager
	// Rooms 与进程的信令监听共享房间状态。
	Rooms *webrtc.RoomManager

	// RTCOutputs 复用进程里的切片和录制工厂，让推流数据进入同一套媒体输出。
	RTCOutputs map[media.OutputKind]media.OutputFactory

	// ExePath 是 MediaServer 可执行文件路径，downloadBin 下载它；ExeDir 是它所在目录，
	// 相对路径形式的 api.downloadRoot 以它为基准。为空时取当前进程的可执行文件。
	ExePath, ExeDir string

	// Hooks 是 Hook 客户端，downloadFile 在密钥没通过时用它回调 on_http_access；为空表示没有监听者。
	Hooks *hook.Client

	// Restart 在 restartServer 响应发出一秒后被调用，由入口负责真正重启进程；为空时只回响应。
	Restart func()

	// MediaHTTP 可单独挂载公开媒体协商，管理路由仅存在于 New 的私有监听。
	MediaHTTP *httpx.Server
}

// API 是接口框架：持有路由表和各接口依赖的对象。创建后不再修改，可被多个 goroutine 同时使用。
type API struct {
	opts    Options
	cfg     *config.Config
	cookies *httpcookie.Manager
	ffmpeg  *ffmpeg.SourceManager
	pushers *proxy.PusherManager
	hs      *httpx.Server
	snap    *snap.Service
	routes  map[string]route
	paths   []string // 全部已登记路径，登记完成后按不区分大小写的字典序排列，getApiList 直接输出
}

// route 是一条路由：登记时的路径原样保存（getApiList 输出时保留大小写）。
type route struct {
	path string
	fn   func(c *call) error
}

// New 创建 API 并登记全部路由。
// 允许超长：需要集中初始化依赖组件并挂载全部功能路由。
func New(hs *httpx.Server, opts Options) (*API, error) {
	if opts.Config == nil {
		return nil, errors.New("webapi: 缺少 Config")
	}
	if opts.Rooms == nil {
		opts.Rooms = webrtc.NewRoomManager(context.Background(), opts.Config)
	}
	if opts.Cookies == nil {
		opts.Cookies = httpcookie.New(nil)
	}
	if opts.Stats == nil {
		opts.Stats = stat.NewRegistry()
	}
	if opts.Media == nil {
		opts.Media = media.NewRegistry(func() media.RegistryConfig { return media.RegistryConfigFrom(opts.Config.Snapshot()) })
	}
	if opts.Sessions == nil {
		opts.Sessions = netx.NewRegistry()
	}
	if opts.RTP == nil {
		opts.RTP = rtpserver.NewManager(&rtpserver.Env{Config: opts.Config, Registry: opts.Media, Sessions: opts.Sessions})
	}
	if opts.LoadMP4 == nil {
		streams := rtmpmedia.NewServiceRegistry(func() rtmpmedia.Config { return rtmpmedia.ConfigFrom(opts.Config.Snapshot()) }, rtmpmedia.Services{Media: opts.Media})
		opts.LoadMP4 = vod.Loader(context.Background(), streams)
	}
	if opts.Proxy == nil {
		opts.Proxy = proxy.NewManager(nil)
	}
	if opts.FFmpeg == nil {
		opts.FFmpeg = ffmpeg.NewSourceManager(opts.Config)
	}
	if opts.PushCtx == nil {
		opts.PushCtx = context.Background()
	}
	if err := fillExePaths(&opts); err != nil {
		return nil, err
	}
	opts.FFmpeg.BindRegistry(opts.Media, opts.ExeDir)
	a := &API{
		opts:    opts,
		cfg:     opts.Config,
		cookies: opts.Cookies,
		ffmpeg:  opts.FFmpeg,
		hs:      hs,
		snap:    snap.New(opts.Config, opts.ExeDir, nil),
		routes:  map[string]route{},
	}
	opts.Rooms.Media = webrtc.RoomMedia{RTC: opts.RTC, Hooks: opts.Hooks, Registry: opts.Media, Outputs: opts.RTCOutputs}
	a.pushers = proxy.NewPusherManager(opts.PushCtx, opts.Media, a.pushLocal)
	a.registerAll()
	hs.Handle(httpx.StageEvent, a.handle)
	if opts.MediaHTTP != nil {
		opts.MediaHTTP.Handle(httpx.StageEvent, a.handleMedia)
	}
	return a, nil
}

// handle 是挂在事件阶段的处理器：路径（不区分大小写）命中路由才接手，其余交给后面的阶段。
func (a *API) handle(w http.ResponseWriter, r *httpx.Request) bool {
	rt, ok := a.routes[lowerASCII(r.Path)]
	if !ok {
		return false
	}
	a.run(w, r, rt)
	return true
}

// handleMedia 只转发公开的 WebRTC 协商路由；管理路由不会落到公开服务。
func (a *API) handleMedia(w http.ResponseWriter, r *httpx.Request) bool {
	path := lowerASCII(r.Path)
	switch path {
	case rtcPath, whipPath, whepPath, deleteRTCPath:
		return a.handle(w, r)
	default:
		return false
	}
}

// run 执行一条路由：合并参数、调用处理函数，再按结果回复。
func (a *API) run(w http.ResponseWriter, r *httpx.Request, rt route) {
	c := &call{api: a, w: w, r: r, path: rt.path, val: map[string]any{"code": codeSuccess}}
	// WebRTC 把正文原样当作 SDP，按 Content-Type 解表单会提前读完正文。
	if rt.path != rtcPath && rt.path != whipPath && rt.path != whepPath {
		c.args = collectArgs(r)
	}
	err := rt.fn(c)
	switch {
	case c.replied:
	case err == nil:
		a.reply(c, httpx.Reply{Status: http.StatusOK, Headers: c.headers}, c.val)
	default:
		a.replyError(c, err)
	}
}

// replyError 把错误转成响应：业务异常带自己的状态码、消息、头和体，并在响应发出后关闭连接；
// 其他错误统一按 -400 回复，没有额外的头和体，也不关闭连接。
func (a *API) replyError(c *call, err error) {
	var ae *apiError
	if !errors.As(err, &ae) {
		slog.Warn("接口处理出错", "path", c.path, "err", err)
		a.reply(c, httpx.Reply{Status: http.StatusOK}, map[string]any{"code": codeException, "msg": err.Error()})
		return
	}
	body := maps.Clone(ae.body)
	if body == nil {
		body = map[string]any{}
	}
	body["code"] = ae.code
	body["msg"] = ae.msg
	a.reply(c, httpx.Reply{Status: http.StatusOK, Headers: ae.headers, Shutdown: true}, body)
}

// reply 把 JSON 体按官方版风格写出，Content-Type 由核心补上字符集。
func (a *API) reply(c *call, rep httpx.Reply, body map[string]any) {
	data, err := jsonx.Marshal(body)
	if err != nil {
		// 体里只放字符串、数字和嵌套的 map、切片，不会写不出来；真出现了就按异常回复。
		slog.Error("序列化接口响应失败", "path", c.path, "err", err)
		data = []byte(`{"code":-400,"msg":"marshal failed"}`)
	}
	rep.ContentType = "application/json"
	rep.Body = data
	c.replied = true
	a.hs.Respond(c.w, c.r.Request, rep)
}

// register 登记一条路由；同一路径（不区分大小写）重复登记以第一次为准，和官方版 map::emplace 一致。
func (a *API) register(path string, fn func(c *call) error) {
	key := lowerASCII(path)
	if _, dup := a.routes[key]; dup {
		return
	}
	a.routes[key] = route{path: path, fn: fn}
	a.paths = append(a.paths, path)
}

// sortPaths 按不区分大小写的字典序整理路径列表，和官方版 std::map<..., StrCaseCompare> 的遍历顺序一致。
func (a *API) sortPaths() {
	slices.SortFunc(a.paths, func(x, y string) int { return strings.Compare(lowerASCII(x), lowerASCII(y)) })
}

// lowerASCII 把 A-Z 变成 a-z，其他字节（包括非法的 UTF-8）原样保留，对应官方版 strcasecmp 在 C 语言区域下的比较。
func lowerASCII(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}
