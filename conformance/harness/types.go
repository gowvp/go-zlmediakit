package harness

import "time"

// TB 抽象 testing.TB 的常用方法，供 PendingGo 等辅助函数复用。
type TB interface {
	Helper()
	Fatalf(string, ...any)
	Skip(...any)
}

// Header 表示 HTTP 头名值对，顺序由调用方保留用于金样。
type Header struct {
	Name  string
	Value string
}

// Request 是 Case.HTTP 发出的 HTTP/1.x 请求描述。
type Request struct {
	Method  string
	Target  string
	Version string
	Headers []Header
	Body    []byte
	Raw     []byte
	Timeout time.Duration
}

// Response 是原始 HTTP 客户端解析后的完整响应。
type Response struct {
	Version, Reason string
	Status          int
	Headers         []Header
	Body            []byte
	Chunked         bool
}
