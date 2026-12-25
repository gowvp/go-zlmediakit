# 功能与上游源码对照

开工前用这张表查「这个功能要读上游的哪些文件」。读上游源码是为了弄清对外行为和边界条件，不是为了照抄它的结构；Go 的包和文件怎么划分，由功能卡按 Go 习惯决定（见 [docs/architecture.md](architecture.md) 的 ADR-016）。

行数为只读参考副本中的 C/C++ 源文件与头文件合计（`.cpp`、`.h`，media-server 部分含 `.c`），用 `find` + `wc -l` 实测。

**统计命令示例**（在 `ZLM_REF_DIR` 或 `/Users/pg506/Documents/go-zlmediakit-ref` 下执行）：

```bash
find ZLMediaKit/src/Rtsp -type f \( -name '*.cpp' -o -name '*.h' \) -print0 \
  | xargs -0 wc -l | tail -1
```

## 功能与上游源码对照表

「Go 怎么做」一列只写思路，具体由功能卡定。

| 功能 | 上游路径（只读参考） | 行数（约） | owl 用到 | 里程碑 | Go 怎么做 |
|------|----------------------|------------|----------|--------|-----------|
| 程序入口、命令行、守护进程 | `ZLMediaKit/server/main.cpp`、`ZLToolKit/src/Util/` 中的命令行与系统部分 | `server/` 7960 | 是 | M0 | 标准库加自己的命令行解析（`--help` 输出要和官方版一致） |
| HTTP API、Hook、FFmpeg 进程管理 | `ZLMediaKit/server/`（`WebApi`、`WebHook`、`FFmpegSource` 等） | 7960 | 是 | M0–M8 | 用 `net/http`；接口规格由加速工具从上游提取 |
| 配置读取与写回 | `ZLMediaKit/src/Common/config.cpp`、`ZLToolKit/src/Util/mini.h` | 见 `src/Common/` 与 `Util/` | 是 | M0 | 自己写 ini 读写，保证注释、键序和写回格式一致 |
| JSON 输出风格 | `jsoncpp/`（只用来确认输出格式） | 12767 | 是 | M0 | `encoding/json` 加一个输出格式化器 |
| 网络、线程、工具基础库 | `ZLToolKit/src/Util/`、`Poller/`、`Thread/`、`Network/` | 10293、1681、1144、8788 | 是 | M0 | 不复刻；用标准库的 `net`、goroutine、`context` |
| 媒体核心（流注册、轨道、帧、时间戳、事件） | `ZLMediaKit/src/Common/`、`Extension/`、`Codec/` | 6947、2328、1829 | 是 | M1 | 按 Go 的类型和接口设计，对外靠 Hook 与 API 一致 |
| HTTP 服务、静态文件、Cookie、WebSocket | `ZLMediaKit/src/Http/` | 8685 | 是 | M0、M2 | `net/http`；WebSocket 用成熟库评估后决定 |
| RTMP、增强 RTMP、FLV | `ZLMediaKit/src/Rtmp/`、`media-server/libflv/`（`ENABLE_MP4` 时编译） | 6484、10003 | 是 | M2 | 评估现成库；自己实现时读上游弄清行为 |
| 扩展编解码（H264、H265、AAC、G711、Opus、VP8、VP9、AV1 等） | `ZLMediaKit/ext-codec/` | 9803 | 是 | M2–M6 | 按各编码需要的最小功能实现 |
| RTP、PS 收流、GB28181 | `ZLMediaKit/src/Rtp/`、`media-server/libmpeg/` 的 PS 部分 | 3456、6493 | 是 | M3 | 自己写；用测试对照官方版 |
| RTCP | `ZLMediaKit/src/Rtcp/` | 3372 | 部分 | M3、M6 | 随 RTSP、RTP、WebRTC 需要实现 |
| RTSP 服务端与客户端 | `ZLMediaKit/src/Rtsp/` | 7523 | 是（输出） | M4 | 评估现成库；SDP 与鉴权文本要和官方版一致 |
| 拉流代理、播放器 | `ZLMediaKit/src/Player/` | 1236 | 是 | M4 | 按功能实现 |
| 推流代理 | `ZLMediaKit/src/Pusher/` | 621 | 部分 | M8 | 按功能实现 |
| 录制、MP4 | `ZLMediaKit/src/Record/`、`media-server/libmov/`（`ENABLE_MP4` 时编译） | 4432、6950 | 是 | M5 | 评估现成库；磁盘布局和 Hook 字段要一致 |
| HLS-fMP4 | `ZLMediaKit/src/FMP4/` | 274 | 是 | M5 | 按功能实现 |
| TS 与 HLS-TS | `ZLMediaKit/src/TS/`、`media-server/libmpeg/` 的 TS 部分（`ENABLE_RTPPROXY` 或 `ENABLE_HLS` 时编译） | 243、6493 | 部分 | M5、M8 | 评估现成库 |
| WebRTC | `ZLMediaKit/webrtc/` | 17433 | 是 | M6 | 优先 pion，用测试证明一致 |
| Shell | `ZLMediaKit/src/Shell/` | 257 | 否 | M8 | 按功能实现 |
| C API | `ZLMediaKit/api/` | 10964 | 否 | — | 不实现（见 CHANGELOG 范围说明） |
| ONVIF | `ZLMediaKit/src/Onvif/` | — | 否 | — | 不实现 |
| SRT | `ZLMediaKit/srt/` | — | 否 | — | 不实现 |
| 对照测试台、探针、构建环境 | —（本仓库自己的工具） | — | 是 | M0 | `conformance/`、`tools/` |

ZLM 只编译上表三个 media-server 库（依据 `ZLMediaKit/3rdpart/CMakeLists.txt`）。libmpeg 带三个编译宏 `MPEG_H26X_VERIFY`、`MPEG_ZERO_PAYLOAD_LENGTH`、`MPEG_DAHUA_AAC_FROM_G711`，分别影响视频流类型识别、海康流兼容和大华 AAC 兼容，实现时必须保留这些行为。media-server 仓库里其余的库（libhls、librtp、librtsp、librtmp、libsip、libdash、libmkv）不参与编译，不对照。

## 四个上游仓库固定提交

| 仓库 | 提交（完整） | 说明 |
|------|----------------|------|
| ZLMediaKit | `874c96f7d07f4aedd486fdc465f4894f00ffaa60` | MediaServer 行为主参考 |
| ZLToolKit | `ecd9fcf54ec0ff965187e7c12c9bb5013bbeb371` | 网络与工具库 |
| jsoncpp | `ca98c98457b1163cca1f7d8db62827c115fec6d1` | JSON 序列化风格 |
| media-server | `21c4451ff2e4c4bb1c817e606c8b4e5deac1e719` | FLV、MP4、PS/TS 媒体格式库（只编译 libflv、libmov、libmpeg） |

ZLMediaKit 树合计约 **120952** 行（`*.cpp`/`*.h`/`*.c`/`*.cc`）。

## 官方基准镜像

| 项 | 值 |
|----|-----|
| 镜像 | `zlmediakit/zlmediakit@sha256:40559c9d9c6c46407dab6dca40f5a7bd17a125e3a59e2eef9b991e64a45f47fb` |
| 对应提交 | `874c96f7d07f4aedd486fdc465f4894f00ffaa60`（与 `oracle-baseline/version.json` 中 `874c96f` 一致） |
| 实测数据包 | `oracle-baseline/`（`help.txt`、`getApiList.json`、`getServerConfig.json`、`config.ini.after-start` 等） |

**配置键核对**：`config.ini.after-start` 解析得 **184** 个键（含 `api.secret`）；`getServerConfig.json` 的 `data[0]` 含 **183** 个键，缺少的正是 `api.secret`。