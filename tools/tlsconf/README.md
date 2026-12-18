# tlsconf 工具

用来对照官方版和 Go 版的 TLS 证书加载与选证行为。

- `gen-certs.sh`：用官方镜像里的 openssl 生成 `testdata/tls/` 下的测试证书（单证书、CN 为空、私钥在前、p12、带口令 p12、通配符、缺私钥、私钥不匹配、乱码、截断）。需要 docker。
- `tlsprobe/`：探测库。`Probe` 发起一次 TLS 握手并记录协议版本、套件、证书 CN、链长度；`Scenarios()` 列出全部场景；`Run` 把场景放到某个 `Target`（官方版容器或 Go 版服务）上执行，得到逐步结果。
- `record/`：对官方版容器连录 3 次全部场景，三次一致才写 `testdata/golden/tls/scenarios.json`。

## 用法

```sh
# 重新生成证书（一般不需要，证书已提交）
tools/tlsconf/gen-certs.sh

# 重新录制金样（需要 docker 和官方镜像，从仓库根目录运行）
go run ./tools/tlsconf/record
```

Go 版的对照在 `internal/tlsconf/golden_test.go`：用同一批场景跑 Go 版服务，逐条和金样比较。
