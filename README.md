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

## 性能对比

### 最新合并发送窗口对照（10 路 RTMP 推流 / 1000 路混合播放）

原生 macOS ARM64（MacBook Pro M1 Pro，10 核、16 GiB），Go-ZLM `f0971c4` 发布模式构建（Go 1.28rc1），MediaMTX v1.22.1 原生发布二进制；引擎和压测客户端分别设置 `GOMAXPROCS=4`。同一 H.264/AAC（854×480、25 fps、约 875 kbit/s、2 秒 GOP）固定素材，10 个独立 RTMP 推流源，每源 50 个 RTMP、50 个 RTSP/TCP 观众。Go-ZLM 固定 `protocol.rtsp_demand=1`、`rtp.lowLatency=0`、`rtsp.lowLatency=0`，只调整 `general.mergeWriteMS`；MediaMTX 使用默认媒体队列行为。各档 2 次合格实测，表取每轮指标的中位数；全程使用同一默认 TCP socket 缓冲设置。

- 首批观众：所有源开始稳定推流后等待 4 秒，依次启动 1000 个观众。首帧从开始拨号至来源 SPS/PPS 匹配、完整 IDR 的最后一个 VCL 到达；按协议 500 个样本计算 P95。命中 GOP 缓存的 IDR 可能早于连接时间产生，该指标是首个完整 IDR 到达延迟，不是缓存画面的新鲜度或播放屏幕延迟。
- 已播放源新观众：千路稳态采样结束后，在每个源上分别新增 1 个 RTMP 和 1 个 RTSP 观众，按协议 10 个样本计算首帧 P95。
- 稳态延迟：1000 个观众全部收到音视频后预热 3 秒，采样 12 秒；在发送端记录单调时钟，接收端以 H.264 VCL 内容指纹匹配并记录完整帧收齐时刻（无画面渲染/转码时间），按协议约 15 万份完整帧样本计算 P95。每个合格样本中所有观众均收到采样范围内的全部可匹配帧。
- CPU 的 100% 等于占满一个逻辑核心；只计服务端进程采样期间的 CPU，RSS 取每秒进程驻留内存的中位数。单机回环短测，不代表实际跨网/播放器端到端延迟或生产容量。

**Go-ZLM 推荐配置与 MediaMTX 实测对照（10 推 / 1000 拉）：**

| 引擎 / 实测配置 | CPU | RSS MiB | 首帧 RTMP / RTSP P95 | 稳态 RTMP / RTSP P95 |
| --- | ---: | ---: | ---: | ---: |
| Go-ZLM · 100ms，RTSP 预生成（切片修复后） | **37.17%** | **67.83** | **2.1 / 2.1ms** | 93 / 121ms |
| MediaMTX v1.22.1 · 默认 | 117.45% | 144.56 | 1912.8 / 1914.2ms | **2.6 / 2.4ms** |

Go-ZLM 使用 `cae0a5a` 修复后的独立复验（1 轮，30 万份完整帧全部收齐）；MediaMTX 两轮取中位数。首帧快慢和稳态延迟是两个独立指标，不混算。

**合并发送窗口的影响（两轮中位数）：**

| 合并窗口 | CPU | RSS MiB | 稳态 RTMP P95 | 稳态 RTSP P95 |
| --- | ---: | ---: | ---: | ---: |
| 300ms | 34.74% | 71.04 | 262ms | 275ms |
| 150ms | 38.17% | 69.89 | 137ms | 161ms |
| **100ms** | **38.04%** | **68.77** | **92ms** | **121ms** |
| 80ms | 40.58% | 69.87 | 82ms | 119ms |
| 50ms | 45.00% | 70.40 | 63ms | 81ms |

**首帧 P95 对照（ms，每档两轮）：**

| 引擎 / 合并窗口 | 首批观众 RTMP / RTSP | 已播放源新观众 RTMP / RTSP |
| --- | ---: | ---: |
| Go-ZLM · 300ms | 2.0 / 939.8 | 8.5 / 11.8 |
| Go-ZLM · 150ms | 2.0 / 850.2 | 8.8 / 13.4 |
| Go-ZLM · 100ms | 2.1 / 900.0 | 7.7 / 11.8 |
| Go-ZLM · 80ms | 2.0 / 893.5 | 8.8 / 12.3 |
| Go-ZLM · 50ms | 2.2 / 855.2 | 16.4 / 20.6 |
| MediaMTX v1.22.1 · 默认 | 1912.8 / 1914.2 | 1036.8 / 1036.8 |

`general.mergeWriteMS` 控制媒体包合并后写出的窗口（毫秒）；数值越大，通常越能减少写入频次和 CPU 开销，但实时帧等待更久。**推荐混合直播选用 `general.mergeWriteMS=100`**：相较 300ms，CPU 34.74% → 38.04%（增加 3.30 个百分点），RSS 无明显增加；RTMP / RTSP 稳态 P95 分别降低约 64.7% / 56.0%。80ms 相较 100ms 对 RTSP 的收益很小（按 RTP 包时间戳及关键帧等边界触发刷出，并非精确的墙钟定时器）；若希望两种协议稳态 P95 都低于 100ms，可选 50ms，CPU 约 45%；Owl 监控场景采用 50ms。MediaMTX 在本机稳态延迟更低，但本次 CPU 更高且首帧等待下一关键帧。以上合并写推荐为显式测试参数，不改变 `general.mergeWriteMS` 的出厂默认值。

**首帧低延迟的额外预生成对照（不与按需模式的窗口扫描混算）：** 固定同一负载，保持两个低延迟开关均为 0，仅将 `protocol.rtsp_demand=0`，提前生成 RTSP 输出。

| 配置 | 轮数 | CPU | RSS (MiB) | 首批观众首帧 P95 (RTMP / RTSP, ms) | 已播放源新观众首帧 P95 (RTMP / RTSP, ms) | 稳态 P95 (RTMP / RTSP, ms) |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Go-ZLM · 100ms，RTSP 预生成 | 2 | 37.25% | 69.98 | 2.0 / 2.2 | 8.5 / 11.9 | 93.4 / 121.0 |
| Go-ZLM · 50ms，RTSP 预生成 | 2 | 43.50% | 70.90 | 2.3 / 2.4 | 14.9 / 23.1 | 62.9 / 81.2 |

需要更快的首位 RTSP 观众起播时，推荐同时保留 `protocol.rtsp_demand=0`（配置文件现有默认值）。预生成可能为无观众的源额外增加封装工作，本表仅反映全部源已有观众时的结果。

### WebRTC 性能对比（10 推 / 500 拉）

同一台 Mac（M1 Pro，10 核、16 GiB），引擎与观众进程分别 `GOMAXPROCS=4`。10 个独立 H.264、25fps、2 秒 GOP 实时源，每源 50 个真实 WHEP 观众；稳态采样 24 秒。Go-ZLM 实验显式 `general.mergeWriteMS=100`、`protocol.rtsp_demand=0`、`rtp.lowLatency=0`、`rtsp.lowLatency=0`，保留新默认 `rtc.maxRtpCacheSize=512` / `rtc.maxRtpCacheMS=5000`。MediaMTX v1.22.1 默认 NACK 配置（1024 包）。

| 输入 | 引擎 / 缓存 | CPU | RSS MiB | 首 IDR P95 | 稳态 FPS | 播放合格 | 晚加入解码 |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| RTMP | Go-ZLM · 512 | 137.52% | **1265.09** | **349ms** | 25.071 | 500/500 | 10/10 |
| RTMP | MediaMTX · 1024 | **128.35%** | 1968.17 | 1916ms | 25.061 | 500/500 | 10/10 |
| RTSP | Go-ZLM · 512 | 139.87% | **1101.34** | **313ms** | 25.046 | 500/500 | 10/10 |
| RTSP | MediaMTX · 1024 | **129.21%** | 1845.97 | 1977ms | 25.048 | 500/500 | 10/10 |

每行 1 次完整样本，全部逐路收帧通过，无丢包、乱序、迟到或畸形，10 个额外晚加入观众分别实际解码 50 帧。Go-ZLM RTMP 行是 512 默认值合入后的 `811d18f` 复测；Go-ZLM RTSP 行是同媒体实现先前显式配置 512 的样本，媒体实现相同。首 IDR 表示拨号到收到完整可解码 IDR，不是浏览器实际渲染延迟。稳态 FPS 是完整帧接收速率，本轮未测 WebRTC 端到端稳态 P95，不借用 RTMP/RTSP 的值。上述缓存策略不同，不宜把内存差异完全归因于引擎实现。

**共享 H.264/H.265 RTP 载荷优化（RTMP 输入，Go-ZLM 同配置 A/B）：**

同一 10 源 × 50 观众、512 包 / 5000ms 重传配置与 100ms 合并窗口，基准 `ec3459e` 与候选 `889484f` 顺序 A/B/B/A 各两轮。每轮 24 秒无诊断开销采样；取两轮中位数，全部 500/500 路合格、10/10 晚加入实际解码、无丢包/乱序/畸形。

| WebRTC | CPU | RSS MiB | 首 IDR P95 | 稳态 FPS |
| --- | ---: | ---: | ---: | ---: |
| 共享前 | 140.45% | 1247.61 | 331ms | 25.077 |
| 共享后 | **131.69%** | **1234.99** | **300.5ms** | 25.054 |

CPU 降低 6.23%，RSS 变化约 1.01%。另在独立的 12 秒 runtime 计数诊断中，累计分配字节由 1,144,188,648 降至 527,931,376（−53.86%），GC CPU 时间由 0.6769s 降至 0.2162s。累计分配量包含已回收对象，不等于 RSS；诊断不混入上方资源对照。共享仅复用相同规格的 H.264/H.265 普通 NAL RTP 载荷，参数集补发、会话头部、SRTP、NACK 重传均独立。实际丢包注入的 IDR/P 分片均被恢复，500 帧完整 FFmpeg 解码；H.264 多切片、Chrome 冷接入和网络恢复、H.265 GB/PS→WebRTC 等回归通过。

**WebRTC 丢包重传缓存的影响（RTMP 输入，历史同配置扫描）：**

`rtc.maxRtpCacheSize` 控制每条启用 NACK 的发送轨道最多保留多少 RTP 包，包的正常发送不等待缓存填满。默认 **512 包**，`rtc.maxRtpCacheMS=5000` 保持不变；两项共同限制可重传范围，非固定 5 秒。用户可按码率、网络时延及突发情况调整，`0` 关闭发送重传缓存。不影响接收端 `nackMaxSize` 或 `nackMaxCount`。

| 发送重传缓存 | CPU | RSS MiB | 轮数 |
| --- | ---: | ---: | ---: |
| 2048（旧默认） | 149.38% | 2560.51 | 1 |
| 1024 | 139.95% | 1813.36 | 2 |
| **512（新默认）** | **138.64%** | **1091.09** | 2 |
| 128 | 140.54% | 511.37 | 1 |
| 0（关闭） | 131.46% | 298.41 | 1 |

两轮数值取中位数，均为此前 500/500 路无损回环完整收帧样本；1024/512 的这两轮未做晚加入解码，完整解码结果见上方独立复验表。512 默认正式复验的 RSS 为 1265.09 MiB，与历史两轮资源扫描分列。单路独立丢包试验中，128 与 2048 包均恢复了人为丢弃的 IDR、P 帧 RTP 分片，关闭重传均无法恢复；未测真实公网。实际 Pion NACK 链的序号窗口模型表明，512 可保留最近 512 个连续包；8Mbps、1200B RTP 载荷均匀发包时约覆盖 0.61 秒，关键帧突发可能更短。高码率或弱网可调为 1024/2048。

### 既有多协议性能基线（300ms 合并发送）

此前各协议/并发组合的数据使用独立历史测试配置，未用本轮新数字覆写。

2026-12-25，同一台 Mac 原生 macOS ARM64 实测（不使用 Docker），目标引擎工作线程 / GOMAXPROCS 为 4。RTMP / RTSP 使用同一 H.264/AAC 媒体（约 875 kbit/s、25 fps、2 秒 GOP），RTSP 使用 TCP；GB28181 TCP 使用同一 H.264 完整 AU（25 fps），经 PS/RTP TCP 收流，不含 SIP 信令。各引擎以发布版配置运行，Go-ZLM / C++ ZLM 固定 `general.mergeWriteMS=300`、`rtp_proxy.gop_cache=1`（RTMP / RTSP 使用原生 GOP 缓存语义）；LAL RTMP 固定 `gop_num=1`，其 RTSP 等待关键帧；MediaMTX 和 go2rtc 使用默认缓存策略，缓存语义不完全等价。

- **10 推 / 1000 拉**：10 个独立推流源，每源 50 个 RTMP、50 个 RTSP 真实观众，合计 500 + 500；客户端 TCP 收发缓冲请求 2 MiB（实际约 2.01 MiB），服务端采用各自默认设置。
- **500 推 / 1000 拉**：500 个独立推流源，每源 2 个 RTMP 真实观众，采用默认 socket 缓冲。
- **首帧延迟**：所有源注册且每路输入符合门槛后，固定等待 4 秒，再启动首批 1000 个观众；逐观众从拨号到同时间戳完整 IDR 的最后一个 VCL 到达计时，核验真实来源 IDR 指纹及完整 slice（RTMP / RTSP 固定 1 slice、GB 固定 2 slice），最后按播放协议统计 P95。确认完整帧不会把下一帧到达时间计入延迟。所有首帧有效样本均在 1000 个观众收到完整 IDR 后继续观察 5 秒并校验每路完整媒体质量，另对代表性观众采集 50 帧供真实解码；有两次合格样本取 P95 中位，仅一次合格时保留该次 P95；毫秒四舍五入，不采用旧冷启动或晚加入抽样延迟。
- **CPU / RSS**：CPU 以单个逻辑核心为 100%，RSS 为目标引擎进程的驻留内存，不计测试客户端；连接就绪后一般预热 5 秒、采样 12 秒（GB 500 推预热 2 秒、采样 5 秒），另做 24 秒逐路连续完整 AU 质量验证及 40 个晚加入客户端真实媒体解码。表取两次合格资源样本的中位数。
- `-` 表示该场景没有合格样本（功能不支持或质量门槛未通过），不等同于零或永久丢包。每行最低 CPU、RSS 或延迟加粗；CPU 和 RSS 分别比较。

测试版本：Go-ZLM `171680c`（Go 1.27.1，最终媒体源码，实际发布配置），C++ ZLM `874c96f`（原生编译）、MediaMTX v1.22.1、LAL v0.37.4、go2rtc v1.11.0（均原生 ARM64 发布二进制）。

### 首帧 IDR 延迟 P95（ms，源就绪后首批观众）
| 测试场景 | Go-ZLM | C++ ZLM | MediaMTX | LAL | go2rtc |
| --- | ---: | ---: | ---: | ---: | ---: |
| 10 推 / 1000 拉，RTMP→RTMP拉流 | 9 | **5** | 1928 | 271 | 1926 |
| 10 推 / 1000 拉，RTMP→RTSP拉流 | **1187** | 1933 | 1918 | 1961 | 1922 |
| 10 推 / 1000 拉，RTSP→RTMP拉流 | **228** | 1204 | 1929 | - | 1922 |
| 10 推 / 1000 拉，RTSP→RTSP拉流 | 907 | **5** | 1919 | - | 1922 |
| 10 推 / 1000 拉，GB28181 TCP→RTMP拉流 | **1** | 840 | - | 961 | - |
| 10 推 / 1000 拉，GB28181 TCP→RTSP拉流 | **2** | 840 | - | 965 | - |
| 500 推 / 1000 拉，RTMP→RTMP拉流 | 17 | **14** | 1934 | 258 | 1939 |
| 500 推 / 1000 拉，RTSP→RTMP拉流 | **15** | 1885 | 1930 | - | - |
| 500 推 / 1000 拉，GB28181 TCP→RTMP拉流 | **1** | 1189 | - | - | - |

### 收流（10 推 / 1000 拉：500 RTMP + 500 RTSP）
| 输入（CPU / RSS MiB） | Go-ZLM | C++ ZLM | MediaMTX | LAL | go2rtc |
| --- | ---: | ---: | ---: | ---: | ---: |
| RTMP | 26.18% / 74.74 | **15.26%** / **49.70** | 93.53% / 169.24 | 96.74% / 200.87 | 58.81% / 206.11 |
| RTSP | 24.07% / 72.89 | **15.38%** / **52.83** | 97.04% / 168.85 | 100.31% / 215.98 | 58.70% / 551.31 |
| GB28181 TCP | 43.94% / 97.65 | **15.24%** / **50.05** | - | 124.68% / 173.07 | - |

### 推流（500 推 / 1000 拉：每源 2 RTMP）
| 输入（CPU / RSS MiB） | Go-ZLM | C++ ZLM | MediaMTX | LAL | go2rtc |
| --- | ---: | ---: | ---: | ---: | ---: |
| RTMP | 53.51% / 293.29 | **28.96%** / 288.95 | 91.90% / **263.22** | 73.12% / 795.78 | 70.62% / 306.02 |
| RTSP | 62.20% / 356.87 | **51.19%** / 779.22 | 88.80% / **305.39** | - | - |
| GB28181 TCP | 82.96% / **252.43** | **68.25%** / 350.82 | - | - | - |

**样本与异常说明**：稳态资源 23 组均取得两次合格样本，C++ ZLM 500 推 RTSP 初次出现 628 个间断事件，补测一次后使用两个合格样本。首帧测试有 21 组取得两次合格样本、1 组取得一次合格样本、1 组未取得合格样本。LAL 10 推 RTMP 一次仅 80 帧，补测取得两次合格样本；LAL 10 推 RTSP 未通过首帧后 5 秒连续媒体质量门槛，首帧列保留横杠，其另行通过的稳态资源结果照实列出。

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
