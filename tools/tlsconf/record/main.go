// 命令 record 用官方镜像录制 TLS 证书选择金样：对 tlsprobe 里的每个场景启动一个官方 MediaServer，
// 执行全部探针，连录 3 次，结果必须一致才写入 testdata/golden/tls/scenarios.json。
//
// 用法：go run ./tools/tlsconf/record
// 依赖：docker；镜像和平台与 conformance/harness 一致。
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/tools/tlsconf/tlsprobe"
)

const (
	// recordRuns 是每个场景连录的次数，结果必须一致。
	recordRuns = 3
	// readyTimeout 是等官方版 HTTPS 端口就绪的最长时间（qemu 模拟下启动较慢）。
	readyTimeout = 90 * time.Second
	// readyPoll 是检查就绪的间隔。
	readyPoll = 200 * time.Millisecond
	// quietPoll、quietPolls：日志连续 quietPolls 个 quietPoll 间隔都没有新增，就认为重载完成。
	quietPoll  = 500 * time.Millisecond
	quietPolls = 4
	// readyMarker 是官方版日志里 HTTPS 服务监听成功的标志。
	readyMarker = "SessionWithSSL<mediakit::HttpSession>] listening on [::]: 443"
	// goldenRel 是金样相对仓库根目录的路径。
	goldenRel = "testdata/golden/tls/scenarios.json"
)

// oracleTarget 是跑在官方镜像里的 TLS 服务。
type oracleTarget struct {
	name string
}

// docker 执行一条 docker 命令，返回标准输出；失败时错误里带标准错误。
func docker(args ...string) (string, error) {
	cmd := exec.CommandContext(context.Background(), "docker", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return stdout.String(), fmt.Errorf("docker %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

// Start 启动官方容器：文件夹整体挂到 /certs，单个文件挂到 /cert.file；返回映射到本机的 HTTPS 地址。
func (o *oracleTarget) Start(certPath string) (string, error) {
	mount, sslArg := "/certs", "/certs"
	if st, err := os.Stat(certPath); err != nil {
		return "", err
	} else if !st.IsDir() {
		mount, sslArg = "/cert.file", "/cert.file"
	}
	_, err := docker("run", "-d", "--rm", "--name", o.name,
		"--label", harness.DockerLabelKey+"="+harness.DockerLabelValue,
		"--label", harness.DockerLabelCreated+"="+strconv.FormatInt(time.Now().Unix(), 10),
		"--platform", harness.OraclePlatform(), "-p", "127.0.0.1::443",
		"-v", certPath+":"+mount+":ro", harness.OracleImage(),
		"./MediaServer", "-s", sslArg, "-c", "../conf/config.ini", "-l", "0")
	if err != nil {
		return "", err
	}
	if err := o.waitReady(); err != nil {
		return "", errors.Join(err, o.Stop())
	}
	out, err := docker("port", o.name, "443/tcp")
	if err != nil {
		return "", errors.Join(err, o.Stop())
	}
	// docker port 指定了容器端口时，每行形如 "127.0.0.1:51706"，取第一行。
	addr, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	if addr == "" {
		return "", errors.Join(fmt.Errorf("解析端口映射失败：%q", out), o.Stop())
	}
	return addr, nil
}

// waitReady 轮询容器日志，等到 HTTPS 服务监听成功。
func (o *oracleTarget) waitReady() error {
	deadline := time.Now().Add(readyTimeout)
	for time.Now().Before(deadline) {
		out, err := docker("logs", o.name)
		if err == nil && strings.Contains(out, readyMarker) {
			return nil
		}
		time.Sleep(readyPoll)
	}
	return fmt.Errorf("官方版 %s 内没有等到 HTTPS 监听", readyTimeout)
}

// Reload 给官方进程发 SIGHUP，触发重读配置和重新加载证书，然后等日志安静下来再返回。
// 官方版重载完成时没有固定的完成日志（目录里没有文件时一条日志也没有），所以只能用「日志静默一段时间」判断。
func (o *oracleTarget) Reload() error {
	if _, err := docker("kill", "--signal=HUP", o.name); err != nil {
		return err
	}
	prev, stable := -1, 0
	for range int(readyTimeout / quietPoll) {
		out, err := docker("logs", o.name)
		if err != nil {
			return err
		}
		if len(out) == prev {
			stable++
		} else {
			prev, stable = len(out), 0
		}
		if stable >= quietPolls {
			return nil
		}
		time.Sleep(quietPoll)
	}
	return errors.New("等待重载完成超时")
}

// Stop 删除容器。
func (o *oracleTarget) Stop() error {
	_, err := docker("rm", "-f", o.name)
	return err
}

// recordOnce 对全部场景录一遍。
func recordOnce(root string, seq *int) (map[string][]tlsprobe.Entry, error) {
	out := map[string][]tlsprobe.Entry{}
	for _, sc := range tlsprobe.Scenarios() {
		work, err := os.MkdirTemp(filepath.Join(root, "tmp"), "tlsrec-")
		if err != nil {
			return nil, err
		}
		*seq++
		t := &oracleTarget{name: fmt.Sprintf("zlm-tls-rec-%d-%d", os.Getpid(), *seq)}
		entries, err := tlsprobe.Run(t, sc, filepath.Join(root, "testdata", "tls"), work)
		_ = os.RemoveAll(work) // 尽力清理：场景用的临时目录，留着没有用处
		if err != nil {
			return nil, fmt.Errorf("场景 %s：%w", sc.Name, err)
		}
		out[sc.Name] = entries
		fmt.Fprintf(os.Stderr, "record: 场景 %s 完成（%d 条）\n", sc.Name, len(entries))
	}
	return out, nil
}

// main 连录 recordRuns 次，一致才写金样。
func main() {
	root, err := os.Getwd()
	if err != nil {
		fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "tmp"), 0o755); err != nil {
		fatal(err)
	}
	var first []byte
	seq := 0
	for i := 1; i <= recordRuns; i++ {
		res, err := recordOnce(root, &seq)
		if err != nil {
			fatal(err)
		}
		b, err := json.MarshalIndent(res, "", "  ")
		if err != nil {
			fatal(err)
		}
		if first == nil {
			first = b
		} else if !bytes.Equal(first, b) {
			fatal(fmt.Errorf("第 %d 次与第 1 次录制不一致", i))
		}
	}
	path := filepath.Join(root, goldenRel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		fatal(err)
	}
	if err := os.WriteFile(path, append(first, '\n'), 0o644); err != nil {
		fatal(err)
	}
	fmt.Fprintf(os.Stderr, "record: 已写入 %s\n", path)
}

// fatal 打印错误并以非零状态退出。
func fatal(err error) {
	fmt.Fprintln(os.Stderr, "record:", err)
	os.Exit(1)
}
