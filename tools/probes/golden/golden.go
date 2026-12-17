package golden

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// repoRootFromPackageDir 从 tools/probes/golden 向上三级得到仓库根。
func repoRootFromPackageDir(pkgDir string) string {
	return filepath.Clean(filepath.Join(pkgDir, "..", "..", ".."))
}

// Root 返回仓库根目录绝对路径；每次用 Caller 定位本包源文件，调用方 cwd 无关。
func Root() string {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		panic("golden: 无法解析包内源文件路径")
	}
	return repoRootFromPackageDir(filepath.Dir(file))
}

// pathIn 在指定仓库根下返回 testdata/golden/probes/<name>.json 的绝对路径。
func pathIn(root, name string) string {
	return filepath.Join(root, "testdata", "golden", "probes", name+".json")
}

// Path 返回当前仓库中金样 JSON 的绝对路径。
func Path(name string) string {
	return pathIn(Root(), name)
}

// regenCommand 按金样名生成 tools/probes/record.sh 命令；首个下划线拆成模块与组。
func regenCommand(name string) string {
	if idx := strings.Index(name, "_"); idx >= 0 {
		mod := name[:idx]
		grp := name[idx+1:]
		return fmt.Sprintf("tools/probes/record.sh %s %s", mod, grp)
	}
	return fmt.Sprintf("tools/probes/record.sh %s", name)
}

// RegenCommand 返回重新生成指定金样的 shell 命令，便于错误信息里提示审查人复跑。
func RegenCommand(name string) string {
	return regenCommand(name)
}

// readIn 从 root 读取金样字节；不存在、为空或末尾缺换行均返回带路径与 RegenCommand 的错误。
func readIn(root, name string) ([]byte, error) {
	path := pathIn(root, name)
	cmd := regenCommand(name)
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("金样不存在: %s\n请运行: %s", path, cmd)
		}
		return nil, fmt.Errorf("读取金样失败: %s: %w", path, err)
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("金样为空: %s\n请运行: %s", path, cmd)
	}
	if data[len(data)-1] != '\n' {
		return nil, fmt.Errorf("金样末尾缺少换行: %s\n请运行: %s", path, cmd)
	}
	return data, nil
}

// Read 读取仓库内金样原始字节，校验非空且以换行结尾。
func Read(name string) ([]byte, error) {
	return readIn(Root(), name)
}

// loadIn 读取金样并用严格 JSON 解码到 v；未知字段与类型不符会报错，消息含金样路径。
func loadIn(root, name string, v any) error {
	data, err := readIn(root, name)
	if err != nil {
		return err
	}
	path := pathIn(root, name)
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("解析金样 JSON 失败: %s: %w", path, err)
	}
	var extra json.RawMessage
	err = dec.Decode(&extra)
	if errors.Is(err, io.EOF) {
		return nil
	}
	if err == nil {
		return fmt.Errorf("金样 JSON 含多余内容: %s（第一个 JSON 值之后还有数据）", path)
	}
	return fmt.Errorf("金样 JSON 含多余内容: %s: %w", path, err)
}

// Load 读取并严格解析金样 JSON 到 v，防止探针字段与 Go 结构体悄然漂移。
func Load(name string, v any) error {
	return loadIn(Root(), name, v)
}

// hexDigit 判断是否为金样允许的十六进制字符（仅小写 0-9a-f）。
func hexDigit(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f')
}

// Hex 解码金样 xxx_hex 字段：偶数长度、仅小写十六进制；空串返回空切片。
func Hex(s string) ([]byte, error) {
	if s == "" {
		return nil, nil
	}
	if len(s)%2 != 0 {
		return nil, fmt.Errorf("hex 长度必须为偶数，得到 %d", len(s))
	}
	for i := 0; i < len(s); i++ {
		if !hexDigit(s[i]) {
			return nil, fmt.Errorf("hex 含非法字符 %q（仅允许 0-9a-f）", s[i])
		}
	}
	out, err := hex.DecodeString(s)
	if err != nil {
		return nil, fmt.Errorf("hex 解码失败: %w", err)
	}
	return out, nil
}
