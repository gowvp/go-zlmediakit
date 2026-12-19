package httpclient

import (
	"bytes"
	"fmt"
	"io"
	"maps"
	"mime/multipart"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// defaultMultipartBoundary 沿用官方客户端默认分隔符。
const defaultMultipartBoundary = "0xKhTmLbOuNdArY"

// MultipartUpload 描述单文件和伴随的普通表单字段。
type MultipartUpload struct {
	Fields   map[string]string
	FileName string
	FilePath string
	Boundary string
}

// BuildMultipartBody 用标准库处理字段转义，按键排序以匹配官方表单字段的顺序。
func BuildMultipartBody(u MultipartUpload) ([]byte, string, error) {
	f, err := os.Open(u.FilePath)
	if err != nil {
		return nil, "", fmt.Errorf("open file failed：%s %w", u.FilePath, err)
	}
	defer f.Close() // 尽力清理：关闭本地文件
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	if err = w.SetBoundary(cmpOr(u.Boundary, defaultMultipartBoundary)); err != nil {
		return nil, "", err
	}
	name := cmpOr(u.FileName, "file")
	base := filepath.Base(u.FilePath)
	if strings.ContainsAny(name+base, "\r\n") {
		return nil, "", fmt.Errorf("上传文件名或字段名包含换行符")
	}
	for _, key := range slices.Sorted(maps.Keys(u.Fields)) {
		if strings.ContainsAny(key, "\r\n") {
			return nil, "", fmt.Errorf("表单字段名包含换行符")
		}
		if err = w.WriteField(key, u.Fields[key]); err != nil {
			return nil, "", err
		}
	}
	part, err := w.CreateFormFile(name, base)
	if err != nil {
		return nil, "", err
	}
	if _, err = io.Copy(part, f); err != nil {
		return nil, "", err
	}
	if err = w.Close(); err != nil {
		return nil, "", err
	}
	return bytes.TrimSuffix(body.Bytes(), []byte("\r\n")), w.FormDataContentType(), nil
}
