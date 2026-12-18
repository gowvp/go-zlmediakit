package tlsprobe

import (
	"crypto/tls"
	"crypto/x509/pkix"
	"encoding/asn1"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
)

// 步骤类型。
const (
	StepProbe  = "probe"  // 握手探测，记录结果
	StepHold   = "hold"   // 握手并保持连接，记录结果
	StepCheck  = "check"  // 检查之前保持的连接是否还活着
	StepCopy   = "copy"   // 把证书文件拷到场景目录（新增或覆盖）
	StepRemove = "remove" // 删掉场景目录里的文件
	StepReload = "reload" // 触发热加载（官方版是 SIGHUP）
)

// 场景模式。
const (
	ModeFile = "file" // -s 指向一个文件
	ModeDir  = "dir"  // -s 指向一个文件夹
)

// FileSpec 把 testdata/tls 里的一个文件放到场景目录的相对路径下。
type FileSpec struct {
	Src string // testdata/tls 下的文件名
	Dst string // 场景目录里的相对路径，可含子目录
}

// Step 是场景里的一个步骤。
type Step struct {
	Name  string // 步骤名，金样按它对照；copy/remove/reload 步骤不产生记录
	Kind  string
	Probe Probe    // probe、hold 用
	File  FileSpec // copy、remove 用（remove 只看 Dst）
	Hold  string   // check 用：要检查的 hold 步骤名
}

// Scenario 是一组按顺序执行的步骤，对应一份固定的证书目录或文件。
type Scenario struct {
	Name  string
	Mode  string
	Files []FileSpec
	Steps []Step
}

// Entry 是一个有记录的步骤的结果。
type Entry struct {
	Step string `json:"step"`
	Result
}

// Target 是被探测的服务：官方版容器，或者 Go 版的 TLS 监听。
type Target interface {
	// Start 用给定的证书路径（文件或文件夹）启动服务，返回握手地址。
	Start(certPath string) (addr string, err error)
	// Reload 触发热加载。
	Reload() error
	// Stop 停止服务。
	Stop() error
}

// Run 在 workDir 下准备场景文件，启动 target，依次执行步骤，返回有记录的步骤结果。
// testdataDir 是 testdata/tls 的路径。
func Run(t Target, sc Scenario, testdataDir, workDir string) (_ []Entry, err error) {
	for _, f := range sc.Files {
		if err := copyFile(testdataDir, workDir, f); err != nil {
			return nil, err
		}
	}
	certPath := workDir
	if sc.Mode == ModeFile {
		certPath = filepath.Join(workDir, sc.Files[0].Dst)
	}
	addr, err := t.Start(certPath)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, t.Stop()) }()
	return runSteps(t, sc, addr, testdataDir, workDir)
}

// runSteps 执行场景步骤；保持住的连接在场景结束时统一关闭。
func runSteps(t Target, sc Scenario, addr, testdataDir, workDir string) ([]Entry, error) {
	var out []Entry
	held := map[string]*tls.Conn{}
	defer func() {
		for _, c := range held {
			_ = c.Close() // 尽力清理：场景结束
		}
	}()
	for _, s := range sc.Steps {
		e, rec, err := runStep(t, s, addr, testdataDir, workDir, held)
		if err != nil {
			return out, fmt.Errorf("场景 %s 步骤 %s：%w", sc.Name, s.Name, err)
		}
		if rec {
			out = append(out, e)
		}
	}
	return out, nil
}

// runStep 执行一个步骤；返回的 bool 表示这个步骤是否产生记录。
func runStep(t Target, s Step, addr, testdataDir, workDir string, held map[string]*tls.Conn) (Entry, bool, error) {
	e := Entry{Step: s.Name}
	var err error
	switch s.Kind {
	case StepProbe:
		e.Result, err = Do(addr, s.Probe)
		return e, true, err
	case StepHold:
		var c *tls.Conn
		c, e.Result, err = Hold(addr, s.Probe)
		if c != nil {
			held[s.Name] = c
		}
		return e, true, err
	case StepCheck:
		c, ok := held[s.Hold]
		e.Result = Result{Alive: ok && Alive(c)}
		return e, true, nil
	case StepCopy:
		return e, false, copyFile(testdataDir, workDir, s.File)
	case StepRemove:
		return e, false, os.Remove(filepath.Join(workDir, s.File.Dst))
	case StepReload:
		return e, false, t.Reload()
	}
	return e, false, fmt.Errorf("未知步骤类型 %q", s.Kind)
}

// copyFile 把 testdata/tls 里的文件拷到场景目录；目标已存在时原地覆盖内容（保持同一个 inode，
// 这样容器里单文件挂载也能看到变化）。
func copyFile(testdataDir, workDir string, f FileSpec) error {
	data, err := os.ReadFile(filepath.Join(testdataDir, f.Src))
	if err != nil {
		return err
	}
	dst := filepath.Join(workDir, f.Dst)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o644)
}

// oidCommonName 是 X.509 subject 里 CN 属性的 OID。
var oidCommonName = asn1.ObjectIdentifier{2, 5, 4, 3}

// firstCN 取 subject 里第一个 CN，没有返回空串。
func firstCN(names []pkix.AttributeTypeAndValue) string {
	i := slices.IndexFunc(names, func(a pkix.AttributeTypeAndValue) bool { return a.Type.Equal(oidCommonName) })
	if i < 0 {
		return ""
	}
	s, _ := names[i].Value.(string)
	return s
}
