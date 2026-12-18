package apidiff

import (
	"encoding/json"
	"strings"
)

const (
	// NotImplementedMarker 是 Go 版给还没实现的接口挂的占位处理器返回的 msg 前缀。
	// 约定的完整响应是 {"code":-1,"msg":"go-zlm: not implemented yet: <路径>"}（见 ZLM-57）。
	NotImplementedMarker = "go-zlm: not implemented yet"

	// notImplementedCode 是占位响应的 code。
	notImplementedCode = -1
)

// IsNotImplemented 判断响应体是不是 Go 版的「待实现」占位响应：必须是 JSON，code 为 -1，msg 以 NotImplementedMarker 开头。
// 只看 code 为 -1 不够（官方版的很多错误也是 -1），只看文字也不够（别的错误文字里可能引用这句话），所以两个条件都要满足。
func IsNotImplemented(body []byte) bool {
	var r struct {
		Code *int   `json:"code"`
		Msg  string `json:"msg"`
	}
	if err := json.Unmarshal(body, &r); err != nil || r.Code == nil {
		return false
	}
	return *r.Code == notImplementedCode && strings.HasPrefix(r.Msg, NotImplementedMarker)
}
