# Go-ZLM：纯 Go 实现 · ZLMediaKit 接口一比一兼容 · 可作为库接入

## 项目简介

**Go-ZLM** 是纯 Go 实现的流媒体服务器 **MediaServer**，无需 C++ 运行库，可独立运行，也可作为 Go 库接入现有应用。已实现并验证的 HTTP API、Hook 回调、`config.ini`、命令行及流媒体协议，以 [ZLMediaKit](https://github.com/ZLMediaKit/ZLMediaKit) 的公开运行行为为基准，目标是接口和对外行为一比一兼容；具体范围与已知差异见 [CHANGELOG.md](CHANGELOG.md)。

## 正在使用的项目

- Owl（猫头鹰监控）：基于 GB28181 标准的开源视频监控平台，内置 Go-ZLM 作为流媒体服务。项目地址：<https://github.com/gowvp/owl>

## 支持平台

- Linux
- Windows
- macOS

## 快速开始

从 GitHub Releases 下载对应平台的 `MediaServer` 可执行文件；将仓库的 `conf/config.ini` 复制到部署目录，按实际环境调整监听端口、证书与 `api.secret`。

```bash
chmod +x ./MediaServer
./MediaServer -c ./config.ini
```

Windows 使用对应的 `.exe` 文件。若从源码构建，请在仓库根目录使用 `go build -o ./tmp/MediaServer ./cmd/MediaServer`（Windows 可使用 `./tmp/MediaServer.exe`），避免大小写不敏感文件系统上的同名包目录冲突。v0.1.0 GitHub Release 的 Linux ARM64 发布二进制经过裁剪调试符号及 UPX 压缩后为 **5.45 MiB**（不含配置和资源）；Linux AMD64 同样压缩，Windows AMD64 与 macOS ARM64 仅在链接时裁剪调试符号，不做 UPX 压缩。

## Go 进程内调用

在应用中导入 `github.com/gowvp/go-zlmediakit/mediaserver` 即可把媒体服务编进宿主二进制；无需运行 MediaServer 子进程。以下写法不修改宿主的日志、工作目录或信号处理，服务日志通过标准库 `slog` 输出。

```go
package main

import (
    "context"
    "log/slog"
    "os"
    "os/signal"
    "syscall"

    "github.com/gowvp/go-zlmediakit/mediaserver"
)

func main() {
    ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
    defer stop()
    srv, err := mediaserver.Start(ctx, mediaserver.Options{
        ConfigPath: "./configs/go-zlm.ini",
        AssetDir:   ".",
    })
    if err != nil {
        slog.Error("启动 Go-ZLM 失败", "err", err)
        return
    }
    defer func() {
        if err := srv.Close(); err != nil {
            slog.Error("关闭 Go-ZLM 失败", "err", err)
        }
    }()
    slog.Info("媒体服务已就绪", "api_addr", srv.APIAddr, "http_port", srv.MediaHTTPPort)
    // 宿主向 http:// + srv.APIAddr 发管理请求，使用 srv.Secret 鉴权；不要记录密钥。
    if err := srv.Wait(); err != nil {
        slog.Error("Go-ZLM 退出", "err", err)
    }
}
```

- `ConfigPath` 使用专属 INI 文件。首次可复制 `conf/config.ini`，并按部署要求配置媒体端口；不要和另一个 MediaServer 共用可写 INI。
- `AssetDir` 是相对媒体文件和资源的解析基准；可用 `SSLPath` 指定 TLS 证书。未显式配置证书时，不应在 INI 启用 TLS 端口。
- 管理 API 单独绑定 `127.0.0.1:0`，端口每次启动由操作系统分配，管理监听不读取 INI 的监听地址或端口。宿主只使用 `srv.APIAddr`，不应外部映射或持久化它。媒体监听（包括 HTTP 播放和 WebRTC 协商）仍读 INI。给宿主的 Hook 目标应单独配置，例如回环上的业务端口，不是管理 API 端口。
- `Start` 返回时必需监听已绑定。请用真实业务流验证所需协议。宿主取消 `ctx` 后仍可调用 `Close` 等待资源回收，也可以直接用 `Close` 停止。`Wait` 只等待服务退出，不主动停止。
- 完整可运行示例见 [examples/mediaserver](examples/mediaserver)：`go run ./examples/mediaserver -config /path/to/go-zlm.ini -assets /path/to/assets`。

## 通道流量统计（可选）

新增 `on_traffic_stats` Webhook，按流汇总媒体的上行（推流/代理拉流）和下行（观看）字节，不统计 SIP 信令。与已有的单会话结束回调 `on_flow_report` 独立，旧接口不变。

默认关闭。未配置有效回调地址时不会启动统计、不创建统计器和连接计数对象、不累计流量。只需配置：

```ini
[hook]
enable=1
on_traffic_stats=http://127.0.0.1:8080/index/hook/on_traffic_stats
traffic_interval=30
```

默认每 30 秒向该地址 POST 累计数据，有变化才上报。下面是真实测试中最后一个连接关闭时的请求：

```json
{
  "enabled": true,
  "mediaServerId": "If1iP3RkIjaFGmJg",
  "epoch": "77aa5538aafb44fd36aa609a7513d9f6",
  "freshEpoch": false,
  "sampledAt": 1798804075616,
  "hook_index": 3,
  "retentionSeconds": 86400,
  "data": [
    {
      "activeSessions": 0,
      "app": "live",
      "createdAt": 1798804072423,
      "generation": "1",
      "inboundBytes": 596,
      "outboundBytes": 4951,
      "stream": "traffic",
      "updatedAt": 1798804075603,
      "vhost": "__defaultVhost__"
    }
  ],
  "coverage": {
    "evictions": 0,
    "protocols": [
      "rtmp",
      "rtsp-unicast",
      "gb-rtp",
      "http-live",
      "webrtc",
      "hls",
      "rtsp-proxy-tcp",
      "rtsp-proxy-udp",
      "rtmp-proxy",
      "http-proxy"
    ],
    "unsupported": [
      "webrtc-proxy",
      "rtsp-proxy-multicast",
      "rtp-sender",
      "multicast",
      "webrtc-talk-room",
      "stream-remap"
    ]
  }
}
```

- `mediaServerId` 标识媒体服务，`vhost/app/stream` 标识流；`inboundBytes/outboundBytes` 是本代累计字节，`activeSessions` 是当前连接数。
- `epoch` 是统计周期，`generation` 是该周期内单调递增的流代号。新周期首次成功回调前 `freshEpoch:true`；已知新代的累计从零计入，后续按累计差计算，重复回调不重复计量。 `hook_index` 是发送序号，重试时变化，不能用它计费。
- `sampledAt/createdAt/updatedAt` 是毫秒时间戳（采样、创建、更新）。 `retentionSeconds` 是未确认闲置数据保留上限，`coverage.evictions` 是超限淘汰计数。
- 最后一个连接关闭后，最终累计数据待 HTTP 200 且返回 `{"code":0}` 后才清掉未变化的闲置流；回调失败有界保留并自动重试。相同流名在清理后重新连接时使用新代号。
- 新增 `POST /index/api/getTrafficStats`（已有 API 鉴权），只查询当前统计，不清零。覆盖 RTMP、RTSP 单播、GB RTP、HTTP/WS 直播、HLS、WebRTC 及部分拉流代理，不含组播、主动 RTP 发送、对讲房间和 WebRTC 代理；完整协议与字节口径见 [流量统计文档](docs/traffic-stats.md)。

## 性能对比

测试环境：MacBook Pro（M1 Pro，10 核，16 GiB），原生运行，每个服务按 4 个工作线程配置。视频 25fps、约 875 kbit/s。CPU 100% 表示占用一个核心，内存单位为 MiB。`-` 表示未测或没有合格结果。

对比版本：C++ ZLM、MediaMTX v1.22.1、LAL v0.37.4、go2rtc v1.11.0。

### 拉流（10 推 / 1000 拉：500 RTMP + 500 RTSP）

| 输入（CPU / 内存） | Go-ZLM | C++ ZLM | MediaMTX | LAL | go2rtc |
| --- | ---: | ---: | ---: | ---: | ---: |
| RTMP | 26.18% / 74.74 | **15.26% / 49.70** | 93.53% / 169.24 | 96.74% / 200.87 | 58.81% / 206.11 |
| RTSP | 24.07% / 72.89 | **15.38% / 52.83** | 97.04% / 168.85 | 100.31% / 215.98 | 58.70% / 551.31 |
| GB28181 TCP | 43.94% / 97.65 | **15.24% / 50.05** | - | 124.68% / 173.07 | - |

### 推流（500 推 / 1000 拉：每源 2 RTMP）

| 输入（CPU / 内存） | Go-ZLM | C++ ZLM | MediaMTX | LAL | go2rtc |
| --- | ---: | ---: | ---: | ---: | ---: |
| RTMP | 53.51% / 293.29 | **28.96%** / 288.95 | 91.90% / **263.22** | 73.12% / 795.78 | 70.62% / 306.02 |
| RTSP | 62.20% / 356.87 | **51.19%** / 779.22 | 88.80% / **305.39** | - | - |
| GB28181 TCP | 82.96% / **252.43** | **68.25%** / 350.82 | - | - | - |

以上两组 Go-ZLM、C++ ZLM 使用 300ms 合并发送。

### 合并发送窗口

| 窗口 | CPU | 内存 MiB | RTMP 稳态 P95 | RTSP 稳态 P95 |
| --- | ---: | ---: | ---: | ---: |
| 300ms | 34.74% | 71.04 | 262ms | 275ms |
| 150ms | 38.17% | 69.89 | 137ms | 161ms |
| **100ms** | **38.04%** | **68.77** | **92ms** | **121ms** |
| 80ms | 40.58% | 69.87 | 82ms | 119ms |
| 50ms | 45.00% | 70.40 | 63ms | 81ms |

`general.mergeWriteMS` 越小，延迟越低，CPU 通常越高。常规直播推荐 100ms，监控场景可用 50ms。

### WebRTC 播放（10 推 / 500 拉）

| 输入（指标） | Go-ZLM | C++ ZLM | MediaMTX | go2rtc |
| --- | ---: | ---: | ---: | ---: |
| RTMP（CPU / 内存） | 131.69% / 1234.99 | **37.05% / 204.45** | 128.35% / 1968.17 | 83.39% / 1698.95 |
| RTMP（首帧 P95） | 300.5ms | **227ms** | 1916ms | 1962ms |
| RTMP（晚加入解码） | 10/10 | 10/10 | 10/10 | 0/10 |
| RTSP（CPU / 内存） | 132.91% / 1259.11 | **38.86% / 161.45** | 129.21% / 1845.97 | 92.28% / 2416.80 |
| RTSP（首帧 P95） | **326ms** | 2165ms | 1977ms | 1972ms |
| RTSP（晚加入解码） | 10/10 | 10/10 | 10/10 | 10/10 |
| 稳态帧率 | 25fps | 25fps | 25fps | 25fps |
| 稳态完整收帧 | 500/500 | 500/500 | 500/500 | 500/500 |

## 开发方式

目标是对外效果一致，内部用 Go 的写法。测试先行：先在官方 C++ 版上录制金样（`testdata/golden/`），再读上游代码弄清行为，用 Go 的风格实现，并用同一套测试验证。

- 项目规则：[AGENTS.md](AGENTS.md)
- 架构决策：[docs/architecture.md](docs/architecture.md)
- 测试说明：[docs/testing.md](docs/testing.md) · [已通过 TEST-013（RTMP 元数据）](tests/integration/rtmp_setdataframe.py)
- 探针工具：[docs/probes.md](docs/probes.md)
- 媒体流比较工具：[docs/testing.md](docs/testing.md#媒体流比较mediadiff)
- 接口差分工具（逐个接口比较官方版与 Go 版的响应）：[docs/testing.md](docs/testing.md#api-diff接口差分)
- 里程碑：[docs/roadmap.md](docs/roadmap.md)
- 功能与上游源码对照：[docs/source-map.md](docs/source-map.md)

## 许可证

MITNC-1.0（MIT + NO CLAUDE License），详见 [LICENSE](LICENSE)。
