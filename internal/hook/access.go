package hook

import (
	"context"
	"math"
)

// keyOnHTTPAccess 是 on_http_access 的地址配置键。
const keyOnHTTPAccess = "hook.on_http_access"

// HeaderKeyPrefix 是请求头放进 on_http_access 请求体时的字段名前缀，比如 header.Host。
const HeaderKeyPrefix = "header."

// AccessRequest 是 on_http_access 要告诉业务服务的一次文件或目录访问。
type AccessRequest struct {
	Session  Session
	Path     string            // 请求路径（已规范化）
	FilePath string            // 对应的磁盘文件或目录路径
	IsDir    bool              // 访问的是不是目录
	Params   string            // 查询串原文
	Headers  map[string]string // 请求头，名字按标准库规范化（每段首字母大写）；和官方版的差异已登记在 docs/deviations.md
}

// AccessResult 是 on_http_access 的结论：Err 为空表示放行；Path 是这次结论管到的目录（空表示当前目录）；
// Second 是结论缓存多少秒，0 表示不缓存。
type AccessResult struct {
	Err    string
	Path   string
	Second int
}

// HTTPAccessEnabled 返回 on_http_access 是否开启（总开关打开且地址不为空）。
func (c *Client) HTTPAccessEnabled() bool { return c.Enabled(keyOnHTTPAccess) }

// HTTPAccess 发送 on_http_access 询问客户端能否访问文件。调用前要先确认 HTTPAccessEnabled。
// 接口访问失败（网络错误、状态码不是 200、code 不是 0 等）时 Err 是失败原因，只表示这一次不能访问，不缓存；
// 成功时取响应里的 err、path、second 三个字段，缺了的按空串和 0 算。同步等待响应。
func (c *Client) HTTPAccess(ctx context.Context, req AccessRequest) AccessResult {
	body := map[string]any{
		"ip": req.Session.IP, "port": req.Session.Port, "id": req.Session.ID,
		"path": req.Path, "file_path": req.FilePath, "is_dir": req.IsDir, "params": req.Params,
	}
	for name, value := range req.Headers {
		body[HeaderKeyPrefix+name] = value
	}
	obj, err := c.postAwait(ctx, c.cfg.Snapshot().Get(keyOnHTTPAccess), body)
	if err != nil {
		return AccessResult{Err: err.Error()}
	}
	return AccessResult{Err: stringField(obj, "err"), Path: stringField(obj, "path"), Second: jsonSeconds(obj["second"])}
}

// stringField 按 asString 规则取对象里的字段，缺失或不能转成字符串时是空串。
func stringField(obj map[string]any, key string) string {
	if s, ok := jsonString(obj[key]); ok {
		return s
	}
	return ""
}

// jsonSeconds 把响应里的 second 转成秒数：整数照取，布尔按 1 和 0，其余（缺失、字符串、超出 32 位）按 0，也就是不缓存。
func jsonSeconds(v any) int {
	if b, ok := v.(bool); ok {
		if b {
			return 1
		}
		return 0
	}
	n, ok := jsonInt(v)
	if !ok || n < math.MinInt32 || n > math.MaxInt32 {
		return 0
	}
	return int(n)
}
