package harness

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"strconv"
	"strings"
	"unicode"
)

// maxDocNameLen 是 Doc 观测名字允许的最大字符数：名字只用来在差异报告里认出是哪一条观测。
const maxDocNameLen = 128

// kindDoc 是文档观测的种类名，也是金样里 kind 字段的取值。
const kindDoc = "doc"

// docObs 是用例自己和被测服务交互之后整理成的一份 JSON 文档（比如一次 RTMP 会话的消息记录）；
// body 是规范化后的 JSON 文本：键按字母序，制表符缩进，数字保持原文。
type docObs struct {
	name string
	note string
	body []byte
}

// kindName 返回 doc。
func (docObs) kindName() string { return kindDoc }

// DocFunc 是 Doc 交给被测服务执行的一段交互：拿到服务（用 ServerAddr 取非 HTTP 端口的地址），
// 返回要记录的文档；文档里能放 map、切片、字符串、数字、布尔和 nil，会被编成 JSON。
type DocFunc func(srv Server) (any, error)

// Doc 对被测服务执行 fn，把它返回的文档记成一条 doc 观测。双地址模式下 fn 会在官方版和 Go 版上各执行一次，
// 两边的文档逐条比对。规则作用于文档的 JSON 文本（InBody），用来承认“这里每次运行都不一样”的值，
// 比如握手里的随机字节。协议会话这类不是 HTTP 的结果（RTMP 握手与消息、断开方式）就用它登记，
// 这样同样的录制、比对和变异检查对它也适用。
func (c *Case) Doc(name string, fn DocFunc, rules ...Rule) {
	c.t.Helper()
	if err := checkDocName(name); err != nil {
		c.fatalf("Doc: %v", err)
	}
	compiled := c.compile(rules)
	srv := c.needServer()
	value, err := fn(srv)
	if err != nil {
		c.fatalf("Doc %s%s: %v", name, c.sideLabel(false), err)
	}
	o, err := encodeDocObs(name, c.note, value, compiled, c.env.vars)
	if err != nil {
		c.fatalf("规范化文档观测 %s: %v", name, err)
	}
	c.note = ""
	c.obs = append(c.obs, o)
	c.peerDoc(name, o.note, fn, compiled)
}

// peerDoc 在双地址模式下对 Go 版一侧也执行同一段交互，按它自己的变量表规范化后记下观测；其他模式什么都不做。
func (c *Case) peerDoc(name, note string, fn DocFunc, rules []compiledRule) {
	c.t.Helper()
	if c.env.peer == nil {
		return
	}
	value, err := fn(c.env.peer)
	if err != nil {
		c.fatalf("Doc %s%s: %v", name, c.sideLabel(true), err)
	}
	o, err := encodeDocObs(name, note, value, rules, c.env.peerVars)
	if err != nil {
		c.fatalf("规范化文档观测%s %s: %v", c.sideLabel(true), name, err)
	}
	c.peerObs = append(c.peerObs, o)
}

// ServerAddr 返回被测服务上某个非 HTTP 端口的 host:port：host 和 HTTP 端口用的是同一个，
// 自启的服务都在本机回环地址上，外部地址模式用外部服务给出的主机名。
func ServerAddr(srv Server, port int) string {
	host, _, err := net.SplitHostPort(serverHostPort(srv))
	if err != nil {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}

// checkDocName 校验 Doc 的名字：不能为空，不能超长，不能含控制字符。
func checkDocName(name string) error {
	if strings.TrimSpace(name) == "" {
		return fmt.Errorf("名字不能为空")
	}
	if n := len([]rune(name)); n > maxDocNameLen {
		return fmt.Errorf("名字有 %d 个字符，超过上限 %d", n, maxDocNameLen)
	}
	if strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return fmt.Errorf("名字不能含控制字符: %q", name)
	}
	return nil
}

// encodeDocObs 把用例给出的文档编成观测：先编成规范化的 JSON，再对文本施加规则；
// 规则改写之后必须仍是合法的 JSON，否则金样没法保存。
func encodeDocObs(name, note string, value any, rules []compiledRule, vars *varTable) (docObs, error) {
	if err := checkRuleKinds(rules, kindDoc, whereBody); err != nil {
		return docObs{}, err
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return docObs{}, fmt.Errorf("文档不能编成 JSON: %w", err)
	}
	body, err := canonicalJSON(raw)
	if err != nil {
		return docObs{}, err
	}
	body, err = applyTextRules(body, rules, whereBody, vars)
	if err != nil {
		return docObs{}, fmt.Errorf("文档内容: %w", err)
	}
	if body, err = canonicalJSON(body); err != nil {
		return docObs{}, fmt.Errorf("规则改写之后的文档不是合法 JSON: %w", err)
	}
	return docObs{name: name, note: note, body: body}, nil
}

// canonicalJSON 把一个 JSON 文本规范化：键按字母序，制表符缩进，不转义 <、>、&，数字保持原文。
// 录制和比对都过这一道，所以排版不会造成差异。
func canonicalJSON(raw []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "\t")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// goldenDoc 是金样里的 doc 观测：value 直接写成 JSON，审查者能在金样里读到文档本身。
type goldenDoc struct {
	Kind  string          `json:"kind"`
	Name  string          `json:"name"`
	Note  string          `json:"note,omitempty"`
	Value json.RawMessage `json:"value"`
}

// docToGolden 把文档观测转成金样条目。
func docToGolden(v docObs) goldenDoc {
	return goldenDoc{Kind: kindDoc, Name: v.name, Note: v.note, Value: json.RawMessage(v.body)}
}

// decodeDocObs 解码 doc 条目：name 与 value 必填，名字要合法，value 必须是合法 JSON。
func decodeDocObs(raw json.RawMessage) (observation, error) {
	var g goldenDoc
	if err := decodeStrictJSON(raw, &g); err != nil {
		return nil, err
	}
	if err := requireFields(raw, "", "name", "value"); err != nil {
		return nil, err
	}
	if err := checkDocName(g.Name); err != nil {
		return nil, err
	}
	body, err := canonicalJSON(g.Value)
	if err != nil {
		return nil, fmt.Errorf("value 不是合法的 JSON: %w", err)
	}
	return docObs{name: g.Name, note: g.Note, body: body}, nil
}

// diffDocObs 比较两条 doc 观测：名字和文档内容，内容按 JSON 路径逐值比对。
func diffDocObs(want, got docObs) []string {
	var out []string
	if want.name != got.name {
		out = append(out, fmt.Sprintf("名字: 期望 %q, 实际 %q", want.name, got.name))
	}
	return append(out, diffBody("文档", want.body, got.body)...)
}
