package webapi

import (
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/gowvp/go-zlmediakit/internal/httpx"
	"github.com/gowvp/go-zlmediakit/internal/jsonx"
)

const (
	// formContentType 和 jsonContentType 是合并请求体参数时认的 Content-Type 前缀（区分大小写，只看开头）。
	formContentType = "application/x-www-form-urlencoded"
	jsonContentType = "application/json"

	// requiredMissedPrefix 是缺必填参数时 msg 的前缀。
	requiredMissedPrefix = "Required parameter missed: "
)

// quotedName 用来从 CHECK_ARGS 的原文里取出被引号括起来的参数名。
var quotedName = regexp.MustCompile(`"([^"]*)"`)

// argEntry 是一个参数：key 保留第一次出现时的写法，之后同名（不区分大小写）的只更新值。
type argEntry struct {
	key, value string
}

// argMap 是合并后的参数，键不区分大小写；对应官方版的 ApiArgsType（带 StrCaseCompare 的 std::map）。
type argMap map[string]*argEntry

// set 写入一个参数：同名的更新值并保留原来的键写法，没有就新增。
func (m argMap) set(key, value string) {
	lk := lowerASCII(key)
	if e, ok := m[lk]; ok {
		e.value = value
		return
	}
	m[lk] = &argEntry{key: key, value: value}
}

// get 取参数值，不存在返回空串。
func (m argMap) get(key string) string {
	if e, ok := m[lowerASCII(key)]; ok {
		return e.value
	}
	return ""
}

// pairs 返回全部参数（键用第一次出现时的写法）。
func (m argMap) pairs() map[string]string {
	out := make(map[string]string, len(m))
	for _, e := range m {
		out[e.key] = e.value
	}
	return out
}

// collectArgs 按官方版 getAllArgs 合并参数：先放表单或 JSON 请求体里的，再放 URL 参数，URL 的覆盖请求体的。
// 同一个来源里重复的键以最后出现的为准。
func collectArgs(r *httpx.Request) argMap {
	m := argMap{}
	ct := r.Header.Get("Content-Type")
	switch {
	case strings.HasPrefix(ct, formContentType):
		if args, err := httpx.FormArgs(r.Request); err == nil {
			for _, kv := range args {
				m.set(kv.Key, kv.Value)
			}
		}
	case strings.HasPrefix(ct, jsonContentType):
		addJSONArgs(m, r.Request)
	}
	for _, kv := range r.Query {
		m.set(kv.Key, kv.Value)
	}
	return m
}

// addJSONArgs 把 JSON 请求体顶层对象的成员当作参数：值转成字符串；请求体为空、解析失败、顶层不是对象时什么也不加；
// 遇到数组或对象值就停止，前面已经加入的保留（官方版 asString 抛异常后被捕获，已加入的不撤销）。
func addJSONArgs(m argMap, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil || len(body) == 0 {
		return
	}
	v, err := jsonx.Parse(body)
	obj, ok := v.(map[string]any)
	if err != nil || !ok {
		return
	}
	for _, key := range sortedKeys(obj) {
		s, ok := jsonString(obj[key])
		if !ok {
			return
		}
		m.set(key, s)
	}
}

// jsonString 对应 jsoncpp 的 asString：字符串原样，数字写成十进制，布尔写 true/false，null 是空串，数组和对象不能转换。
func jsonString(v any) (string, bool) {
	switch x := v.(type) {
	case nil:
		return "", true
	case string:
		return x, true
	case bool:
		if x {
			return "true", true
		}
		return "false", true
	case json.Number:
		return x.String(), true
	}
	return "", false
}

// sortedKeys 返回 map 的键，按字节序排列，和 jsoncpp getMemberNames 的顺序一致。
func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// call 是一次接口调用的上下文：请求、合并后的参数、要写进响应的头和体。
type call struct {
	api     *API
	w       http.ResponseWriter
	r       *httpx.Request
	path    string
	args    argMap
	headers []httpx.Header // 对应官方版的 headerOut，允许同名多个（比如两个 Set-Cookie）
	val     map[string]any // 对应官方版的 val，处理函数往里填 data 等字段
	replied bool           // 处理函数已经自己回复了（下载文件、401 等），框架不再回复
}

// Value 取参数值，顺序和官方版一致：合并后的参数，空的再找 URL 参数，还空再找同名的请求头。
func (c *call) Value(key string) string {
	if v := c.args.get(key); v != "" {
		return v
	}
	if v, ok := c.r.Query.Get(key); ok && v != "" {
		return v
	}
	return c.r.Header.Get(key)
}

// require 对应官方版的 CHECK_ARGS：text 是源码里参数列表的原文（比如 `"schema","vhost"`），
// 里面任何一个参数取值为空就返回 -300，msg 里照抄这段原文。
func (c *call) require(text string) error {
	for _, m := range quotedName.FindAllStringSubmatch(text, -1) {
		if c.Value(m[1]) == "" {
			return &apiError{code: codeInvalidArgs, msg: requiredMissedPrefix + text}
		}
	}
	return nil
}

// setHeader 对应官方版 headerOut[name] = value：已有同名头就改第一个，没有就追加。
func (c *call) setHeader(name, value string) {
	for i := range c.headers {
		if strings.EqualFold(c.headers[i].Name, name) {
			c.headers[i].Value = value
			return
		}
	}
	c.headers = append(c.headers, httpx.Header{Name: name, Value: value})
}

// addHeader 对应官方版 headerOut.emplace_force：不管有没有同名头都追加一个。
func (c *call) addHeader(name, value string) {
	c.headers = append(c.headers, httpx.Header{Name: name, Value: value})
}

// apiError 是业务异常，对应官方版的 ApiRetException：带状态码、消息，以及要随响应发出的头和体。
type apiError struct {
	code    int
	msg     string
	headers []httpx.Header
	body    map[string]any
}

// Error 返回异常消息。
func (e *apiError) Error() string { return e.msg }
