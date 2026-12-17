# 上游源码与 Go 目录对照

行数为只读参考副本中的 C/C++ 源文件与头文件合计（`.cpp`、`.h`，media-server 部分含 `.c`），用 `find` + `wc -l` 实测。Go 路径遵循项目根目录 [AGENTS.md](../AGENTS.md) 第 4 节（`cmd/MediaServer`、`server`、`src/*`、`ext-codec`、`webrtc`、`toolkit/*`、`jsoncpp`）。

**统计命令示例**（在 `ZLM_REF_DIR` 或 `/Users/pg506/Documents/go-zlmediakit-ref` 下执行）：

```bash
find ZLMediaKit/src/Rtsp -type f \( -name '*.cpp' -o -name '*.h' \) -print0 \
  | xargs -0 wc -l | tail -1
```

## MediaServer 本体对照表

| 上游路径 | Go 路径 | 上游行数（约） | owl 用到 | 里程碑 |
|----------|---------|----------------|----------|--------|
| `ZLMediaKit/server/main.cpp` | `cmd/MediaServer` | （见 `server/` 7960） | 是 | M0 |
| `ZLMediaKit/server/`（WebApi、WebHook、FFmpegSource 等） | `server/` | 7960 | 是 | M0–M8 |
| `ZLToolKit/src/Util/` | `toolkit/util` | 10293 | 是 | M0 |
| `ZLToolKit/src/Poller/` | `toolkit/poller` | 1681 | 是 | M0 |
| `ZLToolKit/src/Thread/` | `toolkit/thread` | 1144 | 是 | M0 |
| `ZLToolKit/src/Network/` | `toolkit/network` | 8788 | 是 | M0 |
| `jsoncpp/` | `jsoncpp/` | 12767 | 是 | M0 |
| `ZLMediaKit/src/Common/` | `src/common` | 6947 | 是 | M1 |
| `ZLMediaKit/src/Extension/` | `src/extension` | 2328 | 是 | M1 |
| `ZLMediaKit/src/Codec/` | `src/codec` | 1829 | 是 | M1 |
| `ZLMediaKit/src/Http/` | `src/http` | 8685 | 是 | M0/M2 |
| `ZLMediaKit/src/Rtmp/` | `src/rtmp` | 6484 | 是 | M2 |
| `ZLMediaKit/ext-codec/` | `ext-codec/` | 9803 | 是 | M2–M6 |
| `ZLMediaKit/src/Rtp/` | `src/rtp` | 3456 | 是 | M3 |
| `ZLMediaKit/src/Rtcp/` | `src/rtcp` | 3372 | 部分 | M3/M6 |
| `media-server/libflv/`（FLV 封装，`ENABLE_MP4` 时编译） | `src/rtmp` | 10003 | 是（RTMP、HTTP-FLV） | M2 |
| `media-server/libmov/`（MP4 封装，`ENABLE_MP4` 时编译） | `src/record` | 6950 | 是（录制） | M5 |
| `media-server/libmpeg/`（PS、TS，`ENABLE_RTPPROXY` 或 `ENABLE_HLS` 时编译） | `src/rtp`（PS 解复用）、`src/ts`（TS 封装） | 6493 | 是（PS 收流） | M3、M5 |
| `ZLMediaKit/src/Rtsp/` | `src/rtsp` | 7523 | 是（输出） | M4 |
| `ZLMediaKit/src/Player/` | `src/player` | 1236 | 是（拉流代理） | M4 |
| `ZLMediaKit/src/Pusher/` | `src/pusher` | 621 | 部分 | M8 |
| `ZLMediaKit/src/Record/` | `src/record` | 4432 | 是 | M5 |
| `ZLMediaKit/src/FMP4/` | `src/fmp4` | 274 | 是（HLS-fMP4） | M5 |
| `ZLMediaKit/src/TS/` | `src/ts` | 243 | 部分 | M5/M8 |
| `ZLMediaKit/webrtc/` | `webrtc/` | 17433 | 是 | M6 |
| `ZLMediaKit/src/Shell/` | `src/shell` | 257 | 否 | M8 |
| `ZLMediaKit/api/` | （不纳入骨架；见 README 范围说明） | 10964 | 否 | — |
| `ZLMediaKit/src/Onvif/` | 不实现 | — | 否 | — |
| `ZLMediaKit/srt/` | 不实现 | — | 否 | — |
| — | `conformance/` | — | 是 | M0/M7 |
| — | `tools/probes/`、`tools/builder/` | — | 是 | M0 |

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