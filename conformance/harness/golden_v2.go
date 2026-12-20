package harness

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"unicode/utf8"
)

// 金样文件的权限和临时文件名模式：临时文件与金样放在同一目录，保证 Rename 是原子的。
const (
	goldenDirMode  = 0o755
	goldenFileMode = 0o644
	goldenTempGlob = ".golden-*.tmp"
)

// goldenFileOut 是写出金样时的顶层结构，observations 里放各种类的条目。
type goldenFileOut struct {
	SpecVersion  int   `json:"spec_version"`
	Observations []any `json:"observations"`
}

// goldenHTTP 是金样里的 http 观测；conn 与 conn_seq 只在长连接用例里出现。
type goldenHTTP struct {
	Kind     string         `json:"kind"`
	Note     string         `json:"note,omitempty"`
	Request  goldenRequest  `json:"request"`
	Response goldenResponse `json:"response"`
	Conn     int            `json:"conn,omitempty"`
	ConnSeq  int            `json:"conn_seq,omitempty"`
}

// goldenHook 是金样里的 hook 观测。
type goldenHook struct {
	Kind    string        `json:"kind"`
	Path    string        `json:"path"`
	Index   int           `json:"index"`
	Request goldenRequest `json:"request"`
}

// goldenCLI 是金样里的 cli 观测；退出码为 0 也必须写出来。
type goldenCLI struct {
	Kind       string   `json:"kind"`
	Args       []string `json:"args"`
	ExitCode   int      `json:"exit_code"`
	StdoutText string   `json:"stdout_text,omitempty"`
	StdoutB64  string   `json:"stdout_b64,omitempty"`
	StderrText string   `json:"stderr_text,omitempty"`
	StderrB64  string   `json:"stderr_b64,omitempty"`
}

// goldenFile 是金样里的 file 观测；文件不存在也必须写出 exists:false。
type goldenFile struct {
	Kind        string `json:"kind"`
	Note        string `json:"note,omitempty"`
	RemotePath  string `json:"remote_path"`
	Exists      bool   `json:"exists"`
	Size        int64  `json:"size,omitempty"`
	SHA256      string `json:"sha256,omitempty"`
	ContentText string `json:"content_text,omitempty"`
	ContentB64  string `json:"content_b64,omitempty"`
}

// goldenRequest 是金样里的请求，请求里没有状态码、原因短语和 chunked。
type goldenRequest struct {
	Method   string         `json:"method"`
	Target   string         `json:"target"`
	Version  string         `json:"version"`
	Headers  []goldenHeader `json:"headers"`
	BodyText string         `json:"body_text,omitempty"`
	BodyB64  string         `json:"body_b64,omitempty"`
}

// goldenResponse 是金样里的响应，响应里没有方法和目标。
type goldenResponse struct {
	Version  string         `json:"version"`
	Status   int            `json:"status"`
	Reason   string         `json:"reason"`
	Headers  []goldenHeader `json:"headers"`
	BodyText string         `json:"body_text,omitempty"`
	BodyB64  string         `json:"body_b64,omitempty"`
	Chunked  bool           `json:"chunked,omitempty"`
}

// goldenHeader 是金样里的一个头，数组顺序就是线上顺序，名字保留原始大小写。
type goldenHeader struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// writeGoldenV2 把观测原子地写成金样文件：先在内存里编码，再写同目录的临时文件，
// 最后 Rename，任何一步失败都不留临时文件，也不会改动已有的金样。
// 编码不转义 <、>、&，用制表符缩进，末尾带换行，保证审查者能直接读。
func writeGoldenV2(path string, obs []observation) error {
	doc := goldenFileOut{SpecVersion: GoldenSpecVersion, Observations: make([]any, 0, len(obs))}
	for _, o := range obs {
		g, err := observationToGolden(o)
		if err != nil {
			return err
		}
		doc.Observations = append(doc.Observations, g)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "\t")
	if err := enc.Encode(&doc); err != nil {
		return fmt.Errorf("编码金样: %w", err)
	}
	return writeFileAtomic(path, buf.Bytes())
}

// goldenRenameMu 只串行化最后的替换，避免 Windows 上并发覆盖同一目标时互相占用文件。
var goldenRenameMu sync.Mutex

// writeFileAtomic 先写同目录的唯一临时文件再 Rename 到目标，失败时删除临时文件。
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, goldenDirMode); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, goldenTempGlob)
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if err := writeAndCloseTemp(tmp, data); err != nil {
		_ = os.Remove(tmpPath) // 尽力清理：写临时文件失败，不留半成品
		return err
	}
	goldenRenameMu.Lock()
	err = os.Rename(tmpPath, path)
	goldenRenameMu.Unlock()
	if err != nil {
		_ = os.Remove(tmpPath) // 尽力清理：改名失败，不留临时文件
		return err
	}
	return nil
}

// writeAndCloseTemp 写入数据、设置权限并关闭临时文件；任何一步出错都先关闭文件再返回，不泄漏句柄。
func writeAndCloseTemp(f *os.File, data []byte) error {
	_, err := f.Write(data)
	if err == nil {
		err = f.Chmod(goldenFileMode)
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}

// observationToGolden 把内存里的观测转成对应种类的金样条目。
func observationToGolden(o observation) (any, error) {
	switch v := o.(type) {
	case httpObs:
		return goldenHTTP{
			Kind: kindHTTP, Note: v.note,
			Request: requestToGolden(v.req), Response: responseToGolden(v.resp),
			Conn: v.conn, ConnSeq: v.connSeq,
		}, nil
	case hookObs:
		return goldenHook{Kind: kindHook, Path: v.path, Index: v.index, Request: requestToGolden(v.req)}, nil
	case cliObs:
		return cliToGolden(v), nil
	case fileObs:
		return fileToGolden(v), nil
	case docObs:
		return docToGolden(v), nil
	}
	return nil, fmt.Errorf("未知的观测类型 %T", o)
}

// cliToGolden 把命令行观测转成金样条目；args 保证写成数组而不是 null。
func cliToGolden(v cliObs) goldenCLI {
	g := goldenCLI{Kind: kindCLI, Args: append([]string{}, v.args...), ExitCode: v.exit}
	g.StdoutText, g.StdoutB64 = textOrB64(v.stdout)
	g.StderrText, g.StderrB64 = textOrB64(v.stderr)
	return g
}

// fileToGolden 把文件观测转成金样条目。
func fileToGolden(v fileObs) goldenFile {
	g := goldenFile{Kind: kindFile, Note: v.note, RemotePath: v.path, Exists: v.exists, Size: v.size, SHA256: v.sha256}
	g.ContentText, g.ContentB64 = textOrB64(v.content)
	return g
}

// requestToGolden 把请求编成金样结构，头的顺序和大小写原样保留。
func requestToGolden(r encodedHTTPReq) goldenRequest {
	g := goldenRequest{Method: r.method, Target: r.target, Version: r.version, Headers: headersToGolden(r.headers)}
	g.BodyText, g.BodyB64 = textOrB64(r.body)
	return g
}

// responseToGolden 把响应编成金样结构。
func responseToGolden(r encodedHTTPResp) goldenResponse {
	g := goldenResponse{Version: r.version, Status: r.status, Reason: r.reason, Headers: headersToGolden(r.headers), Chunked: r.chunked}
	g.BodyText, g.BodyB64 = textOrB64(r.body)
	return g
}

// headersToGolden 转换头列表；空列表也写成 [] 而不是 null。
func headersToGolden(h []Header) []goldenHeader {
	out := make([]goldenHeader, len(h))
	for i, x := range h {
		out[i] = goldenHeader{Name: x.Name, Value: x.Value}
	}
	return out
}

// textOrB64 把字节编成金样的 text 或 b64 字段：合法 UTF-8 用文本，否则用 Base64；空内容两个都留空。
func textOrB64(b []byte) (text, b64 string) {
	if utf8.Valid(b) {
		return string(b), ""
	}
	return "", base64.StdEncoding.EncodeToString(b)
}

// headersFromGolden 把金样里的头列表转回 Header 切片，空列表得到非 nil 的空切片。
func headersFromGolden(h []goldenHeader) []Header {
	out := make([]Header, len(h))
	for i, x := range h {
		out[i] = Header{Name: x.Name, Value: x.Value}
	}
	return out
}

// bodyFromGolden 从 text 与 b64 二选一还原字节；两者同时出现或 b64 不是合法 Base64 都是错误。
func bodyFromGolden(text, b64, field string) ([]byte, error) {
	switch {
	case text != "" && b64 != "":
		return nil, fmt.Errorf("%s_text 与 %s_b64 不能同时出现", field, field)
	case text != "":
		return []byte(text), nil
	case b64 == "":
		return nil, nil
	}
	b, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil, fmt.Errorf("%s_b64 不是合法的 Base64: %w", field, err)
	}
	return b, nil
}
