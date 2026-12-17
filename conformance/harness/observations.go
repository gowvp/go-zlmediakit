package harness

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
)

// 观测种类名，同时也是金样里 kind 字段的取值。
const (
	kindHTTP = "http"
	kindHook = "hook"
	kindCLI  = "cli"
	kindFile = "file"
)

// rawRequestMethod 是 Raw 请求在金样里的方法名：Raw 请求按字节原样发送，
// 没有方法、目标、头可言，整段字节放在请求体里。
const rawRequestMethod = "RAW"

// hostPlaceholder 是金样里请求 Host 头的值，保证金样与端口无关。
const hostPlaceholder = "{{host}}"

// observation 是用例运行期收集的一条观测，结束时写入或比对金样。
type observation interface {
	// kindName 返回金样里 kind 字段的取值。
	kindName() string
}

// httpObs 是一次 HTTP 往返；conn 与 connSeq 只在长连接用例里有值（连接编号和连接内的请求序号）。
type httpObs struct {
	note    string
	req     encodedHTTPReq
	resp    encodedHTTPResp
	conn    int
	connSeq int
}

// kindName 返回 http。
func (httpObs) kindName() string { return kindHTTP }

// hookObs 是被测服务发来的一条 Hook 请求；index 是该路径上的第几次（从 1 起）。
type hookObs struct {
	path  string
	index int
	req   encodedHTTPReq
}

// kindName 返回 hook。
func (hookObs) kindName() string { return kindHook }

// cliObs 是一次命令行运行的结果。
type cliObs struct {
	args   []string
	exit   int
	stdout []byte
	stderr []byte
}

// kindName 返回 cli。
func (cliObs) kindName() string { return kindCLI }

// fileObs 是从被测服务取回的一个文件；带规则时 size 与 sha256 是规范化之后内容的大小和哈希。
type fileObs struct {
	note    string
	path    string
	exists  bool
	size    int64
	sha256  string
	content []byte
}

// kindName 返回 file。
func (fileObs) kindName() string { return kindFile }

// encodedHTTPReq 是金样里的请求（HTTP 请求或 Hook 请求）。
type encodedHTTPReq struct {
	method  string
	target  string
	version string
	headers []Header
	body    []byte
}

// encodedHTTPResp 是金样里的响应。
type encodedHTTPResp struct {
	version string
	reason  string
	status  int
	headers []Header
	chunked bool
	body    []byte
}

// encodeHTTPRequest 把用例的请求编成金样里的请求：保留 {{变量}} 原文，补上 Host 与 Content-Length
// （补头逻辑与线上发送共用 defaultRequestHeaders）；Raw 请求整段字节放进请求体。
func encodeHTTPRequest(req Request) encodedHTTPReq {
	if len(req.Raw) > 0 {
		return encodedHTTPReq{method: rawRequestMethod, headers: []Header{}, body: slices.Clone(req.Raw)}
	}
	return encodedHTTPReq{
		method:  cmp.Or(req.Method, "GET"),
		target:  req.Target,
		version: cmp.Or(req.Version, "HTTP/1.1"),
		headers: defaultRequestHeaders(req.Headers, hostPlaceholder, len(req.Body)),
		body:    slices.Clone(req.Body),
	}
}

// encodeHTTPResponse 对响应施加内置 Date 规则和用例给的规则，得到金样里的响应；
// 录制和比对走的是同一条路径，规则不满足一律报错。
func encodeHTTPResponse(resp Response, rules []compiledRule, vars *varTable) (encodedHTTPResp, error) {
	headers, body, err := normalizeMessage(resp.Headers, resp.Body, rules, vars, true)
	if err != nil {
		return encodedHTTPResp{}, err
	}
	return encodedHTTPResp{
		version: resp.Version, reason: resp.Reason, status: resp.Status,
		headers: headers, chunked: resp.Chunked, body: body,
	}, nil
}

// normalizeMessage 对一条 HTTP 消息的头和体施加规则；isResponse 为真时先施加内置的 Date 规则。
func normalizeMessage(headers []Header, body []byte, rules []compiledRule, vars *varTable, isResponse bool) ([]Header, []byte, error) {
	var err error
	if isResponse {
		if headers, err = normalizeResponseHeaders(headers); err != nil {
			return nil, nil, err
		}
	}
	if headers, err = applyHeaderRules(headers, rules, vars); err != nil {
		return nil, nil, err
	}
	body, err = applyTextRules(body, rules, whereBody, vars)
	if err != nil {
		return nil, nil, err
	}
	return headers, body, nil
}

// encodeHTTPObs 把一次 HTTP 往返编成观测；规则的作用位置只能是体或头。
func encodeHTTPObs(req Request, resp Response, rules []compiledRule, vars *varTable, note string) (httpObs, error) {
	if err := checkRuleKinds(rules, kindHTTP, whereBody, whereHeader); err != nil {
		return httpObs{}, err
	}
	enc, err := encodeHTTPResponse(resp, rules, vars)
	if err != nil {
		return httpObs{}, err
	}
	return httpObs{note: note, req: encodeHTTPRequest(req), resp: enc}, nil
}

// encodeHookObs 对收到的 Hook 请求施加规则，编成观测；规则的作用位置只能是体或头。
func encodeHookObs(path string, index int, call HookCall, rules []compiledRule, vars *varTable) (hookObs, error) {
	if err := checkRuleKinds(rules, kindHook, whereBody, whereHeader); err != nil {
		return hookObs{}, err
	}
	headers, body, err := normalizeMessage(call.Headers, call.Body, rules, vars, false)
	if err != nil {
		return hookObs{}, err
	}
	req := encodedHTTPReq{method: call.Method, target: call.Target, version: call.Version, headers: headers, body: body}
	return hookObs{path: path, index: index, req: req}, nil
}

// encodeCLIObs 对命令行的标准输出和标准错误分别施加规则，编成观测；规则的作用位置只能是这两者。
func encodeCLIObs(args []string, res CLIResult, rules []compiledRule, vars *varTable) (cliObs, error) {
	if err := checkRuleKinds(rules, kindCLI, whereStdout, whereStderr); err != nil {
		return cliObs{}, err
	}
	stdout, err := applyTextRules(res.Stdout, rules, whereStdout, vars)
	if err != nil {
		return cliObs{}, fmt.Errorf("标准输出: %w", err)
	}
	stderr, err := applyTextRules(res.Stderr, rules, whereStderr, vars)
	if err != nil {
		return cliObs{}, fmt.Errorf("标准错误: %w", err)
	}
	return cliObs{args: slices.Clone(args), exit: res.ExitCode, stdout: stdout, stderr: stderr}, nil
}

// encodeFileObs 把取回的文件编成观测。带规则时规则作用于内容，大小和哈希按规范化之后的内容算，
// 这样内容里允许变化的部分不会让哈希每次都不同；文件不存在时没有内容可施加规则。
func encodeFileObs(remote string, fr FileResult, rules []compiledRule, vars *varTable, note string) (fileObs, error) {
	if err := checkRuleKinds(rules, kindFile, whereBody); err != nil {
		return fileObs{}, err
	}
	if !fr.Exists {
		return fileObs{note: note, path: remote}, nil
	}
	if len(rules) == 0 {
		return fileObs{note: note, path: remote, exists: true, size: fr.Size, sha256: fr.SHA256, content: fr.Content}, nil
	}
	if fr.Content == nil {
		return fileObs{}, fmt.Errorf("规则需要文件内容，请在 FileOptions 里设置 Content: true")
	}
	content, err := applyTextRules(fr.Content, rules, whereBody, vars)
	if err != nil {
		return fileObs{}, fmt.Errorf("文件内容: %w", err)
	}
	sum := sha256.Sum256(content)
	return fileObs{note: note, path: remote, exists: true, size: int64(len(content)), sha256: hex.EncodeToString(sum[:]), content: content}, nil
}
