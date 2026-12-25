# Go-ZLM：纯 Go 实现 · ZLMediaKit 接口一比一兼容 · 可作为库接入

## 项目简介

**Go-ZLM** 是纯 Go 实现的流媒体服务器 **MediaServer**，无需 C++ 运行库，可独立运行，也可作为 Go 库接入现有应用。已实现并验证的 HTTP API、Hook 回调、`config.ini`、命令行及流媒体协议，以 [ZLMediaKit](https://github.com/ZLMediaKit/ZLMediaKit) 的公开运行行为为基准，目标是接口和对外行为一比一兼容；具体范围与已知差异见下方功能清单。

## 当前状态

已提供可独立运行的 Go 版 MediaServer，也支持在 Go 进程内嵌入调用。兼容范围及功能完成度以下方「功能清单」和已知差异为准（每项需有测试证据）。配置项总数以 `config.ini` **184** 键为准（含 `api.secret`）；`getServerConfig` 响应为 **183** 键（不含 `api.secret`），见 CFG-017、CFG-018。

进度统计（在仓库根目录执行）：

```bash
python3 -c "
import re
from collections import Counter
text = open('README.md', encoding='utf-8').read()
rows = re.findall(r'^- \[( |x)\] ([A-Z]+)-\d{3} .+', text, re.M)
done = sum(1 for s, _ in rows if s == 'x')
total = len(rows)
by = Counter(c for _, c in rows)
print(f'总体: {done}/{total}')
for cat in sorted(by):
    c_done = sum(1 for s, c in rows if c == cat and s == 'x')
    print(f'{cat}: {c_done}/{by[cat]}')
"
```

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
- 测试说明：[docs/testing.md](docs/testing.md)
- 探针工具：[docs/probes.md](docs/probes.md)
- 媒体流比较工具：[docs/testing.md](docs/testing.md#媒体流比较mediadiff)
- 接口差分工具（逐个接口比较官方版与 Go 版的响应）：[docs/testing.md](docs/testing.md#api-diff接口差分)
- 里程碑：[docs/roadmap.md](docs/roadmap.md)
- 功能与上游源码对照：[docs/source-map.md](docs/source-map.md)

## 测试素材

`testdata/media/ext-*` 中的八份基础素材是用固定官方镜像中的 ffmpeg 合成的测试图和 440 Hz 正弦波。重制时请指定 `--platform=linux/amd64`，使用 `conformance/harness/constants.go` 中的 `oracleImageAMD64`。进入镜像后在空目录运行下列命令，生成的八份素材均小于 200 KB。Ogg 的流序号由编码器随机生成，页校验值也随之变化，比较时只取音频帧。

```sh
set -e
for c in libaom-av1 libvpx libvpx-vp9; do
  ffmpeg -loglevel error -f lavfi -i testsrc2=s=96x64:r=25 -frames:v 1 -threads 1 -c:v "$c" -f ivf "ext-$c.ivf"
done
ffmpeg -loglevel error -f lavfi -i testsrc2=s=96x64:r=25 -frames:v 1 -threads 1 -c:v mjpeg -huffman default -pix_fmt yuvj420p -f mjpeg ext-jpeg.jpg
for c in libmp3lame mp2 libopus pcm_s16be; do
  case "$c" in
    libmp3lame) fmt='-write_xing 0 -id3v2_version 0 -f mp3';;
    mp2) fmt='-f mp2';;
    libopus) fmt='-f opus';;
    pcm_s16be) fmt='-f s16be';;
  esac
  ffmpeg -loglevel error -f lavfi -i sine=f=440:r=48000 -frames:a 4 -ac 2 -c:a "$c" -b:a 128k $fmt "ext-$c.audio"
done
```

另有一张双量化表图片 `ext-jpeg-restart.jpg`，由 `ext-jpeg.jpg` 生成。每四个 MCU 插入一个重启标记，包含 RST0 到 RST4。以下命令在素材目录执行，测试直接使用已入库的样片。

```sh
ffmpeg -v error -i ext-jpeg.jpg -frames:v 1 -f image2pipe -vcodec ppm - | cjpeg -quality 80 -sample 2x2 -restart 4B > ext-jpeg-restart.jpg
```

`ZLM_TARGET=oracle ZLM_RECORD=1 go test ./conformance -run '^TestRTPExtGolden$' -count=1` 关闭 RTSP 直通，用 TCP 交织推送首帧及异常包，抓取重封装后的 RTP。重录三次需核对全部 45 个 JSON 的摘要，含 AV1 内外层长度和跨包恢复、VP9 高层号、截断恢复及 JPEG 零宽高。去掉 `ZLM_RECORD` 对官方版复验，换成 `ZLM_TARGET=go` 则在 Go 编解码器上重放相同输入。Go 版 RTSP 进程的推拉由 ZLM-31 负责。`go test ./internal/rtp -run TestRTPExtConcurrent -count=1` 另用官方输出包校验还原的帧。网络解包会先过滤异常长度，用[AV1 原始帧探针](docs/probes.md#av1-原始帧打包)独立验证打包器。RTP/JPEG 不传输霍夫曼表，拆表、段前填充及零间隔重启标记用[官方编码器探针](docs/probes.md#jpeg-原图编码)单独校验。

## 功能清单

每一项对应可独立编写测试、独立验收的行为。带 **★** 为 owl 当前依赖，优先实现。

### CLI 命令行参数

- [x] CLI-001 -h / --help：打印命令行帮助（测试：`internal/cli/cli_test.go`、`conformance/cli_test.go`）
- [x] CLI-002 -d / --daemon：以 Daemon 方式启动（测试：`internal/app/process_test.go`）
- [x] CLI-003 -l / --level：日志等级 LTrace~LError(0~4)（测试：`internal/cli/cli_test.go`）
- [x] CLI-004 -m / --max_day：日志最多保存天数（测试：`internal/cli/cli_test.go`）
- [x] CLI-005 -c / --config：配置文件路径（测试：`internal/app/process_test.go`）
- [x] CLI-006 -s / --ssl：SSL 证书文件或目录（测试：`internal/app/process_test.go`）
- [x] CLI-007 -t / --threads：事件触发线程数（测试：`conformance/env_test.go`）
- [x] CLI-008 --affinity：是否启用 CPU 亲和性（测试：`internal/cli/cli_test.go`）
- [x] CLI-009 -v / --version：显示版本号（测试：`conformance/cli_test.go`）
- [x] CLI-010 --log-slice：日志切片最大个数（测试：`internal/cli/cli_test.go`）
- [x] CLI-011 --log-size：单个日志切片容量(MB)（测试：`internal/cli/cli_test.go`）
- [x] CLI-012 --log-dir：日志保存目录（测试：`internal/app/process_test.go`）

### CFG 配置项

- [x] CFG-001 [api] 章节：HTTP API 相关配置（测试：`internal/config/config_test.go`）
- [x] CFG-002 [cluster] 章节：集群溯源配置（测试：`conformance/cluster_test.go`）
- [x] CFG-003 [ffmpeg] 章节：FFmpeg 外部进程配置（测试：`internal/config/config_test.go`、`internal/ffmpeg/process_test.go`、`conformance/snap_config_test.go`）
- [ ] CFG-004 [general] 章节：全局通用配置
- [x] CFG-005 [hls] 章节：HLS 切片与缓存配置（测试：`internal/hls/env_test.go`、`conformance/hls_test.go`）
- [x] CFG-006 [hook] 章节：Webhook 回调地址（URL 项见 HOOK 分类）（测试：`internal/config/config_test.go`）
- [x] CFG-007 [http] 章节：HTTP 服务与访问控制（测试：`internal/config/config_test.go`）
- [x] CFG-008 [multicast] 章节：组播地址配置（测试：`conformance/cluster_test.go`）
- [ ] CFG-009 [protocol] 章节：协议开关与转协议默认项
- [x] CFG-010 [record] 章节：录制路径与 MP4 选项（测试：`internal/record/recorder_test.go`、`conformance/record_mp4_test.go`）
- [x] CFG-011 [rtc] 章节：WebRTC/ICE/DTLS 配置（测试：`internal/webrtc/config_test.go`）
- [x] CFG-012 [rtmp] 章节：RTMP 服务配置（测试：`conformance/rtmp_test.go`、`conformance/rtmp_runtime_test.go`、`internal/app/rtmp_process_test.go`）
- [x] CFG-013 [rtp] 章节：RTP 全局配置（测试：`internal/config/config_test.go`、`internal/config/ini_test.go`）
- [x] CFG-014 [rtp_proxy] 章节：GB28181/RTP 代理配置（测试：`internal/rtpserver/server_test.go`）
- [ ] CFG-015 [rtsp] 章节：RTSP 服务配置
- [x] CFG-016 [shell] 章节：Shell 调试服务配置（测试：`conformance/shell_test.go`、`internal/shell/server_test.go`、`internal/app/process_test.go`）
- [x] CFG-017 api.secret：默认值启动时替换为随机 32 位串并写回 config.ini（共 184 键）（测试：`internal/config/config_test.go`）
- [x] CFG-018 getServerConfig 响应：返回 183 个键，不包含 api.secret（测试：`conformance/apidiff_inproc_test.go`、`internal/webapi/webapi_test.go`）
- [x] CFG-019 setServerConfig：接受修改并持久化写入 config.ini（测试：`conformance/apidiff_inproc_test.go`、`internal/webapi/webapi_test.go`）
- [x] CFG-020 api.downloadRoot：禁止经 setServerConfig 放宽下载边界（测试：`internal/webapi/webapi_test.go`）
- [ ] CFG-021 cluster.origin_url：非空时禁用 on_stream_not_found 与 on_stream_none_reader
- [x] CFG-022 general.streamNoneReaderDelayMS：触发 on_stream_none_reader 的无人观看等待（测试：`conformance/muxer_test.go`）
- [x] CFG-023 general.maxStreamWaitMS：触发 on_stream_not_found 的等流时长（测试：`conformance/rtmp_test.go`）
- [ ] CFG-024 general.flowThreshold：on_flow_report 流量阈值(KB)
- [x] CFG-025 general.mediaServerId：Hook 与集群中的服务器标识（测试：`internal/config/config_test.go`）
- [ ] CFG-026 protocol.modify_stamp：时间戳修正策略
- [ ] CFG-027 protocol.enable_audio：默认是否开启音频转协议
- [x] CFG-028 protocol.auto_close：无人观看是否直接关流（仍通知 Hook，忽略关流回复）（测试：`conformance/muxer_test.go`）
- [x] CFG-029 record.fastStart：MP4 录制 moov 前置(fastStart) ★（测试：`internal/record/recorder_test.go`）
- [ ] CFG-030 record.filePath：MP4 录制路径模板
- [x] CFG-031 http.allow_ip_range：HTTP 接口与文件访问允许 IP 段（测试：`conformance/static_test.go`、`internal/httpx/ip_test.go`、`internal/webapi/webapi_test.go`）
- [x] CFG-033 http.notFound：启动后写入的自定义 404 页面内容（测试：`conformance/static_test.go`）
- [x] CFG-034 rtp_proxy.port：GB28181 RTP 收流端口（测试：`internal/rtpserver/server_test.go`、`conformance/rtp_server_test.go`）
- [x] CFG-035 rtp_proxy.gop_cache：RTP 收流 GOP 缓存（测试：`internal/rtpserver/env_test.go`、`internal/media/muxer_test.go`）
- [x] CFG-036 rtc.externIP：WebRTC 对外公告 IP（测试：`conformance/webrtc_play_test.go`）
- [x] CFG-037 rtc.icePort：ICE UDP 端口（测试：`conformance/webrtc_turn_test.go`）

### API HTTP 接口

- [x] API-001 HTTP 根路径与静态入口 (/index/)（测试：`conformance/apidiff_inproc_test.go`）
- [x] API-002 添加 FFmpeg 拉流源 (/index/api/addFFmpegSource)（测试：`conformance/ffmpeg_source_test.go`、`internal/webapi/ffmpeg_api_test.go`、`internal/ffmpeg/concurrent_test.go`）
- [x] API-003 为流添加帧探测 (/index/api/addProbe)（测试：`conformance/add_probe_test.go`、`internal/media/muxer_probe_test.go`、`conformance/apidiff_inproc_test.go`、`internal/webapi/media_api_test.go`）
- [x] API-004 添加拉流代理 (/index/api/addStreamProxy) ★（测试：`conformance/stream_proxy_test.go`、`conformance/stream_proxy_live_test.go`、`conformance/owl_media_test.go`）
- [x] API-005 添加推流代理 (/index/api/addStreamPusherProxy)（测试：`conformance/pusher_proxy_test.go`、`conformance/pusher_peer_test.go`）
- [x] API-006 添加 WebRTC 房间 Keeper (/index/api/addWebrtcRoomKeeper)（测试：`conformance/webrtc_room_test.go`）
- [x] API-007 WebRTC 房间广播消息 (/index/api/broadcastMessage)（测试：`conformance/webrtc_room_test.go`）
- [x] API-008 关闭单路流 (/index/api/close_stream)（测试：`conformance/media_management_test.go`、`conformance/apidiff_inproc_test.go`、`internal/webapi/media_api_test.go`）
- [x] API-009 批量关闭流 (/index/api/close_streams) ★（测试：`conformance/media_management_test.go`、`conformance/apidiff_inproc_test.go`、`internal/webapi/media_api_test.go`、`conformance/owl_media_test.go`）
- [x] API-010 关闭 RTP 收流服务 (/index/api/closeRtpServer) ★（测试：`internal/webapi/rtp_api_test.go`、`testdata/golden/apidiff/`、`conformance/owl_media_test.go`）
- [x] API-011 连接远端 RTP 服务 (/index/api/connectRtpServer)（测试：`internal/webapi/rtp_api_test.go`、`testdata/golden/apidiff/`）
- [x] API-012 删除 WebRTC 会话 (/index/api/delete_webrtc)（测试：`conformance/webrtc_disconnect_test.go`、`conformance/whip_test.go`）
- [x] API-013 删除录制目录 (/index/api/deleteRecordDirectory)（测试：`conformance/record_mp4_test.go`、`internal/webapi/record_delete_test.go`）
- [x] API-014 删除截图目录 (/index/api/deleteSnapDirectory)（测试：`conformance/snap_delete_test.go`、`internal/webapi/snap_api_test.go`）
- [x] API-015 删除 FFmpeg 拉流源 (/index/api/delFFmpegSource)（测试：`conformance/ffmpeg_source_test.go`、`internal/webapi/ffmpeg_api_test.go`、`internal/ffmpeg/concurrent_test.go`）
- [x] API-016 删除拉流代理 (/index/api/delStreamProxy)（测试：`conformance/stream_proxy_test.go`、`conformance/stream_proxy_live_test.go`）
- [x] API-017 删除推流代理 (/index/api/delStreamPusherProxy)（测试：`conformance/pusher_proxy_test.go`、`conformance/pusher_peer_test.go`）
- [x] API-018 删除 WebRTC 房间 Keeper (/index/api/delWebrtcRoomKeeper)（测试：`conformance/webrtc_room_test.go`）
- [x] API-019 下载服务器可执行文件 (/index/api/downloadBin)（测试：`conformance/apidiff_inproc_test.go`、`internal/webapi/webapi_test.go`）
- [x] API-020 下载文件 (/index/api/downloadFile)（测试：`conformance/apidiff_inproc_test.go`、`internal/webapi/webapi_test.go`）
- [x] API-021 获取全部会话 (/index/api/getAllSession)（测试：`conformance/media_management_test.go`、`conformance/apidiff_inproc_test.go`、`internal/webapi/media_api_test.go`）
- [x] API-022 获取 API 列表 (/index/api/getApiList)（测试：`conformance/apidiff_inproc_test.go`、`internal/webapi/webapi_test.go`）
- [x] API-023 获取媒体流详情 (/index/api/getMediaInfo)（测试：`conformance/media_tracks_test.go`、`conformance/media_management_test.go`、`conformance/apidiff_inproc_test.go`、`internal/webapi/media_api_test.go`、`conformance/media_loss_test.go`、`internal/webrtc/loss_test.go`、`internal/rtsp/loss_test.go`）
- [x] API-024 获取媒体流列表 (/index/api/getMediaList) ★（测试：`conformance/media_management_test.go`、`conformance/apidiff_inproc_test.go`、`internal/webapi/media_api_test.go`、`conformance/owl_media_test.go`、`conformance/rtp_traffic_test.go`）
- [x] API-025 获取播放器列表 (/index/api/getMediaPlayerList)（测试：`conformance/media_management_test.go`、`conformance/apidiff_inproc_test.go`、`internal/webapi/media_api_test.go`、`conformance/media_players_test.go`、`conformance/media_players_sessions_test.go`、`conformance/media_players_edge_test.go`、`internal/webrtc/viewer_test.go`、`internal/netx/session_test.go`）
- [x] API-026 获取 MP4 录制文件列表 (/index/api/getMP4RecordFile)（测试：`conformance/mp4_vod_test.go`）
- [x] API-027 获取拉流代理信息 (/index/api/getProxyInfo)（测试：`conformance/stream_proxy_test.go`、`conformance/stream_proxy_live_test.go`）
- [x] API-028 获取推流代理信息 (/index/api/getProxyPusherInfo)（测试：`conformance/pusher_proxy_test.go`、`conformance/pusher_peer_test.go`）
- [x] API-029 获取 RTP 流信息 (/index/api/getRtpInfo)（测试：`internal/webapi/rtp_api_test.go`、`testdata/golden/apidiff/`）
- [x] API-030 获取服务器配置 (/index/api/getServerConfig) ★（测试：`conformance/apidiff_inproc_test.go`、`internal/webapi/webapi_test.go`、`conformance/owl_setup_test.go`）
- [x] API-031 获取实时截图 (/index/api/getSnap) ★（测试：`conformance/snap_test.go`、`internal/webapi/snap_api_test.go`、`conformance/snap_source_test.go`、`conformance/owl_media_test.go`）
- [x] API-032 获取统计信息 (/index/api/getStatistic)（测试：`conformance/apidiff_inproc_test.go`、`internal/webapi/webapi_test.go`、`conformance/statistic_test.go`）
- [x] API-033 获取线程负载 (/index/api/getThreadsLoad)（测试：`conformance/apidiff_inproc_test.go`、`internal/webapi/webapi_test.go`）
- [x] API-034 获取 WebRTC 代理播放器信息 (/index/api/getWebrtcProxyPlayerInfo)（测试：`conformance/webrtc_proxy_info_test.go`、`conformance/webrtc_advanced_test.go`、`conformance/webrtc_p2p_test.go`、`conformance/webrtc_proxy_pending_test.go`）
- [x] API-035 获取工作线程负载 (/index/api/getWorkThreadsLoad)（测试：`conformance/apidiff_inproc_test.go`、`internal/webapi/webapi_test.go`）
- [x] API-036 查询流是否在线 (/index/api/isMediaOnline)（测试：`conformance/media_management_test.go`、`conformance/apidiff_inproc_test.go`、`internal/webapi/media_api_test.go`）
- [x] API-037 查询是否正在录制 (/index/api/isRecording)（测试：`conformance/record_api_test.go`、`conformance/record_rtmp_test.go`、`conformance/record_live_test.go`）
- [x] API-038 踢掉单个会话 (/index/api/kick_session)（测试：`conformance/media_management_test.go`、`conformance/apidiff_inproc_test.go`、`internal/webapi/media_api_test.go`）
- [x] API-039 批量踢会话 (/index/api/kick_sessions)（测试：`conformance/media_management_test.go`、`conformance/apidiff_inproc_test.go`、`internal/webapi/media_api_test.go`）
- [x] API-040 列出 FFmpeg 拉流源 (/index/api/listFFmpegSource)（测试：`conformance/ffmpeg_source_test.go`、`internal/webapi/ffmpeg_api_test.go`、`internal/ffmpeg/concurrent_test.go`）
- [x] API-041 列出 RTP 发送端 (/index/api/listRtpSender)（测试：`conformance/rtp_sender_test.go`、`conformance/apidiff_test.go`）
- [x] API-042 列出 RTP 收流服务 (/index/api/listRtpServer)（测试：`internal/webapi/rtp_api_test.go`、`testdata/golden/apidiff/`）
- [x] API-043 列出拉流代理 (/index/api/listStreamProxy)（测试：`conformance/stream_proxy_test.go`、`conformance/stream_proxy_live_test.go`）
- [x] API-044 列出推流代理 (/index/api/listStreamPusherProxy)（测试：`conformance/pusher_proxy_test.go`、`conformance/pusher_peer_test.go`）
- [x] API-045 列出 WebRTC 房间 Keeper (/index/api/listWebrtcRoomKeepers)（测试：`conformance/webrtc_room_test.go`）
- [x] API-046 列出 WebRTC 房间 (/index/api/listWebrtcRooms)（测试：`conformance/webrtc_room_test.go`）
- [x] API-047 加载普通 MP4、带初始化段的分片 MP4、目录或分号列表连续点播 (/index/api/loadMP4File)（测试：`conformance/mp4_vod_test.go`、`conformance/mp4_sequence_test.go`）
- [x] API-048 API 登录：摘要认证与 Cookie (/index/api/login)（测试：`conformance/apidiff_inproc_test.go`、`internal/webapi/webapi_test.go`）
- [x] API-049 API 登出：清除 Cookie (/index/api/logout)（测试：`conformance/apidiff_inproc_test.go`、`internal/webapi/webapi_test.go`）
- [x] API-050 开启 RTP 收流服务 (/index/api/openRtpServer) ★（测试：`internal/webapi/rtp_api_test.go`、`testdata/golden/apidiff/`、`conformance/owl_media_test.go`）
- [x] API-051 开启 RTP 复用收流服务 (/index/api/openRtpServerMultiplex)（测试：`internal/webapi/rtp_api_test.go`、`testdata/golden/apidiff/`）
- [x] API-052 暂停 RTP 超时检查 (/index/api/pauseRtpCheck)（测试：`internal/webapi/rtp_api_test.go`、`testdata/golden/apidiff/`）
- [x] API-053 暂停或恢复拉流代理播放 (/index/api/pauseStream)（测试：`conformance/proxy_remote_test.go`、`conformance/stream_proxy_test.go`）
- [x] API-054 重启服务 (/index/api/restartServer) ★（测试：`internal/app/process_test.go`、`conformance/owl_setup_test.go`）
- [x] API-055 恢复 RTP 超时检查 (/index/api/resumeRtpCheck)（测试：`internal/webapi/rtp_api_test.go`、`testdata/golden/apidiff/`）
- [x] API-056 录制回放跳转时间 (/index/api/seekRecordStamp)（测试：`conformance/mp4_vod_test.go`、`internal/vod/player_test.go`）
- [x] API-057 拉流代理跳转到指定位置 (/index/api/seekStream)（测试：`conformance/proxy_remote_test.go`、`conformance/stream_proxy_test.go`）
- [x] API-058 设置录制回放倍速 (/index/api/setRecordSpeed)（测试：`conformance/mp4_vod_test.go`、`internal/vod/player_test.go`）
- [x] API-059 设置服务器配置 (/index/api/setServerConfig) ★（测试：`conformance/apidiff_inproc_test.go`、`internal/webapi/webapi_test.go`、`conformance/owl_setup_test.go`）
- [x] API-060 设置拉流代理播放倍速 (/index/api/setStreamSpeed)（测试：`conformance/proxy_remote_test.go`、`conformance/stream_proxy_test.go`）
- [x] API-061 开始录制 (/index/api/startRecord) ★（测试：`conformance/record_api_test.go`、`conformance/record_rtmp_test.go`、`conformance/record_live_test.go`、`conformance/owl_media_test.go`）
- [x] API-062 开始录制任务 (/index/api/startRecordTask)（测试：`conformance/record_api_test.go`、`conformance/record_rtmp_test.go`、`conformance/record_task_test.go`、`internal/record/task_test.go`）
- [x] API-063 开始主动发送 RTP (/index/api/startSendRtp)（支持 from_mp4 按需加载本地录像）（测试：`conformance/rtp_sender_vod_test.go`、`conformance/rtp_sender_media_test.go`、`conformance/apidiff_test.go`、`conformance/rtp_sender_rtcp_test.go`、`conformance/rtp_sender_limit_test.go`）
- [x] API-064 开始被动发送 RTP (/index/api/startSendRtpPassive)（支持 from_mp4 按需加载本地录像）（测试：`conformance/rtp_sender_vod_test.go`、`conformance/rtp_sender_media_test.go`、`conformance/apidiff_test.go`、`conformance/rtp_sender_rtcp_test.go`）
- [x] API-065 开始语音对讲 RTP 发送 (/index/api/startSendRtpTalk)（支持 from_mp4 按需加载本地录像）（测试：`conformance/rtp_sender_vod_test.go`、`conformance/rtp_sender_media_test.go`、`conformance/apidiff_test.go`、`conformance/rtp_sender_talk_close_test.go`）
- [x] API-066 停止录制 (/index/api/stopRecord) ★（测试：`conformance/record_api_test.go`、`conformance/record_rtmp_test.go`、`conformance/record_live_test.go`、`conformance/owl_media_test.go`）
- [x] API-067 停止发送 RTP (/index/api/stopSendRtp)（测试：`conformance/rtp_sender_test.go`、`conformance/apidiff_test.go`）
- [x] API-068 更新 RTP 服务 SSRC (/index/api/updateRtpServerSSRC)（测试：`internal/webapi/rtp_api_test.go`、`testdata/golden/apidiff/`）
- [x] API-069 获取版本信息 (/index/api/version)（测试：`conformance/apidiff_inproc_test.go`）
- [x] API-070 WebRTC offer/answer 信令及双向对讲 (/index/api/webrtc) ★，支持单次请求指定 ICE 候选、TCP 偏好和 REMB 码率（测试：`conformance/webrtc_args_test.go`、`conformance/webrtc_test.go`、`conformance/webrtc_talk_test.go`、`conformance/owl_setup_test.go`）
- [x] API-071 WHEP 播放 (/index/api/whep)（测试：`conformance/whip_test.go`）
- [x] API-072 WHIP 推流 (/index/api/whip)（测试：`conformance/whip_test.go`）

### HOOK 回调

原型联验见 `conformance/owl_hook_test.go` 的 `TestOwl_9WebHooks`。业务 Setup 配置八个回调，测试另行启用 `on_rtp_server_timeout`。用例通过隔离进程和模拟接收端核对推播鉴权、先播后推、录像成片、保活和无人关流。

- [x] HOOK-001 on_flow_report：流量统计上报，WebRTC 保留 ICE 对端并在达标断开时上报，对讲须有下行订阅，固定官方版实测漏报（测试：`conformance/flow_report_test.go`、`conformance/flow_rtc_test.go`、`conformance/webrtc_talk_test.go`、`internal/httplive/flow_test.go`）
- [x] HOOK-002 on_http_access：HTTP 文件访问鉴权（测试：`conformance/static_test.go`、`internal/httpfile/httpfile_test.go`）
- [x] HOOK-003 on_play：播放鉴权与业务 ★（测试：`conformance/rtmp_test.go`）
- [x] HOOK-004 on_publish：推流鉴权与业务 ★（测试：`conformance/rtmp_test.go`）
- [x] HOOK-005 on_record_mp4：MP4 录制完成 ★（测试：`conformance/record_mp4_test.go`、`conformance/record_rtmp_test.go`）
- [x] HOOK-006 on_record_ts：HLS 切片完成（测试：`internal/hook/record_test.go`、`conformance/hls_test.go`）
- [x] HOOK-007 on_rtp_server_timeout：RTP 收流超时 ★（测试：`internal/hook/media_test.go`、`conformance/rtp_server_test.go`）
- [x] HOOK-008 on_rtsp_auth：RTSP 专属鉴权（测试：`internal/hook/media_test.go`、`conformance/rtsp_auth_test.go`、`conformance/rtsp_auth_replay_test.go`）
- [x] HOOK-009 on_rtsp_realm：RTSP Realm（测试：`internal/hook/media_test.go`、`conformance/rtsp_auth_test.go`、`conformance/rtsp_auth_replay_test.go`）
- [x] HOOK-010 on_send_rtp_stopped：RTP 发送停止（测试：`conformance/rtp_sender_test.go`、`internal/hook/send_rtp_test.go`、`conformance/rtp_sender_rtcp_test.go`、`conformance/rtp_sender_talk_close_test.go`）
- [x] HOOK-011 on_server_exited：进程退出（测试：`internal/hook/hook_test.go`）
- [x] HOOK-012 on_server_keepalive：进程保活 ★（测试：`internal/hook/hook_test.go`、`conformance/statistic_test.go`）
- [x] HOOK-013 on_server_started：进程启动 ★（测试：`internal/hook/hook_test.go`、`internal/hook/golden_test.go`）
- [x] HOOK-014 on_shell_login：Shell 登录鉴权（测试：`conformance/shell_hook_test.go`、`internal/hook/shell_test.go`）
- [x] HOOK-015 on_stream_changed：流注册/注销 ★（测试：`conformance/rtmp_muxer_test.go`、`conformance/rtp_traffic_test.go`、`conformance/stream_changed_whip_test.go`）
- [x] HOOK-016 on_stream_none_reader：流无人观看 ★（测试：`conformance/muxer_test.go`）
- [x] HOOK-017 on_stream_not_found：播放流不存在 ★（测试：`conformance/rtmp_test.go`）
- [x] HOOK-018 hook.enable：Webhook 总开关（测试：`internal/hook/hook_test.go`）
- [x] HOOK-019 hook.timeoutSec：Webhook HTTP 超时(秒)（测试：`internal/hook/hook_test.go`）
- [x] HOOK-020 hook.alive_interval：on_server_keepalive 触发间隔（测试：`internal/hook/hook_test.go`）
- [x] HOOK-021 hook.stream_changed_schemas：on_stream_changed 协议过滤（测试：`conformance/rtmp_muxer_test.go`）
- [x] HOOK-022 hook.retry：Webhook 失败重试次数（测试：`internal/hook/hook_test.go`）
- [x] HOOK-023 hook.retry_delay：Webhook 重试间隔(秒)（测试：`internal/hook/hook_test.go`）

### PROTO 协议与服务

- [x] PROTO-001 RTSP 服务器 TCP 传输拉流/推流（测试：`conformance/rtsp_live_test.go`、`conformance/rtsp_timeout_test.go`、`conformance/rtsp_rtcp_test.go`、`internal/rtspserver/timeout_test.go`）
- [x] PROTO-002 RTSP 服务器 UDP 传输拉流/推流 ★（测试：`conformance/rtsp_live_test.go`、`conformance/rtsp_rtcp_test.go`、`internal/rtspserver/timeout_test.go`）
- [ ] PROTO-003 RTSP 服务器 RTP 组播
- [x] PROTO-004 RTSP 服务器 RTP over HTTP（测试：`conformance/rtsp_tunnel_test.go`、`internal/rtspserver/tunnel_test.go`）
- [x] PROTO-005 RTSP 服务器端推流（RTP over UDP/TCP），RTSP/RTSPS 直推 H.264 + AAC 转 RTMP、HTTP-FLV、HLS，支持 MP4 录制和断线续推（测试：`conformance/rtsp_live_test.go`、`conformance/rtsp_publish_test.go`、`internal/rtspserver/publish_test.go`）
- [ ] PROTO-006 RTSP 播放客户端，已验证 TCP 双轨 H.264/AAC、Basic、Digest 和取消，UDP 回退与组播待验证
- [ ] PROTO-007 RTSP 推流客户端，已验证 TCP 双轨 H.264/AAC、Basic、Digest 和断开，UDP 推流待实现
- [x] PROTO-008 RTSP Digest 鉴权（测试：`internal/rtsp/auth_test.go`、`conformance/rtsp_auth_test.go`、`conformance/rtsp_auth_replay_test.go`）
- [x] PROTO-009 RTSP Basic 鉴权（测试：`internal/rtsp/auth_test.go`、`conformance/rtsp_auth_test.go`、`conformance/rtsp_auth_replay_test.go`）
- [ ] PROTO-010 RTSP 异步可配置鉴权
- [x] PROTO-011 RTSP/RTSPS 直播输出 ★，支持 general.mergeWriteMS 合并发送和 rtsp.lowLatency（测试：`conformance/rtsp_live_test.go`、`conformance/rtsp_merge_write_test.go`、`conformance/rtsp_merge_udp_test.go`、`conformance/rtsp_merge_sources_test.go`、`conformance/rtsp_merge_rtcp_test.go`、`conformance/rtsp_merge_stall_test.go`、`conformance/rtsp_merge_replay_test.go`、`conformance/rtsp_merge_clients_test.go`、`internal/rtspserver/packet_cache_test.go`、`internal/rtspserver/bridge_test.go`、`internal/rtspserver/socket_flags_test.go`）
- [ ] PROTO-012 RTSP 拉流代理与静音音频
- [x] PROTO-013 RTMP 播放服务器，支持 general.mergeWriteMS 合并发送，GOP 缓存按批次计数，已有连接保留开播时的套接字设置（测试：`internal/rtmp/socket_flags_test.go`、`conformance/rtmp_test.go`、`internal/app/rtmp_process_test.go`、`conformance/rtmp_merge_write_test.go`、`conformance/rtmp_long_gop_test.go`、`internal/rtmpmedia/packet_cache_test.go`）
- [x] PROTO-014 RTMP 发布服务器（测试：`conformance/rtmp_test.go`、`conformance/rtmp_runtime_test.go`、`internal/app/rtmp_process_test.go`）
- [x] PROTO-015 RTMP 播放器客户端（测试：`conformance/rtmp_client_test.go`）
- [x] PROTO-016 RTMP 推流客户端（测试：`conformance/rtmp_client_test.go`）
- [x] PROTO-017 RTMP/RTMPS 直播输出 ★（测试：`conformance/rtmp_edge_test.go`、`conformance/rtmp_test.go`、`internal/app/rtmp_process_test.go`、`internal/app/rtmp_identity_test.go`）
- [x] PROTO-018 HTTP-FLV 直播服务 ★（测试：`conformance/flv_test.go`）
- [x] PROTO-019 HTTPS-FLV 直播服务（测试：`conformance/flv_test.go`）
- [x] PROTO-020 HTTP-FLV 播放器（测试：`conformance/flv_test.go`、`internal/flv/player_http_test.go`）
- [x] PROTO-021 WebSocket-FLV 直播 ★（测试：`conformance/flv_test.go`）
- [x] PROTO-022 WSS-FLV 直播（测试：`conformance/flv_test.go`）
- [x] PROTO-023 enhanced RTMP H265 推流与播放 ★（测试：`internal/rtmpmedia/replay_test.go`）
- [x] PROTO-024 enhanced RTMP AV1（测试：`conformance/rtmp_codecs_test.go`）
- [x] PROTO-025 enhanced RTMP VP8/VP9（测试：`conformance/rtmp_codecs_test.go`）
- [x] PROTO-026 enhanced RTMP OPUS（测试：`internal/rtmpmedia/replay_test.go`）
- [x] PROTO-027 HLS MPEG-TS 切片生成（测试：`internal/hls/tsmux_test.go`、`internal/hls/maker_test.go`、`conformance/hls_test.go`）
- [x] PROTO-028 HLS fMP4 切片生成 ★，支持 `hls.fmp4SegExt` 和同源 DASH 清单 `dash.mpd`（测试：`conformance/live_containers_test.go`、`conformance/dash_test.go`、`internal/hls/dash_test.go`、`internal/httpfile/dash_test.go`）
- [x] PROTO-029 HLS Cookie 长连接与统计（测试：`internal/httpfile/hls_test.go`、`internal/hls/player_test.go`、`internal/httpcookie/cookie_test.go`、`conformance/hls_test.go`）
- [x] PROTO-030 HLS 播放器拉流转协议（测试：`conformance/protocol_convert_test.go`、`internal/hlsplayer/coverage_live_test.go`）
- [x] PROTO-031 HLS programDateTime 标签（测试：`internal/hls/maker_test.go`、`conformance/hls_test.go`）
- [x] PROTO-032 HTTP-TS 直播（测试：`conformance/live_containers_test.go`）
- [x] PROTO-033 HTTPS-TS 直播（测试：`conformance/live_containers_test.go`）
- [x] PROTO-034 WebSocket-TS 直播（测试：`conformance/live_containers_test.go`）
- [x] PROTO-035 WSS-TS 直播（测试：`conformance/live_containers_test.go`）
- [x] PROTO-036 HTTP-fMP4 直播（测试：`conformance/live_containers_test.go`）
- [x] PROTO-037 HTTPS-fMP4 直播（测试：`conformance/live_containers_test.go`）
- [x] PROTO-038 WebSocket-fMP4 直播（测试：`conformance/live_containers_test.go`）
- [x] PROTO-039 WSS-fMP4 直播（测试：`conformance/live_containers_test.go`）
- [x] PROTO-040 HTTP 目录索引（测试：`conformance/static_test.go`、`internal/httpfile/httpfile_test.go`）
- [x] PROTO-041 HTTP 文件下载与 Range 请求（测试：`conformance/static_test.go`、`internal/httpfile/httpfile_test.go`）
- [x] PROTO-042 HTTP 表单提交（测试：`internal/httpx/form_test.go`、`conformance/http_args_test.go`）
- [x] PROTO-043 HTTP Cookie 服务端（测试：`internal/httpcookie/cookie_test.go`、`conformance/static_test.go`）
- [x] PROTO-044 HTTP 跨域访问（测试：`conformance/static_test.go`、`internal/httpx/server_test.go`）
- [x] PROTO-045 HTTP 文件访问鉴权（测试：`conformance/static_test.go`、`internal/httpfile/httpfile_test.go`）
- [x] PROTO-046 WebSocket 服务器（测试：`internal/wsx/handshake_test.go`、`internal/wsx/frame_test.go`、`internal/wsx/conn_test.go`、`conformance/ws_test.go`）
- [x] PROTO-047 WebSocket 客户端（测试：`internal/wsclient/client_test.go`、`conformance/protocol_convert_test.go`）
- [x] PROTO-048 HTTP 客户端下载(断点续传)（测试：`internal/httpclient/download_test.go`）
- [x] PROTO-049 HTTP 客户端 API 请求器（测试：`internal/httpclient/requester_test.go`）
- [x] PROTO-050 HTTP 客户端文件上传（测试：`internal/httpclient/upload_test.go`）
- [ ] PROTO-051 虚拟主机(域名隔离)
- [x] PROTO-052 按需转协议（RTSP、TS、fMP4 按读者状态独立回放，HLS 与 RTMP 按需封装）（测试：`conformance/demand_test.go`、`internal/ring/demand_test.go`、`internal/hls/recorder_test.go`、`internal/rtmpmedia/rtc_output_test.go`）
- [x] PROTO-053 RTMP/MP4/HLS 转 RTSP，RTMP 输入已验证 H.265 + AAC 双轨、PCMA 和 PCMU 单轨（测试：`conformance/rtsp_live_test.go`、`conformance/rtsp_codecs_test.go`、`conformance/mp4_vod_test.go`、`conformance/protocol_convert_test.go`）
- [x] PROTO-054 RTSP/MP4/HLS 转 RTMP（测试：`conformance/stream_proxy_live_test.go`、`conformance/mp4_vod_test.go`、`conformance/protocol_convert_test.go`）
- [x] PROTO-055 单流多轨道(多视频/多音频)，RTP/PS 按索引区分，HTTP-fMP4 保留双音轨，HTTP-FLV 只发首条音轨（测试：`conformance/rtp_multitrack_test.go`、`internal/media/indexed_test.go`、`internal/rtpsender/ps_sink_test.go`）
- [ ] PROTO-056 先播后推
- [ ] PROTO-057 推流异常断开超时重连
- [ ] PROTO-058 秒开与低延时 GOP 缓存
- [x] PROTO-059 IPv6 监听与双栈（测试：`internal/netx/layout_test.go`、`internal/netx/listen_test.go`）
- [ ] PROTO-060 播放器/推流器流量统计

### CODEC 编解码与封装

- [x] CODEC-001 H264 RTMP/FLV 封装 ★（测试：`internal/rtmpmedia/replay_test.go`）
- [x] CODEC-002 H264 RTP 打包 ★（测试：`internal/rtp`）
- [ ] CODEC-003 H264 RTSP/fMP4/TS 轨道 ★
- [x] CODEC-004 H265 RTMP enhanced 封装 ★（测试：`internal/rtmpmedia/replay_test.go`）
- [x] CODEC-005 H265 RTP 打包 ★（测试：`internal/rtp`）
- [ ] CODEC-006 H265 RTSP/fMP4/TS 轨道 ★
- [x] CODEC-007 AAC RTMP/FLV 封装 ★（测试：`internal/rtmpmedia/replay_test.go`）
- [x] CODEC-008 AAC RTP 打包 ★（测试：`internal/rtp`）
- [ ] CODEC-009 AAC RTSP/fMP4/TS 轨道 ★
- [x] CODEC-010 G711A RTP 打包 ★（测试：`internal/rtp`）
- [x] CODEC-011 G711U RTP 打包 ★（测试：`internal/rtp`）
- [x] CODEC-012 Opus RTMP 封装（测试：`internal/rtmpmedia/replay_test.go`）
- [x] CODEC-013 Opus RTP 打包（测试：`conformance/rtp_ext_test.go`、`internal/rtp/ext_golden_test.go`）
- [x] CODEC-014 AV1 RTMP enhanced 封装（测试：`conformance/rtmp_codecs_test.go`）
- [x] CODEC-015 AV1 RTP 打包（测试：`conformance/rtp_ext_test.go`、`internal/rtp/ext_golden_test.go`、`internal/rtp/av1_leb_test.go`）
- [x] CODEC-016 VP8 RTMP enhanced 封装（测试：`conformance/rtmp_codecs_test.go`）
- [x] CODEC-017 VP8 RTP 打包（测试：`conformance/rtp_ext_test.go`、`internal/rtp/ext_golden_test.go`）
- [x] CODEC-018 VP9 RTMP enhanced 封装（测试：`conformance/rtmp_codecs_test.go`）
- [x] CODEC-019 VP9 RTP 打包（测试：`conformance/rtp_ext_test.go`、`internal/rtp/ext_golden_test.go`）
- [x] CODEC-020 MP3 RTMP/FLV 封装（测试：`conformance/rtmp_codecs_test.go`）
- [x] CODEC-021 MP3 RTP 打包（测试：`conformance/rtp_ext_test.go`、`internal/rtp/ext_golden_test.go`）
- [x] CODEC-022 JPEG RTP 打包（测试：`conformance/rtp_ext_test.go`、`internal/rtp/ext_golden_test.go`、`internal/rtp/jpeg_dht_test.go`）
- [x] CODEC-023 MP2 音频 RTP 打包（测试：`conformance/rtp_ext_test.go`、`internal/rtp/ext_golden_test.go`）
- [x] CODEC-024 L16 音频 RTP 打包（测试：`conformance/rtp_ext_test.go`、`internal/rtp/ext_golden_test.go`）
- [x] CODEC-025 仅转发不转协议的编码（测试：`internal/media/factory_test.go`）
- [x] CODEC-026 多编码间轨道 Factory 注册（测试：`internal/media/factory_test.go`）

### REC 录制与点播

- [x] REC-001 MP4 录制 ★，支持通过 `record.enableFmp4` 选择普通或分片 MP4，纯视频推流开启 `protocol.add_mute_audio` 时连续录像和事件录像带静音 AAC 音轨（测试：`conformance/record_mp4_test.go`、`conformance/record_rtmp_test.go`、`conformance/record_fmp4_test.go`、`conformance/record_mute_test.go`、`internal/record/recorder_test.go`、`internal/media/sink_test.go`）
- [x] REC-002 MP4 录制 fastStart(moov 前置) ★（测试：`internal/record/mp4golden_test.go`、`internal/record/fmp4_test.go`）
- [x] REC-003 HLS TS 切片录制（测试：`internal/hls/recorder_test.go`、`internal/hls/files_test.go`、`conformance/hls_test.go`）
- [x] REC-004 HLS fMP4 切片录制 ★（测试：`conformance/live_containers_test.go`）
- [ ] REC-005 FLV 录制
- [x] REC-006 MP4 点播 seek（测试：`conformance/mp4_vod_test.go`、`internal/vod/player_test.go`）
- [x] REC-007 HTTP-FLV 点播 MP4（测试：`conformance/mp4_vod_test.go`、`conformance/mp4_demand_test.go`）
- [x] REC-008 WS-FLV 点播 MP4（测试：`conformance/mp4_vod_test.go`）
- [x] REC-009 RTSP 点播 MP4，支持 PLAY 跳转、倍速和 PAUSE 暂停后续播（测试：`conformance/mp4_vod_test.go`、`conformance/mp4_demand_test.go`、`conformance/rtsp_vod_test.go`）
- [x] REC-010 RTMP 点播 MP4（测试：`conformance/mp4_vod_test.go`、`conformance/mp4_demand_test.go`）
- [x] REC-011 on_record_mp4 回调负载 ★（测试：`conformance/record_mp4_test.go`、`internal/hook/record_test.go`）
- [x] REC-012 on_record_ts 切片通知（测试：`internal/hls/recorder_test.go`、`conformance/hls_test.go`）

### PROXY 拉流、推流代理与转发

- [x] PROXY-001 拉流代理 addStreamProxy ★，按 general.resetWhenRePlay 保留或重建转换输出，RTSP 上游按 rtsp.directProxy 直通原始 RTP（测试：`conformance/stream_proxy_test.go`、`conformance/stream_proxy_live_test.go`、`conformance/stream_proxy_replay_test.go`、`conformance/rtsp_proxy_direct_test.go`、`conformance/rtsp_proxy_direct_real_test.go`）
- [x] PROXY-002 删除拉流代理 delStreamProxy（测试：`conformance/stream_proxy_test.go`、`conformance/stream_proxy_live_test.go`）
- [x] PROXY-003 列出拉流代理 listStreamProxy，首次查询后开始统计 RTMP 和 RTSP TCP 拉流字节（测试：`conformance/stream_proxy_test.go`、`conformance/stream_proxy_live_test.go`）
- [x] PROXY-004 拉流代理详情 getProxyInfo，首次查询后开始统计 RTMP 和 RTSP TCP 拉流字节（测试：`conformance/stream_proxy_test.go`、`conformance/stream_proxy_live_test.go`）
- [x] PROXY-005 推流代理 addStreamPusherProxy（测试：`conformance/pusher_proxy_test.go`、`conformance/pusher_peer_test.go`）
- [x] PROXY-006 删除推流代理 delStreamPusherProxy（测试：`conformance/pusher_proxy_test.go`、`conformance/pusher_peer_test.go`）
- [x] PROXY-007 列出推流代理 listStreamPusherProxy（测试：`conformance/pusher_proxy_test.go`、`conformance/pusher_peer_test.go`）
- [x] PROXY-008 推流代理详情 getProxyPusherInfo（测试：`conformance/pusher_proxy_test.go`、`conformance/pusher_peer_test.go`）
- [ ] PROXY-009 PlayerProxy 先播后推
- [x] PROXY-010 FFmpeg 拉流 addFFmpegSource（测试：`conformance/ffmpeg_source_test.go`、`internal/webapi/ffmpeg_api_test.go`、`internal/ffmpeg/concurrent_test.go`）
- [x] PROXY-011 删除 FFmpeg 源 delFFmpegSource（测试：`conformance/ffmpeg_source_test.go`、`internal/webapi/ffmpeg_api_test.go`、`internal/ffmpeg/concurrent_test.go`）
- [x] PROXY-012 列出 FFmpeg 源 listFFmpegSource（测试：`conformance/ffmpeg_source_test.go`、`internal/webapi/ffmpeg_api_test.go`、`internal/ffmpeg/concurrent_test.go`）
- [ ] PROXY-013 FFmpeg 拉流任意容器/协议
- [x] PROXY-014 FFmpeg 实时截图 getSnap ★（测试：`conformance/snap_test.go`、`internal/snap/snap_test.go`）
- [x] PROXY-015 默认截图占位图 api.defaultSnap(www/logo.png 47255 字节) ★（测试：`conformance/snap_test.go`、`internal/webapi/snap_api_test.go`）

### RTP 与 GB28181

- [x] RTP-001 GB28181 UDP RTP 收流 ★（测试：`internal/rtpserver/server_test.go`、`conformance/rtp_server_test.go`）
- [x] RTP-002 GB28181 TCP 被动 RTP 收流 ★（测试：`internal/rtpserver/server_test.go`、`conformance/rtp_server_test.go`）
- [x] RTP-003 GB28181 TCP 主动 RTP 收流（测试：`internal/rtpserver/server_test.go`、`conformance/rtp_server_test.go`）
- [x] RTP-004 RTP PS 流解复用 ★（测试：`internal/mpegps/oracle_test.go`、`internal/mpegps/unit_test.go`；TS 封装 `internal/mpegts/mpegts_test.go`）
- [x] RTP-005 RTP TS/ES 推流接入（测试：`internal/rtpserver/process_test.go`）
- [x] RTP-006 RTP ehome 推流（测试：`internal/rtpserver/splitter_test.go`）
- [x] RTP-007 RTP 收流 SSRC 过滤 ★（测试：`internal/rtpserver/server_test.go`、`conformance/rtp_server_test.go`）
- [x] RTP-008 RTP 转 RTSP/RTMP/HLS/FLV ★（测试：`conformance/rtp_play_test.go`、`internal/rtpserver/playback_test.go`）
- [x] RTP-009 openRtpServer 收流端口 ★（测试：`internal/rtpserver/server_test.go`、`conformance/rtp_server_test.go`）
- [x] RTP-010 closeRtpServer 关闭收流 ★（测试：`internal/rtpserver/server_test.go`、`conformance/rtp_server_test.go`）
- [x] RTP-011 openRtpServerMultiplex 端口复用（测试：`internal/rtpserver/server_test.go`、`conformance/rtp_server_test.go`）
- [x] RTP-012 listRtpServer 列表（测试：`internal/rtpserver/server_test.go`、`conformance/rtp_server_test.go`）
- [x] RTP-013 connectRtpServer 连远端（测试：`internal/rtpserver/server_test.go`、`conformance/rtp_server_test.go`）
- [x] RTP-014 startSendRtp 主动发送（支持 from_mp4 按需加载本地录像）（测试：`conformance/rtp_sender_vod_test.go`、`conformance/rtp_sender_media_test.go`、`conformance/rtp_sender_test.go`、`conformance/rtp_sender_rtcp_test.go`、`conformance/rtp_sender_limit_test.go`）
- [x] RTP-015 startSendRtpPassive 被动发送（支持 from_mp4 按需加载本地录像）（测试：`conformance/rtp_sender_vod_test.go`、`conformance/rtp_sender_media_test.go`、`conformance/rtp_sender_test.go`）
- [x] RTP-016 startSendRtpTalk 语音对讲（支持 from_mp4 按需加载本地录像）（测试：`conformance/rtp_sender_vod_test.go`、`conformance/rtp_sender_media_test.go`、`conformance/rtp_sender_test.go`、`conformance/rtp_sender_talk_close_test.go`）
- [x] RTP-017 stopSendRtp 停止发送（测试：`conformance/rtp_sender_test.go`、`internal/rtpsender/muxctrl_integration_test.go`）
- [x] RTP-018 listRtpSender 列表（测试：`conformance/rtp_sender_test.go`、`internal/rtpsender/muxctrl_integration_test.go`）
- [x] RTP-019 getRtpInfo 查询（测试：`internal/rtpserver/server_test.go`、`conformance/rtp_server_test.go`）
- [x] RTP-020 updateRtpServerSSRC 更新 SSRC（测试：`internal/rtpserver/server_test.go`、`conformance/rtp_server_test.go`）
- [x] RTP-021 pauseRtpCheck/resumeRtpCheck（测试：`internal/rtpserver/server_test.go`、`conformance/rtp_server_test.go`）
- [ ] RTP-022 RTP 组播发送
- [x] RTP-023 双向语音对讲（测试：`conformance/rtp_sender_media_test.go`、`conformance/rtp_sender_return_test.go`、`conformance/rtp_sender_talk_close_test.go`）

### RTC WebRTC

- [x] RTC-001 WebRTC 播放(HTTP API webrtc) ★，支持 rtc.bfilter 过滤 H.264 B 帧（测试：`conformance/webrtc_media_test.go`、`conformance/webrtc_bfilter_test.go`、`internal/webrtc/bfilter_test.go`）
- [x] RTC-002 WebRTC 推流，支持 H264、H265、VP8、VP9、AV1、Opus、PCMA、PCMU（测试：`conformance/whip_test.go`、`conformance/webrtc_codecs_test.go`）
- [x] RTC-003 WHIP 推流端点，同名 RTMP 拉流解码 H264，同名 RTSP 播放 H264 和 Opus，支持按需首播和复接，关闭 rtsp.directProxy 后由复用器生成 RTSP 描述（测试：`conformance/whip_test.go`、`conformance/whip_rtsp_test.go`、`conformance/whip_rtsp_pion_test.go`、`conformance/whip_rtsp_cache_test.go`、`conformance/whip_rtsp_remux_test.go`、`conformance/whip_rtsp_raw_test.go`、`conformance/whip_rtsp_order_test.go`、`conformance/whip_burst_test.go`）
- [x] RTC-004 WHEP 播放端点（测试：`conformance/whip_test.go`）
- [x] RTC-005 ICE UDP 连通 ★（测试：`conformance/webrtc_media_test.go`）
- [x] RTC-006 ICE TCP 模式（测试：`conformance/webrtc_advanced_test.go`）
- [x] RTC-007 DTLS-SRTP 加解密 ★（测试：`conformance/webrtc_media_test.go`）
- [x] RTC-008 NACK/RTX 丢包重传（测试：`conformance/webrtc_feedback_test.go`、`internal/webrtc/cc_test.go`）
- [ ] RTC-009 TWCC 拥塞控制
- [x] RTC-010 REMB/PLI/SR/RR RTCP（测试：`internal/webrtc/cc_test.go`、`conformance/webrtc_args_test.go`）
- [x] RTC-011 DataChannel（测试：`conformance/webrtc_room_test.go`）
- [x] RTC-012 WebRTC 房间与 broadcastMessage（测试：`conformance/webrtc_room_test.go`）
- [x] RTC-013 WebrtcRoomKeeper 保活（测试：`conformance/webrtc_room_test.go`、`conformance/webrtc_disconnect_test.go`）
- [x] RTC-014 Simulcast 推流（测试：`conformance/webrtc_simulcast_test.go`）
- [ ] RTC-015 WebRTC GOP 缓冲秒开 ★
- [x] RTC-016 ICE-full 客户端拉流/推流/P2P（测试：`conformance/webrtc_advanced_test.go`、`conformance/webrtc_codecs_test.go`、`conformance/webrtc_p2p_test.go`、`internal/webrtc/p2p_test.go`、`conformance/webrtc_p2p_policy_test.go`、`internal/webrtc/p2p_policy_test.go`、`conformance/webrtc_proxy_pending_test.go`）
- [ ] RTC-017 TURN 穿透(与官方行为一致)
- [ ] RTC-018 WebRTC 单端口多线程
- [x] RTC-019 delete_webrtc 清理会话（测试：`conformance/webrtc_disconnect_test.go`、`conformance/whip_test.go`）
- [x] RTC-020 listWebrtcRooms/listWebrtcRoomKeepers（测试：`conformance/webrtc_room_test.go`、`conformance/webrtc_p2p_test.go`）

### SYS 系统能力

- [x] SYS-001 日志切片与 log-dir/log-size/log-slice（测试：`internal/logx/logx_test.go`、`internal/logx/rolling_test.go`）
- [x] SYS-002 Daemon 守护进程模式（测试：`internal/app/process_test.go`）
- [ ] SYS-003 CPU 亲和性 --affinity
- [x] SYS-004 getThreadsLoad 线程负载（测试：`conformance/apidiff_inproc_test.go`）
- [x] SYS-005 getWorkThreadsLoad 工作线程负载（测试：`conformance/apidiff_inproc_test.go`）
- [x] SYS-006 getStatistic 统计接口（测试：`conformance/apidiff_inproc_test.go`、`conformance/statistic_test.go`）
- [x] SYS-007 SSL 证书热加载(-s/default.pem)（测试：`internal/tlsconf/golden_test.go`、`internal/tlsconf/store_test.go`、`internal/tlsconf/parse_test.go`）
- [x] SYS-008 api.secret HTTP API 鉴权（测试：`conformance/apidiff_inproc_test.go`、`internal/webapi/webapi_test.go`）
- [x] SYS-009 restartServer 平滑重启 ★（测试：`internal/app/process_test.go`）
- [x] SYS-010 version 命令行与 API（测试：`conformance/cli_test.go`）
- [x] SYS-011 config.ini 热加载与保存（测试：`internal/app/process_test.go`）
- [x] SYS-012 http.allow_ip_range 访问控制（HTTP 接口与文件访问）（测试：`conformance/static_test.go`、`conformance/api_ip_test.go`、`internal/httpx/ip_test.go`、`internal/webapi/webapi_test.go`）
- [ ] SYS-013 cluster 溯源回源
- [ ] SYS-014 multicast 组播 RTP
- [x] SYS-015 Shell Telnet 调试服务（测试：`conformance/shell_test.go`、`internal/shell/session_test.go`、`internal/shell/commands_test.go`、`internal/shell/options_test.go`）
- [x] SYS-016 无人观看自动关流策略（测试：`conformance/muxer_test.go`）
- [x] SYS-017 NoticeCenter 内部事件总线（测试：`internal/events/bus_test.go`）
- [x] SYS-018 EventPoller 线程池与任务队列（负载统计分组，不实现线程池类）（测试：`internal/loadgroup/loadgroup_test.go`、`internal/netx/groups_test.go`）
- [x] SYS-019 MediaServer 命令行入口 cmd/MediaServer（测试：`internal/app/process_test.go`）
- [x] SYS-020 对照测试台 conformance 框架（测试：`conformance/`、`conformance/harness/`）

### TEST 上游自带测试

- [x] TEST-001 门禁用例 test_av1_rtmp（测试：`internal/rtmpmedia/av1_gate_test.go`）
- [x] TEST-002 门禁用例 test_amf（测试：`internal/rtmp/amf_gate_test.go`、`conformance/scenarios/rtmp_amf.go`）
- [x] TEST-003 门禁用例 test_hls_cookie_data（测试：`internal/hls/player_test.go`）
- [x] TEST-004 门禁用例 test_http_cookie_path_bounds（测试：`internal/httpfile/httpfile_test.go`）
- [x] TEST-005 门禁用例 test_media_source_tracks（测试：`internal/media/muxer_test.go`）
- [x] TEST-006 门禁用例 test_rtcp_xr_bounds（测试：`internal/rtp/rtcp_oracle_test.go`）
- [x] TEST-007 门禁用例 test_rtmp_audio_bounds（测试：`internal/rtmpmedia/audio_bounds_test.go`）
- [x] TEST-008 门禁用例 test_rtp_session_bounds（测试：`internal/rtpserver/splitter_test.go`）
- [x] TEST-009 门禁用例 test_sortor（测试：`internal/rtp/oracle_test.go`、`internal/rtp/sortor_test.go`）
- [x] TEST-010 门禁用例 test_stun_attribute_bounds（测试：`internal/webrtc/stun_bounds_test.go`）
- [ ] TEST-011 门禁用例 test_webrtc_regression
- [x] TEST-012 集成脚本 tests/integration/test_av1_rtmp_startup.py（测试：`tests/integration/test_av1_rtmp_startup.py`、`internal/app/upstream_script_test.go`）
- [ ] TEST-013 集成脚本 tests/integration/rtmp_setdataframe.py
- [x] TEST-014 集成脚本 tests/integration/av1_rtmp_metadata.py（测试：`tests/integration/av1_rtmp_metadata.py`）


## 不做的功能

以下能力永久不实现，**不进入**上方功能清单。

### SRT

- 协议：SRT 推流/播放/UDP 服务（`main.cpp` 中 `ENABLE_SRT` 相关逻辑）。
- 配置：`config.ini` 的 `[srt]` 章节（`timeoutSec`、`port`、`latencyMul`、`pktBufSize`、`passphrase`）。
- 说明：`addFFmpegSource` 在上游可拉取 `srt://` 地址，Go 版不提供 SRT 监听与 SRT 协议栈；若需拉取 SRT 源，不在本项目范围内。

### ONVIF

- HTTP API：`/index/api/searchOnvifDevice`、`/index/api/getStreamUrl`（依赖 `Onvif/` 与 SOAP）。
- 配置：`config.ini` 的 `[onvif]` 章节（`port`）。

## 范围说明

下列内容存在于上游仓库或配置中，但**不属于**官方 MediaServer 进程对外运行行为。用户已确认下列内容全部不做，不进入功能清单。

表中的目录和内容都指上游仓库；本仓库自己的 `tools/builder`、`tools/probes`、`tools/mediadiff`（测试用工具）不在此列。

| 范围 | 说明 | 状态 |
|------|------|------|
| C API (`api/`) | 嵌入式 SDK 接口 | 不做（用户已确认） |
| 语言绑定 (`golang/` 等) | 非 MediaServer 本体 | 不做（用户已确认） |
| Python 插件 | `ENABLE_PYTHON` 编译开关（官方镜像未启用）、`server/pyinvoker.*`、`python.plugin` 配置键（只在启用时注册，默认 `config.ini` 没有 `[python]` 章节）、pybind11 | 不做（用户已确认） |
| Android/iOS 工程 | 移动端示例与打包 | 不做（用户已确认） |
| `player/` | 独立播放器程序 | 不做（用户已确认） |
| `package/`、`docker/`、`k8s/` | 打包与部署脚本 | 不做（用户已确认） |
| `tools/`、`postman/` | 辅助工具与接口集合 | 不做（用户已确认） |

另外，官方版没有 `http.forbid_ip_range` 这个配置项（上游源码和官方版实测数据包里都没有），`http.allow_ip_range` 作用于 HTTP 接口和 HTTP 文件访问，RTSP、RTMP 不读它，所以功能清单里不列禁止 IP 段。

## 许可证

MITNC-1.0（MIT + NO CLAUDE License），详见 [LICENSE](LICENSE)。
