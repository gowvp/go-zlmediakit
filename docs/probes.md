# C++ 探针与金样

模块级测试需要「上游真实输出」作对照。探针是一段小程序，链接固定提交的上游库，把结果打印到标准输出，再存进 `testdata/golden/`。

## 前置条件

- 本机已安装 Docker（Desktop 或引擎均可）。
- 参考副本默认在仓库上一级的 `go-zlmediakit-ref`，可用 `ZLM_REF_DIR` 覆盖。
- 首次使用先构建镜像并编译上游（耗时较长，见下文）。

## 构建 builder

```bash
tools/builder/build.sh image      # 构建 go-zlm-builder:1
tools/builder/build.sh compile    # sync + cmake + ninja，产物在命名 volume
```

- **命名 volume** 带 CPU 后缀，例如 `go-zlm-builder-work-arm64`，避免 arm64/amd64 混用。
- **并行度** 默认 `ZLM_BUILD_JOBS=4`（8GB Docker 建议 4；OOM 时改为 2）。
- **锁**：`sync`/`compile` 对 volume 内 `.builder.lock` 加**独占**锁；`tools/probes/run.sh` 加**共享**锁。有人正在 `compile` 时，探针会等待，不会读到半成品。

### ENABLE_SERVER 默认关闭

`compile` 默认 `-DENABLE_SERVER=OFF`，只为缩短全量编译；门禁用例与绝大多数探针不依赖 `MediaServer` 可执行文件。

若以后探针需要 `#include` 或链接 `server/` 下符号，请：

```bash
ZLM_BUILD_SERVER=1 tools/builder/build.sh compile
```

`ZLM_BUILD_SERVER` 取值变化（相对 volume 内已记录的 `.configured-options`）会触发 cmake 重新配置，随后 ninja 做增量编译；请在卡片评论里说明原因后再长期打开。

### libsrtp 版本说明

Builder 镜像使用 Ubuntu `libsrtp2-dev` **2.5.0**。官方 ZLMediaKit `dockerfile` 从源码构建 **v2.3.0**。若 WebRTC 相关门禁用例或探针与官方行为不一致，应先用与官方同版本的源码 libsrtp 对照一次，结果记入 `docs/upstream-ctest-baseline.md`，**不得**悄悄放宽 Go 测试断言。

## 运行探针

示例探针 C++ 源放在 `tools/probes/example/native/probe.cpp`（单独子目录），与同目录下的 Go 测试分开，这样 `go test ./...` 在不启用 cgo 时仍能通过。

```bash
tools/probes/run.sh tools/probes/example/native/probe.cpp
tools/probes/run.sh path/to/probe.cpp -- arg1 arg2
```

`--` 之后的参数会原样传给探针程序（含空格、引号、`$` 等特殊字符）。

标准输出原样回到终端；编译错误也会原样显示。探针输出应是稳定 JSON 或纯文本，不要打印时间戳、随机数、指针值。

## 生成并提交金样

1. 确保 `tools/builder/build.sh compile` 已成功。
2. 连续运行探针 **3 次**，输出必须完全一致：

```bash
tools/probes/run.sh tools/probes/example/native/probe.cpp | tee /tmp/out1
tools/probes/run.sh tools/probes/example/native/probe.cpp | tee /tmp/out2
cmp /tmp/out1 /tmp/out2
```

3. 写入仓库：

```bash
tools/probes/run.sh tools/probes/example/native/probe.cpp > testdata/golden/probes/example.json
```

4. 提交顺序：先 `test:` 金样与测试，再 `feat:` Go 实现（其他模块适用）。

## Go 测试如何读金样

见 `tools/probes/example/example_test.go`：读取 `testdata/golden/probes/example.json`。金样被误删时测试必须**失败**并提示重新运行 `run.sh` 的命令，不能用 `Skip` 糊弄过去。

日常 `go test ./...` **不需要** Docker，只要金样已在仓库里。

### 没有 Docker 时

克隆仓库后直接 `go test ./...` 即可；只有**重新生成**金样才需要 Docker builder。

## 上游门禁用例

```bash
tools/builder/build.sh ctest
ZLM_WRITE_BASELINE=1 tools/builder/build.sh ctest   # 刷新 docs/upstream-ctest-baseline.md
```

## 常见问题

| 现象 | 处理 |
|------|------|
| `compile` 很慢 | 首次冷构建实测约 3 分钟（arm64、4 并行）；再次 `compile` 是增量，约 1 秒。机器更慢或内存更小时会明显变长。 |
| OOM / 编译器被杀 | `ZLM_BUILD_JOBS=2 tools/builder/build.sh compile` |
| `run.sh` 卡住 | 可能在等别人 `compile` 释放独占锁，稍候。 |
| 想清空缓存 | **不要轻易清**；多卡共用 volume。确有需要：`ZLM_CLEAN_YES=1 tools/builder/build.sh clean` |

## 相关路径

- 镜像与脚本：`tools/builder/`
- 探针源码：`tools/probes/`
- 金样：`testdata/golden/`
- ctest 基线：`docs/upstream-ctest-baseline.md`