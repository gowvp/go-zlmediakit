# builder

在上游固定提交上编译 ZLMediaKit（含门禁用例）并为 C++ 探针提供链接环境。

## 快速开始

```bash
tools/builder/build.sh image
tools/builder/build.sh compile
tools/builder/build.sh ctest
```

## 子命令

| 子命令 | 说明 |
|--------|------|
| `image` | 构建 `go-zlm-builder:1-amd64`（Ubuntu 24.04，标签随平台） |
| `sync` | 把 `ZLM_REF_DIR` 组装进命名 volume |
| `compile` | sync + cmake/ninja（独占锁） |
| `ctest` | 跑 11 个门禁用例 |
| `clean` | 删除 volume（需 `ZLM_CLEAN_YES=1`） |
| `shell` | 调试 shell |

详见 [docs/probes.md](../../docs/probes.md)。

## 环境变量

- `ZLM_REF_DIR` — 参考副本根目录
- `ZLM_BUILDER_PLATFORM` — Docker 平台，默认 `linux/amd64`（官方版的平台，录金样必须用它）；设成 `linux/arm64` 只用于本机排查，录出来的金样不能提交
- `BUILDER_IMAGE` — 镜像名，默认 `go-zlm-builder:1-amd64`（标签随平台）
- `ZLM_BUILD_JOBS` — 并行度，默认 4
- `ZLM_BUILD_SERVER=1` — 打开 `ENABLE_SERVER`；与 volume 内 `.configured-options` 不一致时会重新 cmake 配置
- `ZLM_WRITE_BASELINE=1` — `ctest` 后更新 `docs/upstream-ctest-baseline.md`