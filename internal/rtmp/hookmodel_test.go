package rtmp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

// jsoncppSyntaxText 是 jsoncpp 在应答体开头就不是合法 JSON 时的错误文字，列号固定为 1。
const jsoncppSyntaxText = "* Line 1, Column 1\n  Syntax error: value, object or array expected.\n"

// hookModel 模拟官方版 Hook 层在 RTMP 鉴权里的外部表现：向接收器发请求，再按应答决定放行、
// 拒绝（带固定格式的文字）还是一直没有结果。Hook 层本身由别的功能卡实现，这里只给协议层的回放用，
// 文字格式来自官方版实测的金样。
type hookModel struct {
	base   string
	client *http.Client
}

// newHookModel 创建模型：base 是 Hook 前缀地址，timeout 对应 hook.timeoutSec。
func newHookModel(base string, timeout time.Duration) *hookModel {
	return &hookModel{base: base, client: &http.Client{Timeout: timeout}}
}

// check 把一次鉴权请求发到接收器：放行返回 nil，拒绝返回带文字的错误；
// 官方版在应答 JSON 不是对象时没有任何结果，这里表现为一直阻塞到连接结束。
func (h *hookModel) check(ctx context.Context, name string, info MediaInfo) error {
	text, hang := h.verdict(ctx, name, info)
	if hang {
		<-ctx.Done()
		return ctx.Err()
	}
	if text == "" {
		return nil
	}
	return errors.New(text)
}

// verdict 发请求并解读应答，返回拒绝文字（空表示放行）以及是否应该一直没有结果。
func (h *hookModel) verdict(ctx context.Context, name string, info MediaInfo) (text string, hang bool) {
	body, err := json.Marshal(map[string]any{
		"app": info.App, "params": info.Params, "schema": info.Protocol, "stream": info.Stream, "vhost": info.Vhost,
	})
	if err != nil {
		return err.Error(), false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.base+"/"+name, bytes.NewReader(body))
	if err != nil {
		return err.Error(), false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := h.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", true
		}
		return networkErrText(err), false
	}
	defer func() { _ = resp.Body.Close() }() // 尽力清理：测试里读完应答就丢弃
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return networkErrText(err), false
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Sprintf("[bad http status code]:%d", resp.StatusCode), false
	}
	return parseVerdict(data)
}

// networkErrText 返回传输失败时的文字：超时用官方版固定的写法。
func networkErrText(err error) string {
	if os.IsTimeout(err) || errors.Is(err, context.DeadlineExceeded) {
		return "[network err]:2(wait http response complete timeout)"
	}
	return "[network err]:" + err.Error()
}

// parseVerdict 按官方版规则解读应答体：不是合法 JSON 报解析失败；顶层不是对象时没有结果；
// code 不是整数、不为 0 时分别给出对应文字。
func parseVerdict(data []byte) (text string, hang bool) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return "[parse json failed]:" + jsoncppErrorText(data), false
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return "", true
	}
	code, isInt := intCode(obj["code"])
	if !isInt {
		return "[json code]:code not int:" + renderValue(obj["code"]), false
	}
	if code != 0 {
		return fmt.Sprintf("[auth failed]: code:%d msg:%s", code, renderValue(obj["msg"])), false
	}
	return "", false
}

// jsoncppErrorText 复现 jsoncpp 对两类坏应答的报错：开头不是 JSON 值，或对象写到一半就结束。
func jsoncppErrorText(data []byte) string {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) > 0 && trimmed[0] == '{' {
		return fmt.Sprintf("* Line 1, Column %d\n  Missing '}' or object member name\n", len(data)+1)
	}
	return jsoncppSyntaxText
}

// intCode 判断 JSON 值能不能当 jsoncpp 的 int：32 位范围内的整数值（含 1.0 这样的整数小数）。
func intCode(v any) (int, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	f, err := strconv.ParseFloat(n.String(), 64)
	if err != nil || f != math.Trunc(f) || f < math.MinInt32 || f > math.MaxInt32 {
		return 0, false
	}
	return int(f), true
}

// renderValue 按 jsoncpp 的输出风格写一个 JSON 值：字符串带引号、非 ASCII 转成 \uXXXX，null 写 null。
func renderValue(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case string:
		return quoteASCII(x)
	case json.Number:
		f, err := strconv.ParseFloat(x.String(), 64)
		if err != nil {
			return x.String()
		}
		return strconv.FormatFloat(f, 'g', -1, 64)
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err.Error()
	}
	return string(raw)
}

// quoteASCII 把字符串写成带引号、只含 ASCII 的 JSON 字面量。
func quoteASCII(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r < 0x20 || r > 0x7e:
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}
