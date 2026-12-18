package harness

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
)

// 金样里 HTTP 状态码的合法范围，和读取响应时的校验一致。
const (
	goldenMinStatus = 100
	goldenMaxStatus = 999
)

// loadGoldenV2 严格读取金样文件，格式不对、字段缺失、多余内容一律报错。
func loadGoldenV2(path string) ([]observation, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parseGoldenV2(raw)
}

// parseGoldenV2 解析金样文本：顶层必须有 spec_version 和 observations，版本必须是当前版本。
func parseGoldenV2(raw []byte) ([]observation, error) {
	var doc struct {
		SpecVersion  int               `json:"spec_version"`
		Observations []json.RawMessage `json:"observations"`
	}
	if err := decodeStrictJSON(raw, &doc); err != nil {
		return nil, fmt.Errorf("解析金样: %w", err)
	}
	if err := requireFields(raw, "", "spec_version", "observations"); err != nil {
		return nil, fmt.Errorf("解析金样: %w", err)
	}
	if doc.SpecVersion != GoldenSpecVersion {
		return nil, fmt.Errorf("不支持的 spec_version=%d（当前是 %d）", doc.SpecVersion, GoldenSpecVersion)
	}
	out := make([]observation, 0, len(doc.Observations))
	for i, item := range doc.Observations {
		o, err := decodeObservation(item)
		if err != nil {
			return nil, fmt.Errorf("观测 #%d: %w", i+1, err)
		}
		out = append(out, o)
	}
	return out, nil
}

// decodeStrictJSON 解码一个 JSON 值：不允许未知字段，值后面不允许有任何多余内容。
// 多余内容用「再读一个 token 必须是 io.EOF」来判断，dec.More 在多余内容是 } 或 ] 时查不出来。
func decodeStrictJSON(raw []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return fmt.Errorf("JSON 值后面有多余内容")
	}
	return nil
}

// requireFields 检查 JSON 对象里必填的键都出现了；nested 非空时检查顶层这个键下面的对象。
// 值为 0 或空字符串也算出现，这样「退出码 0」和「漏写」能分开。
func requireFields(raw []byte, nested string, fields ...string) error {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return err
	}
	if nested != "" {
		sub, ok := obj[nested]
		if !ok {
			return fmt.Errorf("缺少必填字段 %s", nested)
		}
		obj = nil
		if err := json.Unmarshal(sub, &obj); err != nil {
			return fmt.Errorf("%s: %w", nested, err)
		}
	}
	for _, f := range fields {
		if _, ok := obj[f]; !ok {
			return fmt.Errorf("缺少必填字段 %s", joinFieldPath(nested, f))
		}
	}
	return nil
}

// requiredGroup 描述一组必填字段：nested 为空表示条目顶层，否则是顶层某个对象下面的字段。
type requiredGroup struct {
	nested string
	fields []string
}

// requestFields 与 responseFields 是请求、响应对象里的必填字段。
var (
	requestFields  = []string{"method", "target", "version", "headers"}
	responseFields = []string{"version", "status", "reason", "headers"}
)

// requireGroups 依次检查多组必填字段，遇到第一个缺失就返回。
func requireGroups(raw []byte, groups ...requiredGroup) error {
	for _, g := range groups {
		if err := requireFields(raw, g.nested, g.fields...); err != nil {
			return err
		}
	}
	return nil
}

// joinFieldPath 把嵌套对象名和字段名拼成错误信息里的路径。
func joinFieldPath(nested, field string) string {
	if nested == "" {
		return field
	}
	return nested + "." + field
}

// decodeObservation 按 kind 把金样里的一个条目解码成观测。
func decodeObservation(raw json.RawMessage) (observation, error) {
	var head struct {
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return nil, err
	}
	switch head.Kind {
	case kindHTTP:
		return decodeHTTPObs(raw)
	case kindHook:
		return decodeHookObs(raw)
	case kindCLI:
		return decodeCLIObs(raw)
	case kindFile:
		return decodeFileObs(raw)
	case kindDoc:
		return decodeDocObs(raw)
	case "":
		return nil, fmt.Errorf("缺少必填字段 kind")
	}
	return nil, fmt.Errorf("未知的观测 kind=%q", head.Kind)
}

// decodeHTTPObs 解码 http 条目：request 与 response 的必填字段都要在。
func decodeHTTPObs(raw json.RawMessage) (observation, error) {
	var g goldenHTTP
	if err := decodeStrictJSON(raw, &g); err != nil {
		return nil, err
	}
	err := requireGroups(raw,
		requiredGroup{"", []string{"request", "response"}},
		requiredGroup{"request", requestFields},
		requiredGroup{"response", responseFields},
	)
	if err != nil {
		return nil, err
	}
	if (g.Conn == 0) != (g.ConnSeq == 0) || g.Conn < 0 || g.ConnSeq < 0 {
		return nil, fmt.Errorf("conn 与 conn_seq 必须同时出现且为正数")
	}
	req, err := requestFromGolden(g.Request)
	if err != nil {
		return nil, fmt.Errorf("request: %w", err)
	}
	resp, err := responseFromGolden(g.Response)
	if err != nil {
		return nil, fmt.Errorf("response: %w", err)
	}
	return httpObs{note: g.Note, req: req, resp: resp, conn: g.Conn, connSeq: g.ConnSeq}, nil
}

// decodeHookObs 解码 hook 条目：path、index、request 必填，index 从 1 起。
func decodeHookObs(raw json.RawMessage) (observation, error) {
	var g goldenHook
	if err := decodeStrictJSON(raw, &g); err != nil {
		return nil, err
	}
	err := requireGroups(raw,
		requiredGroup{"", []string{"path", "index", "request"}},
		requiredGroup{"request", requestFields},
	)
	if err != nil {
		return nil, err
	}
	if g.Path == "" || g.Index < 1 {
		return nil, fmt.Errorf("hook 的 path 不能为空且 index 必须从 1 起")
	}
	req, err := requestFromGolden(g.Request)
	if err != nil {
		return nil, fmt.Errorf("request: %w", err)
	}
	return hookObs{path: g.Path, index: g.Index, req: req}, nil
}

// decodeCLIObs 解码 cli 条目：args 与 exit_code 必填，args 必须是数组。
func decodeCLIObs(raw json.RawMessage) (observation, error) {
	var g goldenCLI
	if err := decodeStrictJSON(raw, &g); err != nil {
		return nil, err
	}
	if err := requireFields(raw, "", "args", "exit_code"); err != nil {
		return nil, err
	}
	if g.Args == nil {
		return nil, fmt.Errorf("args 必须是数组，不能是 null")
	}
	stdout, err := bodyFromGolden(g.StdoutText, g.StdoutB64, "stdout")
	if err != nil {
		return nil, err
	}
	stderr, err := bodyFromGolden(g.StderrText, g.StderrB64, "stderr")
	if err != nil {
		return nil, err
	}
	return cliObs{args: g.Args, exit: g.ExitCode, stdout: stdout, stderr: stderr}, nil
}

// decodeFileObs 解码 file 条目：remote_path 与 exists 必填；文件不存在时不能有大小、哈希和内容。
func decodeFileObs(raw json.RawMessage) (observation, error) {
	var g goldenFile
	if err := decodeStrictJSON(raw, &g); err != nil {
		return nil, err
	}
	if err := requireFields(raw, "", "remote_path", "exists"); err != nil {
		return nil, err
	}
	if g.RemotePath == "" {
		return nil, fmt.Errorf("remote_path 不能为空")
	}
	content, err := bodyFromGolden(g.ContentText, g.ContentB64, "content")
	if err != nil {
		return nil, err
	}
	if !g.Exists && (g.Size != 0 || g.SHA256 != "" || len(content) != 0) {
		return nil, fmt.Errorf("exists 为 false 时不能有 size、sha256、content")
	}
	return fileObs{note: g.Note, path: g.RemotePath, exists: g.Exists, size: g.Size, sha256: g.SHA256, content: content}, nil
}

// requestFromGolden 把金样里的请求还原成内存结构，headers 不能是 null。
func requestFromGolden(g goldenRequest) (encodedHTTPReq, error) {
	if g.Headers == nil {
		return encodedHTTPReq{}, fmt.Errorf("headers 必须是数组，不能是 null")
	}
	body, err := bodyFromGolden(g.BodyText, g.BodyB64, "body")
	if err != nil {
		return encodedHTTPReq{}, err
	}
	return encodedHTTPReq{method: g.Method, target: g.Target, version: g.Version, headers: headersFromGolden(g.Headers), body: body}, nil
}

// responseFromGolden 把金样里的响应还原成内存结构，状态码必须在 100～999，headers 不能是 null。
func responseFromGolden(g goldenResponse) (encodedHTTPResp, error) {
	if g.Headers == nil {
		return encodedHTTPResp{}, fmt.Errorf("headers 必须是数组，不能是 null")
	}
	if g.Status < goldenMinStatus || g.Status > goldenMaxStatus {
		return encodedHTTPResp{}, fmt.Errorf("status 必须在 %d～%d 之间，实际是 %d", goldenMinStatus, goldenMaxStatus, g.Status)
	}
	body, err := bodyFromGolden(g.BodyText, g.BodyB64, "body")
	if err != nil {
		return encodedHTTPResp{}, err
	}
	return encodedHTTPResp{
		version: g.Version, reason: g.Reason, status: g.Status,
		headers: headersFromGolden(g.Headers), chunked: g.Chunked, body: body,
	}, nil
}
