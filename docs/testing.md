# 对照测试（conformance）

黑盒测试在 `conformance/` 下编写，同一套用例可对 **官方 C++ 版（oracle）** 或 **Go 版 MediaServer** 运行。金样来自官方版的真实观测，存放在 `testdata/golden/`，格式为 **金样 v2**（`spec_version: 2`）。

## 前置条件

- **Go 版 / 单元测试**：Go 1.27+；`go test ./...` 不依赖 Docker。没有 Docker 的机器上，需要官方版的用例会被 `Skip`（设置 `ZLM_REQUIRE_DOCKER=1` 则改为失败）。
- **oracle 集成测**：Docker 可用；镜像见 `conformance/harness/constants.go`（默认平台 **`linux/amd64`**，可用 `ZLM_ORACLE_PLATFORM` 覆盖；金样在 amd64 录制，arm64 机器上靠 Docker 的转译运行，一个带服务的用例连容器启动约 4 到 6 秒）。
- **媒体相关**：本机 `ffmpeg` / `ffprobe` 在 `PATH` 中（缺失时相关用例 `Skip`）。
- **固定线程数**：启动命令使用 `-t 4`（`ConformanceThreadCount`），`getThreadsLoad` 返回 4 条 event poller。
- **函数注释检查**：交付前用 lintfuncs（审查用的本地小工具，不在仓库里）扫描 `conformance` 下新增和改动的 Go 文件，应当零输出：每个函数有中文注释、不超过 40 行、不用 `_` 丢弃调用的返回值（「尽力清理」类除外）。

## WebRTC 浏览器实播

`TestRTCBrowser` 这组用例用本机 Chrome 或 Chromium，依赖支持 WHIP、libx264、libopus 和 AAC 的 FFmpeg，以及 ffprobe。没有浏览器或 FFmpeg 时会跳过，验收要检查下表各项都显示 PASS。浏览器使用隔离配置、随机调试端口和静音输出，不用摄像头或麦克风。截图在 `tmp/rtc-browser/`，每轮都生成新文件。测试页直接用浏览器的 RTCPeerConnection 解码，信令请求由 Go 测试台发出。

```bash
ZLM_TARGET=oracle ZLM_REQUIRE_DOCKER=1 go test -count=1 -v -timeout 12m ./conformance -run '^TestRTCBrowser'
ZLM_TARGET=go go test -count=1 -v -timeout 12m ./conformance -run '^TestRTCBrowser'
GOFLAGS=-race ZLM_TARGET=go ZLM_COVER_DIR="$PWD/tmp/cov/bb" go test -count=1 -v -timeout 12m ./conformance -run '^TestRTCBrowser'
```

| 用例后缀 | 输入和操作 | 接收端检查 |
|---|---|---|
| Codecs | Pion 经 WHIP 循环发送仓内 VP8、VP9、AV1 样片。另用 FFmpeg 推 RTMP H264 和 AAC | 原生 play 解码 320×240 视频。ffprobe 从同名 RTMP 读出 48 kHz 双声道 AAC，播放应答的音频为 inactive，浏览器没有音频包或采样 |
| Network | FFmpeg 经 WHIP 发送 H264 和 Opus。WHEP 下行中断 500 ms，然后每 100 ms 只放行 2000 字节，持续 2 秒 | Chrome 发出 NACK 并收到重传。限速结束后解出新关键帧，有非零音频波形，持续到 16 秒以上。删除会话后等待人数清零，停推并同名重连 |
| Downlink | FFmpeg 经 WHIP 发送 600 kbit/s 的 H264 和 48 kHz Opus。Chrome 默认协商一次，去掉 TWCC 后同名重连一次 | 每轮首帧后预热两秒。依次正常播放、限制到每 100 ms 最多 2000 字节、每十包丢一包、解除限制，每段至少四秒。恢复后必须解出新关键帧、连续视频和有效音频，两次删除后都要等读者清零 |
| Congestion | Chrome 将播放中的视频轨经 WHIP 发回另一流名，对上行做相同限速 | 核对 TWCC 协商和反馈包头，观察 Chrome 发送带宽估计下降后回升。该数值来自发送端，不能推断服务端转码或特定带宽算法 |
| Room | 两个独立 Chrome 同播一路 RTMP 输入，另起专用 TURN 实例。用 WebSocket 房间交换端到端 SDP | 两端都选中 relay，数据通道往返成功。播放连接按[已登记的 SCTP 差异](deviations.md)分开断言。Go 版还查错流隔离、双端广播和一端退出后继续投递 |
| FirstFrame | WHIP 单切片 H264，320×240、15 fps、每 45 帧一个 IDR。原生 play 在关键帧刚过、中段、下个关键帧前点击 | 核对首个解码帧、合成画面与源帧的对应关系，首屏后至少观察 4.2 秒 |

单测首屏用 `go test -count=1 -v -timeout 4m ./conformance -run '^TestRTCBrowserFirstFrame$'`，沿用上面的环境变量。两端在同一台机器各跑三轮，逐格比较点击到首屏的原始耗时和中位数。每次保留标准输出和截图。FFmpeg 生成带九位条码的固定样片，ffprobe 核对关键帧位置。发布端按媒体时钟发送，记录 PLI，不额外插入 IDR。

- Cache 在第 48、157、264 帧点击。每次关闭播放器并等待读者归零，同一路源持续发送。应分别从第 45、135、225 帧解码，下个 IDR 前显示所属组的完整画面。
- Cold 在第 3、22、39 帧分别接入三条新流。首组只有参数集与 P 帧，均须等到第 45 帧才能解码。首个 IDR 的末包应在第 47 帧发出前抵达。

首屏日志用 Unix 毫秒记录点击、SDP 应答生效、回环转发器收到首个视频 RTP、接收轨交出首个 VideoFrame 和首次视频合成回调。用 RTP 时间戳关联解码像素、合成回调和线上 Marker。左图冻结首次提交合成的画面，与 FFmpeg 独立解码结果逐块对照。右图为后续直播。回调时间不代表物理屏幕刷新时间。官方回放长 GOP 时可能停到下个 IDR，单独记录这一次恢复间隔。Go 从首屏起全程相邻显示间隔不能超过 333 毫秒。

Codecs 样片复用 `codecSender` 的发送节奏，适合核对编码和解码，不能据此估算实时帧率。每轮日志保留浏览器统计、首帧首次观测时间、丢包数和进程退出结果。金样仅记录不受本机调度影响的字段。网络限制只在当前连接的 UDP 回环代理上生效，不改系统路由或带宽。

### 如何判断下行有没有降码率

`TestRTCBrowserDownlink` 在输入和播放两条回环链路上记录 SRTP、SRTCP。原始包在 `tmp/rtc-browser/*-downlink-*.jsonl`，一行一包。`Input` 为真表示 FFmpeg 发布链路，`FromServer` 表示服务发出，`Drop` 表示模拟丢弃。`Datagram` 是 Base64 编码的原报文。`Micros` 从本段切换开始计时。

1. 日志的 `Input` 是源发往服务的 SRTP 字节数。服务发出的原包和重传分别记为 `Media` 和 `RTX`。`Passed` 是模拟链路放行的两者总量。比较各段速率时用字节数乘 8 再除以实测毫秒数，得到 kbit/s。
2. Chrome 的接收字节按音视频载荷计数，与含包头的链路统计口径不同。首帧和新关键帧是本段第一次观察到新增帧的相对时间，0 表示未观测到。冻结结束时 Chrome 才更新累计时长，跨段冻结可能记在下一段。接收带宽估算缺失记为 `null`。
3. `WithTWCC` 统计带协商扩展的媒体包，`TWCC` 统计 Chrome 发回的反馈。SRTCP 只能按明文首部识别复合包的首条报告。NACK 和 PLI 总数看浏览器统计。动态计数、估算值和时点留在日志，金样只比较连接、轨道和删除结果。

固定镜像与 Go 版都协商了 TWCC。该固定源下，官方未发出带 TWCC 扩展的下行包，Go 版发出后可见 Chrome 反馈。两端受限时都继续转发接近输入速率的媒体，并产生额外重传。解除限制后均恢复解码。这组结果只覆盖单路固定码率源，不能证明服务端能按 TWCC 调码率。WHIP 上行的码率估算由作为发送端的 Chrome 给出。

反馈的处理路径要单独看。`internal/webrtc/engine.go` 的 `configureFeedback` 注册了 Pion 的发送扩展和接收反馈生成器。`internal/webrtc/manager.go` 的 `receiveReports` 读取 RTCP 并在收到 PLI 或 FIR 时请求关键帧。NACK 由 Pion 重传器处理。这条路径未发现根据下行 TWCC 改写目标码率的控制器。对应的官方 `WebRtcTransport.cpp` 在接收媒体时生成 TWCC，处理 RTPFB 时只对 NACK 发起重传。回环抓包能证明反馈经过转发器，不能证明服务内部逐条消费了这些反馈。

## 开发与合入

每卡执行 [AGENTS.md 第 9 节](../AGENTS.md#9-提交与交付) 的检查、变更相关测试和独立审查。按实际调用路径补真实链路，涉及并发就跑对应的 `-race`。同一提交、环境和参数复用已有检查结果，不重复启动。日常 push 和 PR 的 CI 在三平台检查格式、静态分析、构建和以下快速回归，另有交叉编译任务。按卡选择的专项测试仍需单独验证。

```bash
go test -count=1 -skip '^TestRepo_crossBuild$' ./tools/repoguard ./conformance/harness
```

## 十路录像和十路 HLS 同时播放

在 macOS 或 Linux 的仓库根目录执行，依赖 Go、Python 3、FFmpeg 和 ffprobe。使用单独的压测时段，保留测试台默认的宿主端口锁。只运行本地 Go 隔离服务，不访问已有实例。两次命令分别构建普通进程和竞态进程。

```bash
ZLM_TARGET=go ZLM_RECORD=0 ZLM_MIXED=soak GOFLAGS=-tags=zlmsoak go test -p 1 -parallel 1 -count=1 -v -timeout 5m ./conformance -run '^TestM5RecordSoak$'
ZLM_TARGET=go ZLM_RECORD=0 ZLM_MIXED=race GOFLAGS='-tags=zlmsoak -race' GORACE=halt_on_error=1 go test -p 1 -parallel 1 -count=1 -v -timeout 5m ./conformance -run '^TestM5RecordSoak$'
```

[测试](../conformance/m5_soak_test.go)循环推送[双轨样片](../testdata/media/h264_aac_nob.mp4)。十路 HLS 都解出音视频后开始共同计时，每十秒检查十路录像状态和两轨帧数。持续一分钟后停止录像。播放器各解码 75 秒后正常退出，随后停止推流并确认媒体列表为空。逐个核对回调、文件大小、完整解码和时长，先用错误密钥确认录像仍可播放，再授权删除。下一路的录像必须仍能独立播放。

[采样脚本](../conformance/testdata/m5_stats.py)只测服务 PID。CPU 按单核占比计算，RSS 峰值取自起点和六次窗口采样。进程写盘量取 macOS 的 `ri_diskio_byteswritten` 或 Linux 的 `write_bytes` 增量，包括切片和日志。该结果不能用于推断最大容量。

## 发布前全量检查

本批次全部合入后，对最终候选提交统一执行一次。CI 通过 `workflow_dispatch` 手动启动三平台全量和 Linux 官方版对照，不执行发布。

手动 CI 仅在官方对照步骤设置 `ZLM_REQUIRE_DOCKER=1`。Docker 不可用时该步骤必须失败。日常 CI 和本地开发默认仍允许跳过依赖 Docker 的用例。发布前在本地复现官方对照时使用相同的严格模式。

```bash
ZLM_TARGET=oracle ZLM_REQUIRE_DOCKER=1 go test ./conformance/... -count=1 -timeout 40m
```

以下是单个平台 Go 版的本地复现命令，在仓库根目录用 Bash 执行。保留每个用例的原始事件和最终状态。

```bash
(
  set -e
  mkdir -p tmp
  report=$(mktemp -d tmp/release.XXXXXX)
  echo "$report"
  git rev-parse HEAD > "$report/head"
  go version > "$report/go-version"
  status=0
  GOFLAGS='' ZLM_TARGET=go ZLM_RECORD=0 go test -count=1 -json -p 4 -parallel 4 -timeout 60m ./... \
    > "$report/full.jsonl" 2> "$report/stderr.log" || status=$?
  echo "$status" > "$report/exit"
  exit "$status"
)
```

- `-p 4` 限制同时执行的包或构建任务，`-parallel 4` 限制包内并行测试。全量保留所有包、原有断言和等待窗口，包含 `TestRepo_crossBuild`。真实全量曾在 40 分钟仍有 RTMP 等并行用例正常运行，因此仅将 Go 版包整体时限延至 60 分钟，不改动单用例等待或质量门槛。任一用例失败，命令返回非零。保留失败与跳过明细，按原环境、参数和用例名定向复验，未执行的项目单列。
- 本地 Go 版的 `RunRTMP` 组（大量连接和同名推流争用除外）、`TestHLS_playHook` 和 `TestHLS_flowReport` 仅在并行度为 2 到 4 时加入并行调度。每组启动服务前让出执行权，复用进程内一次构建，独占端口块、配置、Hook 和运行目录。组内仍按原顺序执行。并行度超过 4、官方版、外部服务和录制都保留这些组原有的调度。串行复现用 `-p 1 -parallel 1`。
- ZLM-124 的历史全量使用 `-p 1`，耗时 1873 秒，其中 `conformance` 用了 1589.807 秒。ZLM-148 在 macOS arm64 上以 `-run '^Test(RTMP_(handshake|chunk|control)|HLS_playHook)$' ./conformance` 对照，原版串行 87.349 秒，四路并行 33.291 秒，均退出 0。两次各有 4 个顶层用例和 4 个子用例通过。以上是样本的包耗时，全量耗时以发布前报告为准。
- 普通测试、测试台竞态和 MediaServer 进程竞态分开报告。单独给 `go test` 传 `-race` 只覆盖测试台。需同时验证本地子进程时设置 `GOFLAGS=-race`，核对 `go version -m tmp/conformance-build/MediaServer` 中的 `-race=true`。设置 `ZLM_COVER_DIR` 后检查 `MediaServer-cover` 和实际写出的覆盖文件，Windows 的文件名加 `.exe`。

## 环境变量

| 变量 | 含义 |
|------|------|
| `ZLM_TARGET` | `go`（默认）、`oracle`、`attach` 或 `dual`；其他值直接报错 |
| `ZLM_RECORD` | `1` 时录制金样；**仅**与 `ZLM_TARGET=oracle` 联用 |
| `ZLM_REQUIRE_DOCKER` | `1` 时 Docker 不可用则失败，而非 `Skip` |
| `ZLM_ORACLE_PLATFORM` | Docker `--platform`，**默认 `linux/amd64`** |
| `ZLM_ADDR`、`ZLM_SECRET` | `attach` 模式：已在运行的服务的 `host:port`（HTTP 端口）和 secret |
| `ZLM_ORACLE_ADDR`、`ZLM_ORACLE_SECRET` | `dual` 模式：官方版的地址和 secret |
| `ZLM_GO_ADDR`、`ZLM_GO_SECRET` | `dual` 模式：Go 版的地址和 secret |
| `ZLM_ALLOW_MUTATE` | `1` 时允许 `Mutates` 用例在外部服务上运行（见下） |
| `ZLM_COVER_DIR` | 目录路径：用 `-cover` 构建 Go 版进程并收集黑盒覆盖数据（见「覆盖率」）；不设置时与平时完全一样 |

## 录制与比对

```bash
# 录制（覆盖 testdata/golden/conformance/<用例>.json）
ZLM_TARGET=oracle ZLM_RECORD=1 go test ./conformance/... -count=1 -timeout 40m

# 比对（默认）
ZLM_TARGET=oracle go test ./conformance/... -count=1 -timeout 40m

# Go 版（还没实现的用例会被 PendingGo 跳过）
ZLM_TARGET=go go test ./conformance/... -count=1 -parallel 4 -timeout 40m -v
```

- 金样连录 3 次，`git status --porcelain testdata/golden` 应当在第 2、3 次之后没有变化；再用比对模式跑 3 次应当全部通过。
- 录制模式只写金样，不比对；比对模式下金样缺失会失败，并提示录制命令。
- **失败的用例不写金样**：录制时只要用例已经失败（规则不满足、用例被 `Fatalf` 终止、用例自己的断言失败），就不写金样，已有的金样保持原样，日志里会写明原因。一条观测都没有的用例也算失败。

### 用官方 arm64 镜像复验 M0

官方 amd64 和 Go 版使用默认金样。两个固定官方镜像的构建时间不同，amd64 为 `12:43:58`，arm64 为 `12:51:33`。时间会出现在版本、HTTP 头、404 页面、Hook 和配置里，也会影响配置文件摘要。arm64 对默认金样实测有 177 个用例失败。逐字段核对后，529 处只差构建时间，另有 2 处是配置内容变动后的摘要。两套金样都保留实际输出，比较规则不变。

官方 arm64 的 [M0 清单](../testdata/golden/oracle-arm64/m0/TESTS) 有 180 个叶子用例。`TestStatisticLifecycle` 和 `TestStatisticUDPServerRule` 直接检查结果，其余 178 个用例各有一份[金样](../testdata/golden/oracle-arm64/m0/SHA256SUMS)。测试台不会自动切换金样。在仓库根目录用 Bash 执行下面的命令。需要 Docker、FFmpeg、ffprobe 和 shasum。每次在当前提交的新副本里运行，移走默认目录，避免漏件时读到其他架构的文件。

```bash
(
set -euo pipefail
host_tmp=${TMPDIR:-/tmp}
export ZLM_REF_DIR=${ZLM_REF_DIR:-$PWD/../go-zlmediakit-ref}
mkdir -p tmp
work=$(mktemp -d "$PWD/tmp/m0-arm64.XXXXXX")
printf 'M0 复验目录 %s\n' "$work"
git archive HEAD | tar -x -C "$work"
cd "$work"
samples=testdata/golden/oracle-arm64/m0
mv testdata/golden/conformance default-conformance
mv testdata/golden/apidiff default-apidiff
cp -R "$samples/conformance" "$samples/apidiff" testdata/golden/
(cd testdata/golden && shasum -a 256 -c oracle-arm64/m0/SHA256SUMS)
pattern=$(sed 's,/,$/^,g;s/^/^/;s/$/$/' "$samples/TESTS" | paste -sd '|' -)
GOFLAGS=-p=1 GOMAXPROCS=2 ZLM_TARGET=oracle ZLM_ORACLE_PLATFORM=linux/arm64 ZLM_RECORD=0 \
  ZLM_REQUIRE_DOCKER=1 ZLM_CONFORMANCE_LOCK_DIR="${host_tmp%/}/go-zlm-conformance-port-lock" \
  go test -count=1 -p 1 -parallel 1 -timeout 50m -v ./conformance -run "$pattern" | tee m0.log
awk '$1=="---" && $2=="PASS:" {
  passed[$3]=1
  if (sub("/[^/]+$", "", $3)) parent[$3]=1
}
END { for (name in passed) if (!(name in parent)) print name }' m0.log |
  LC_ALL=C sort > leaves
diff -u "$samples/TESTS" leaves
)
```

更新金样时，每轮都从新副本开始。移走默认目录后，跳过复制和校验步骤，将 `ZLM_RECORD` 设为 `1`。连续录制三次，各核对 180 个用例通过、178 份金样全部写出。在每个副本的 `testdata/golden` 下运行 `shasum -a 256 apidiff/*.json conformance/*.json | LC_ALL=C sort -k 2`。三轮的文件名、摘要和原文逐份一致后，更新 arm64 专用目录里的实件和清单，再按上面的命令用新副本比对三次。

## 外部地址模式（attach / dual）

测试台默认自己启动服务（`go` 起 Go 版，`oracle` 起 Docker 官方版）。另两种模式连的是**已经在运行**的服务，测试台不启停它：

```bash
# attach：对一台已在运行的服务跑用例，结果仍与金样比对
ZLM_TARGET=attach ZLM_ADDR=127.0.0.1:8080 ZLM_SECRET=xxx go test ./conformance/... -count=1

# dual：同一批请求同时发给官方版和 Go 版，两边的观测直接互相比对，不读也不写金样
ZLM_TARGET=dual \
  ZLM_ORACLE_ADDR=127.0.0.1:8080 ZLM_ORACLE_SECRET=xxx \
  ZLM_GO_ADDR=127.0.0.1:9080 ZLM_GO_SECRET=yyy \
  go test ./conformance/... -count=1
```

- 其余端口（HTTPS、RTMP、RTSP、RTP 代理、WebRTC 等）从服务自己的 `getServerConfig` 读出来；连不上、secret 不对、响应格式不对，用例在开跑前就失败并写明原因。
- `dual` 的差异报告里，“期望”是官方版，“实际”是 Go 版；两边各用自己的 secret 和端口展开变量，所以 secret、端口不同不算差异。两边观测的条数不同也算差异。
- `attach` 仍然和金样比对，所以被连的服务配置要与测试台自启时一致（固定 `mediaServerId`、`-t 4` 等；`getServerConfig` 回显的 Hook URL 取自服务自己的配置）。
- 需要测试台本机能力的用例会自动 `Skip` 并写明原因：Hook 接收器（`Start.Hook`、`Start.HookNames`）、配置覆盖（`Start.ExtraOverlays`）、命令行用例（`NoServer`）。用到 `File` 取容器内文件的用例要在 `CaseOptions` 里写 `NeedsLocal: true`，否则外部模式下取文件会报“不支持”。
- 会改动服务状态的用例（建流、改配置、踢人等）必须在 `CaseOptions.Mutates` 里写明会改什么；外部模式下没有 `ZLM_ALLOW_MUTATE=1` 就跳过，避免误伤共用的服务。
- `ZLM_RECORD=1` 只能与 `oracle` 联用；外部模式不录制。
- `PendingGo` 只在 `ZLM_TARGET=go` 时跳过；`attach`、`dual` 会照常运行，用来对着真实的 Go 版做差异比对。

## Case API 速查

```go
c := harness.NewCase(t, harness.CaseOptions{
    Start: harness.StartOptions{HookNames: []string{"on_server_started"}}, // 可选
    NoServer: false, // CLI 用例设为 true
    StrictHeaders: false, // 只给要锁死头名大小写和头顺序的用例设为 true
})
c.SetVar("name", "value")
c.Note("给审查者的说明")                       // 写进下一条 http、file 或 doc 观测的 note
resp := c.HTTP(harness.API("getApiList"), rules...)   // 每次新开一条连接
conn := c.DialHTTP()                           // 长连接，编号从 1 起，用例结束自动关闭
c.HTTPOn(conn, req, rules...)                  // 在长连接上发请求，观测里记连接编号和连接内序号
c.HookWait("/index/hook/on_server_started", 1, 30*time.Second, rules...)
c.CLI([]string{"-v"}, rules...)
c.File("/opt/media/conf/config.ini", harness.FileOptions{Content: true}, rules...)
c.Doc("握手", func(srv harness.Server) (any, error) { return doc, nil }, rules...) // 非 HTTP 协议（如 RTMP）的会话结果
```

`harness.API("name", "k", "v", …)` 构造 `GET /index/api/<name>?secret={{secret}}&…`。`Request.Raw` 不为空时原样发送，一个字节都不补。

### 命令行（CLI）

- `c.CLI` 记录的是 **真实退出码**，标准输出和标准错误分开保存。命令行以非零退出码结束（比如参数错误）是正常观测，不是测试失败。
- 无法得到退出码的情况才算失败：启动失败、超过 30 秒、被信号终止。失败信息里带着已经收到的输出。
- 官方版：在一次性容器里运行 `./MediaServer <参数>`（容器带测试标签和唯一名字，`--rm`）。`docker run` 自己出错（退出码 125）时报错，不会把 docker 的报错当成 MediaServer 的输出记进金样。
- Go 版：第一次用到命令行时才编译 `cmd/MediaServer`；每次运行都在全新的临时目录里，布局和启动服务时相同（`bin/` 下有 `www`、`default.pem`，`conf/config.ini` 是底稿配置），进程的工作目录是 `bin/`，运行完删除目录。

### 文件（File）

- `remotePath` 必须是官方镜像里的绝对路径；文件不存在记成 `exists: false`，其他取文件失败会终止用例。
- 带规则时必须设置 `FileOptions{Content: true}`，规则作用于文件内容（写 `InBody`）；规则让内容变了，观测里的大小和哈希按规范化之后的内容算。
- `Content` 的内容最多记录 1 MiB，更大的文件去掉 `Content` 只比较大小和 sha256。
- `Server.CopyFrom`（`File` 和 `Doc` 里自己取文件都用它）既能取文件也能取目录：目录整棵递归复制，官方版一侧是 `docker cp`，Go 版一侧是递归复制运行目录。`Doc` 里可以取一整个目录，自己遍历、整理成要记录的文档，比如 HLS 切片目录。

### 文档（Doc）

给非 HTTP 协议（RTMP 会话、原始报文往返等）用：用例自己拿到服务器（`srv`）去拨号、收发、解析，把“看到了什么”整理成一个能编成 JSON 的值交回来，测试台负责录制和比对。

- 交互函数 `func(srv harness.Server) (any, error)` 里用 `harness.ServerAddr(srv, srv.Ports().RTMP)` 拿到要拨的地址；自启服务是 `127.0.0.1:端口`，外部服务用它自己的主机名。
- 返回值会被编成 JSON，再规范化（键按字母序、制表符缩进、数字保持原文）后存进金样的 `value`；原始字节请先自己转成十六进制文本或 base64 文本再放进去，方便审查者直接读。
- 规则只能用 `InBody`，`Path` 作用于文档里的字符串、数字、布尔、null（写法同 HTTP 响应体）；规则改写之后的文本必须仍是合法 JSON，否则终止用例。
- `Doc` 名字不能为空、不能含控制字符、不超过 128 个字符，同一个用例里建议各不相同，方便从差异报告里定位。
- `dual` 模式下交互函数在两个服务上各执行一次，两份文档逐值比对；`oracle` 录制时只跑官方版，`go` 比对时只跑 Go 版。
- 交互函数出错（连不上、超时、读不到完整报文）会终止用例，错误里带名字；“对端按预期断开连接”这种情况要由交互函数自己判断并写进文档，不能当错误返回。

## 规则（Rule）与 JSON 路径

- `Equals` 与 `Shape` 二选一；`Path` 与 `Regex` 二选一；`Reason` 必填；`Tag` 只用于 `Shape`（只含小写字母、数字、下划线）。
- 作用位置 `In`：`InBody`、`InHeader("头名")`（头名不区分大小写，作用于所有同名头）、`InStdout`、`InStderr`。规则的作用位置和观测种类不匹配会报错，不会悄悄不生效。
- `Shape` 是 **整串匹配** 的正则（引擎会包成 `^(?:…)$`），通过后金样里存 `<ignored:Tag>`；`Equals` 里可以写 `{{变量}}`，金样里保存未展开的原文。
- `Path`（只用于 `InBody`）：`.key`、`["带点.键"]`、`[N]`、`[*]`；根上不写 `$`。作用于 JSON 里的字符串、数字、布尔、null，指向对象或数组会报错。
- `Regex`：捕获组圈出要被替换的那一段，其余文字原样保留；一次都没匹配算“规则没有命中”。头规则和体、输出规则的 `Regex` 语义相同。
- 规则未命中、`Equals` 不等、`Shape` 不匹配都会让用例失败，错误里带规则序号、位置、路径和 `Reason`。
- `Optional: true` 的规则允许一个值都没命中，用在“只有部分响应才有这个字段”的场合（比如只在成功时才有 `port`、只在正常结束时才带 `Set-Cookie`）。命中的值仍然照常校验和替换；没命中就保留原文，原文和金样里的占位符对不上时照样报差异，所以不会把差异悄悄放过去。
- 内置：响应头 `Date` 必须是 HTTP-date 形状，金样存 `<ignored:date>`（头不存在不报错）。
- 同一个头可以连续写多条规则，后一条作用在前一条改写之后的值上。

### 例：未登录响应的 `Set-Cookie`

服务端每次下发随机 cookie 和当前时间加 60 秒的过期时间。拆成两条 `Regex` 规则，金样里留下完整结构 `ZLM_UNLOGIN=<ignored:cookie>;expires=<ignored:date>;path=/`，所以 cookie 名、属性顺序、`path` 写法变了都会被比对出来：

```go
harness.Rule{In: harness.InHeader("Set-Cookie"), Regex: `^ZLM_UNLOGIN=([^;]*);`, Shape: `[a-f0-9]{32}`, Tag: "cookie", Reason: "…"},
harness.Rule{In: harness.InHeader("Set-Cookie"), Regex: `;expires=([^;]*);path=/$`, Shape: harness.HTTPDateShape, Tag: "date", Reason: "…"},
```

`harness.HTTPDateShape` 是内置 `Date` 规则用的同一个 HTTP-date 形状，不含外层锚点。

## 变量表

| 变量 | 含义 |
|------|------|
| `secret` | 本次 `api.secret`（金样写 `{{secret}}`） |
| `host` | `127.0.0.1:<http.port>` |
| `mediaServerId` | `ConformanceMediaServerID` |
| `http.port`、`http.sslport`、`rtmp.port`、… | `Ports` 分配值；端口段为 `起-止` |
| `hook.host` | oracle：`host.docker.internal:端口`；go：`127.0.0.1:端口` |
| `hook.hostname` | `hook.host` 去掉端口：oracle：`host.docker.internal`；go：`127.0.0.1`（容器或本机访问宿主上测试台监听的地址） |
| `hook.base` | `http://<hook.host>/index/hook` |

规则或请求里引用了不在表里的变量会直接报错：`未知变量 "名字"`。

## 金样 v2 格式

单文件 `testdata/golden/<包>/<用例>.json`，缩进用制表符，不转义 `<`、`>`、`&`，末尾带换行：

```json
{
	"spec_version": 2,
	"observations": [
		{"kind": "http", "note": "…", "request": {...}, "response": {...}, "conn": 1, "conn_seq": 2},
		{"kind": "hook", "path": "...", "index": 1, "request": {...}},
		{"kind": "cli", "args": ["-v"], "exit_code": 0, "stdout_text": "...", "stderr_text": "..."},
		{"kind": "file", "remote_path": "...", "exists": true, "size": 5, "sha256": "...", "content_text": "..."},
		{"kind": "doc", "name": "...", "note": "…", "value": {...}}
	]
}
```

- 每种观测的必写字段：`http` 有 `request`、`response`；`hook` 有 `path`、`index`、`request`；`cli` 有 `args`、`exit_code`（退出码 0 也要写）；`file` 有 `remote_path`、`exists`（不存在写 `false`）；`doc` 有 `name`、`value`（值是 `null` 也要写）。读金样时缺必写字段、有不认识的字段、种类不认识都会报错。
- `conn`（连接编号，从 1 起）和 `conn_seq`（该连接上的第几个请求）只出现在 `DialHTTP` + `HTTPOn` 的长连接用例里；`c.HTTP` 的观测不写这两个字段。比对时它们和别的字段一起比。
- 文本字段 `*_text` 与 `*_b64` 互斥：内容是合法 UTF-8 用文本，否则用 base64。
- 请求只记录不比对；响应比对状态行、头、体字节；`note` 只给审查者看，不比对。
- **头的口径**（`docs/architecture.md` 的 ADR-017 第三条：头名写法和先后顺序属于 C 级，允许不同）：头名不区分大小写，不比较头与头之间的先后顺序；同名头按出现次序一一配对，值逐字比较；缺少或多出的头报错。头名大小写不同、顺序不同不出现在报告里，也没有“忽略了……”之类的提示。
- 个别用例确实要锁死头名写法和顺序，在 `CaseOptions` 里写 `StrictHeaders: true`：此时头名大小写不同报“名称大小写不同”，相对顺序不同报“顺序不同”。该开关对金样比对和 dual 并排比对都生效，已录的金样不用重录。
- 金样用临时文件加改名的方式原子写入，写失败不会留下半截金样。

## 差异输出样例

比对失败时，所有差异一次性报出，开头写总处数，每条观测一个标题，明细逐行缩进（最多列 30 条，其余写“（其余 N 条已省略）”）：

```
与金样不一致（共 6 处）:
观测 #1 http GET /not_exist_path
  状态行: 期望 "HTTP/1.1 404 Not Found", 实际 "HTTP/1.0 404 Not Found"
  响应头 缺少: Server: ZLMediaKit
  响应头 多出: X-Foo: bar
  响应头 Content-Type: 期望 "text/html", 实际 "text/plain"
  响应体 data[0].p: 期望 "8080", 实际 "9090"
观测 #3 cli [--help]
  退出码: 期望 1, 实际 0
```

- 观测标题在 `http`、`file` 观测写了 `c.Note(...)` 时，会在后面用全角括号带上这段说明，比如 `观测 #1 http GET /index/api/x（style/get）`；同一个接口有几十条请求时，靠它看出是哪一条用例。没写说明的观测，标题和上面的样例一样。
- JSON 响应体会指出具体的路径；排版差异（缩进、键序、换行）会指出第几行第几列起不同。
- 观测条数不同会列出缺少或多出的观测；同一位置种类不同只报一行。

## 变异测试（证明测试台会发现差异）

位置：`conformance/harness/case_mutation_*_test.go`，基线用例是 `case_fake_test.go` 里的 `scenario`（11 条观测，涵盖 http、hook、cli、file、长连接、原始请求），它在一个假 MediaServer 上运行，人工审过的金样文本在 `conformance/harness/testdata/scenario_golden.json`。

`TestCase_mutations` 的做法：先在基线世界里录制金样，再让每一种“被测服务只变了一点点”的变异跑一遍比对，报出的文字必须和预期 **逐字相同**，并且只有这一处。至少要有 40 项（`TestCase_mutationsAreEnoughAndUnique` 把关，名字不能重复），覆盖状态行、每一类响应头差异（头名大小写、头顺序只在严格口径下算差异，对应 `strictHeaderMutations` 与 `TestCase_headerPolicyOnGolden`）、体字节和排版、JSON 规则、Hook、CLI、File、长连接、观测条数。

新增一项：在对应的表（`httpMutations`、`jsonMutations`、`hookMutations`、`cliMutations`、`fileMutations`、`connMutations`、`countMutations`）里加一行 `mutation{name, mutate, diff 或 fatal}`：

- `mutate` 修改假服务的世界（`model`），例如 `editBody(configAPI, …)`、`editResp(path, …)`；
- `diff` 写比对时应当报出的完整文本（可以用 `report(title, 明细行…)` 拼）；用例被 `Fatalf` 终止的情形改写 `fatal`。两者必须且只能写一个，名字不能重复。

## PendingGo

```go
harness.PendingGo(t, "ZLM-57", "实现 getApiList 后删除本行")
```

- `card` 必须匹配 `^ZLM-[1-9][0-9]*$`；去掉标记的条件不能是空白，最多 200 个 **字符**（不是字节）。不合法时用例直接失败。
- `ZLM_TARGET=go` 时 `Skip`，原因写成 `Go 版待实现 (ZLM-57): …`；对官方版什么都不做。
- 静态扫描 `conformance/` 下的 `harness.PendingGo(...)` 调用：参数必须是字符串字面量，卡号和条件的校验与运行时一样；写法不合规的调用由 `TestPendingGoMarkers` 报出（带文件和行号）。
- 剩余位置清单：`go test ./conformance/ -run TestPendingGoReport -v`，按卡片编号（数字大小）排序。
- 实现这个功能的卡负责去掉标记。

## 新增用例示例

```go
func TestEnv_example(t *testing.T) {
	harness.PendingGo(t, "ZLM-99", "实现某某后删除本行")
	c := harness.NewCase(t, harness.CaseOptions{})
	rules := []harness.Rule{
		{In: harness.InBody, Path: "code", Equals: "0", Reason: "官方 API 成功码"},
	}
	c.HTTP(harness.API("getApiList"), rules...)
}
```

录制：`ZLM_TARGET=oracle ZLM_RECORD=1 go test -run TestEnv_example ./conformance/...`

## api-diff（接口差分）

给一个官方版地址和一个 Go 版地址，把官方 `getApiList` 列出的 74 个 HTTP 接口各发一组固定的请求，比较两边的响应：状态行和响应体逐字节比，响应头按上面“头的口径”比（头名不分大小写、不比先后顺序，值逐字比）。用例不手写，由规格表生成，所以接口增减、参数变化时只改规格表。

| 位置 | 作用 |
|------|------|
| `tools/apidiff` | 库：从上游 `WebApi.cpp` 提取参数草稿、校验规格表、生成用例矩阵、把 `go test -json` 的输出整理成报告；自带单元测试 |
| `tools/apidiff/cmd/apidiff` | 命令行，子命令 `extract`、`check`、`gen`、`fmt`、`report` |
| `testdata/apidiff/params.json` | 规格表：每个接口的参数、类型、样例值、要不要 secret、会改什么状态、不能发的请求、响应里随机值用哪个规则集 |
| `testdata/apidiff/owners.json` | 负责表：每个接口在 Go 版里的进度（已实现、待实现、永不实现）和负责的卡 |
| `conformance/apidiff_test.go`、`conformance/apidiff_rules.go` | 对照测试 `TestAPIDiff` 和随机值的规则集 |
| `testdata/golden/apidiff/` | 官方版金样，一个叶子一个文件；叶子是“一个接口在一个范围里的全部用例”，名字形如 `TestAPIDiff/readonly/getMediaList` |

### 用例矩阵

每个接口按下面的类别生成用例（没有对应参数的类别不生成，比如没有数字参数就没有“类型错”）。用例名写成“类别/细节”，同时写进差异标题和金样的 `note`：

| 类别 | 用例名 | 内容 |
|------|--------|------|
| 鉴权 | `auth/no_secret`、`auth/empty_secret`、`auth/wrong_secret`、`auth/url_overrides_body` | 不带、空、错的 secret；查询串里的 secret 盖过请求体里的 secret |
| 传参方式 | `style/get`、`style/form`、`style/json`、`style/json_broken`、`style/text_plain` | GET 查询串、POST 表单、POST JSON、残缺 JSON、`text/plain`；体是原始 SDP 的接口（`webrtc`、`whip`、`whep`）改为 `get`、`post`、`post_sdp`、`post_empty`、`post_json` |
| 路径 | `path/upper` | 路径写成大写 |
| 缺参 | `missing/<参数>`、`empty/<参数>` | 每个必填参数各两例：不带、给空串 |
| 类型错 | `type/<参数>` | 数字、布尔参数给乱码 |
| 取值边界 | `value/special`、`value/long`、`value/negative`、`value/zero`、`value/overflow` | 中文与特殊字符、超长、负数、零、超出 64 位整数 |
| 重复 | `repeat/normal` | 同一个正常请求再发一次 |
| 补充 | `extra/<名字>` | 规格表里手写的接口特有用例 |

- 每个接口至少 6 条用例（`tools/apidiff` 的 `TestCommitted_everyAPIHasEnoughCases` 把关）。
- 用例分两个范围：`readonly`（不会改服务状态）和 `mutating`（会执行处理体并改状态，规格表的 `mutates` 写明改什么）。外部服务上 `mutating` 要 `ZLM_ALLOW_MUTATE=1` 才发，自己启动的服务不受限制。
- 规格表里的 `unsafe` 表示这个接口不能发会执行处理体的请求，只保留鉴权、缺参、残缺 JSON 这类被拒绝的请求。现在有三个：`restartServer`（官方版会让进程退出）、`downloadBin`（响应是整个可执行文件）、`addWebrtcRoomKeeper`（官方版第一次登记一个新的 `server_host` 加 `server_port` 组合时一直不回包，同一组合第二次才立刻回成功；测试台遇到不回包的请求会中止用例）。
- 规格表里的 `skip` 去掉个别实测会挂起的用例，原因写在 `skip` 里；名字必须真实存在，防止规格过期。

### 日常用法

```bash
# 接口列表或参数变了：从上游源码提取草稿，再把差别手工并进规格表
go run ./tools/apidiff/cmd/apidiff extract -baseline testdata/golden/conformance/TestEnv_getApiList.json -out tmp/apidiff-draft.json

# 规格表对不对：和上游源码、官方 getApiList 核对，接口数必须是 74
go run ./tools/apidiff/cmd/apidiff check

# 看某个接口会发哪些请求
go run ./tools/apidiff/cmd/apidiff gen -api getMediaList

# 规格表和负责表改完后统一格式；提交前用 -check
go run ./tools/apidiff/cmd/apidiff fmt -check

# 官方版和 Go 版各自已经在运行：直接比较，结果整理成报告
ZLM_TARGET=dual ZLM_ALLOW_MUTATE=1 \
  ZLM_ORACLE_ADDR=127.0.0.1:8080 ZLM_ORACLE_SECRET=xxx \
  ZLM_GO_ADDR=127.0.0.1:9080 ZLM_GO_SECRET=yyy \
  go test ./conformance -run '^TestAPIDiff$' -count=1 -json -timeout 40m > tmp/apidiff.json
go run ./tools/apidiff/cmd/apidiff report -in tmp/apidiff.json -out tmp/apidiff.md
```

- `report` 把结果写成 Markdown：汇总、“已实现接口的差异”（接口、范围、摘要和完整差异文字）、“未实现接口的待办”（接口、负责卡、去掉标记的条件）、永不实现和其他跳过。有差异时加 `-fail-on-diff` 以退出码 1 结束。
- dual 的差异里，“期望”是官方版，“实际”是 Go 版，标题带用例名，两边的响应并排列出。
- 两台服务要用刚启动、状态一致的实例：同一个接口的用例按固定顺序在同一台服务上连续发，前面的用例改了状态（建了流、登记了代理）会影响后面的响应；多个叶子之间也共用同一台服务，状态会累积。所以日常比较用 `dual`（两边累积的状态一样），不要拿 `attach` 去对着在隔离环境里录的金样比。
- `webrtc`、`whep` 等接口官方版要等 15 秒才回“流不存在”，这些叶子每条请求都慢，全部跑完需要十几分钟。

### 没有覆盖的内容

用例都是静态的一条请求，下面这些要靠各接口卡自己的黑盒用例：

- 带着上一次响应里的 cookie 再请求（`ZLM_UNLOGIN` 复用、`ZLM_LOGINED` 登录放行）：需要把上一条响应的内容放进下一条请求。
- 有真实媒体流时的响应：这里的“正常请求”都是对不存在的流发的，响应是“流不存在”“没有找到”这一类。
- 官方版不回包或要等很久才回包的请求：`addWebrtcRoomKeeper` 的首次登记、`searchOnvifDevice` 的负数超时，已在规格表里去掉。

### 金样与 Go 版的运行方式

```bash
# 录制（自己启动官方版容器，最多同时 4 个叶子并行，每个叶子一台全新的服务）
ZLM_TARGET=oracle ZLM_RECORD=1 go test ./conformance -run '^TestAPIDiff$' -count=1 -timeout 90m

# 比对官方版 / 自己启动 Go 版
ZLM_TARGET=oracle go test ./conformance -run '^TestAPIDiff$' -count=1 -timeout 90m
ZLM_TARGET=go go test ./conformance -run '^TestAPIDiff$' -count=1 -v
```

- 金样连录 3 次，第 2、3 次之后 `git status --porcelain testdata/golden/apidiff` 没有变化才算稳定。
- `ZLM_TARGET=go` 时按负责表分流：`pending` 的接口 `Skip`，原因写成 `Go 版待实现 (ZLM-N): …`；`never` 的接口 `Skip`，原因写成 `Go 版永不实现: …`；`done` 的接口对着金样比对。
- 外部 Go 版（`attach`、`dual`）先探测：对 Go 版地址发一个不带 secret 的 `GET <接口路径>`，响应是占位文字 `go-zlm: not implemented yet` 且负责表标了待实现，就按待实现跳过；响应是占位文字而负责表标了已实现，用例失败并写明“登记过期”；连不上 Go 版也失败。
- 实现一个接口的卡，要把 `owners.json` 里这个接口的 `pending` 字段删掉（接口就变成已实现），并让这个接口的全部用例对官方版一致。`TestAPIDiffOwners` 核对负责表与 Go 版的实际响应是否一致。

### 响应里的随机值

按“接口的规格表 `rules` 字段”套用命名规则集，规则都是 `Optional`（有这个值才校验、替换）：

| 规则集 | 抹掉的内容 |
|--------|------------|
| `login_cookie` | 响应体里的 `cookie` 字段和 `Set-Cookie` 头里的随机 cookie、过期时间 |
| `rtp_port` | `openRtpServer` 返回的端口 |
| `server_config` | `getServerConfig` 里的端口号、`mediaServerId`、回显的 `hook.on_server_started` 里的 host:port（路径部分仍逐字比对）和由此变化的 `Content-Length` |
| `statistic` | `getStatistic` 的计数 |
| `threads_load` | `getThreadsLoad`、`getWorkThreadsLoad` 的延迟、负载、句柄数 |
| `webrtc_location` | `whip`、`whep` 响应 `Location` 头里的主机、id、token |

- 鉴权失败（-100）的响应一定带随机 cookie 和 `Set-Cookie`，规则不可省；通过鉴权的请求，只有处理体正常结束或抛出鉴权类异常时才带 `Set-Cookie`，因缺参、取值非法被拒绝的（-300、-400）不带，所以这类用例的 `Set-Cookie` 规则是可选的。依据是上游 `WebApi.cpp` 的 `check_secret` 和实测。
- 新增规则集：在 `conformance/apidiff_rules.go` 的 `apiDiffRuleSets` 里登记名字，再在规格表对应接口的 `rules` 里写上；用到的新规则同样要写 `Reason`。

### 工具自检

`conformance/apidiff_self_test.go` 在测试进程里起假服务，再用子进程跑 `TestAPIDiff` 的一个叶子，证明工具本身可信：

- `TestAPIDiffSelf_zeroDiffOnIdenticalServers`：两台一样的服务，零差异。
- `TestAPIDiffSelf_detectsTamperedField`：改动一个字段，叶子失败，差异里带用例名，官方版和 Go 版的值并排列出。
- `TestAPIDiffSelf_pendingOnPlaceholder`：Go 版返回占位响应，叶子按待实现跳过。
- `TestAPIDiffSelf_unreachableGoSide`：连不上 Go 版，叶子失败并写明地址。

另有 `tools/apidiff` 的单元测试（提取、规格校验、用例生成、报告、与上游源码核对）和 `conformance/apidiff_unit_test.go`（驱动的判断逻辑）。

## 覆盖矩阵

每张功能卡开工前，在研发方案评论里写覆盖矩阵（规则见 `AGENTS.md` 第 5 节第 10 条）：行是功能点，列是用例类别，每格写用例名，或写「不适用：原因」。示意（`getMediaList` 的一行）：

| 功能点 | 正常 | 缺必填 | 非法值 | 鉴权 | 重复与幂等 | 状态变化 | 并发 | 对端异常 | 官方对照 |
|--------|------|--------|--------|------|------------|----------|------|----------|----------|
| 按 `schema` 过滤 | `TestMediaList_Schema` | 不适用：参数可选 | `TestMediaList_BadSchema` | `TestMediaList_Secret` | 不适用：只读接口 | `TestMediaList_AfterClose` | `TestMediaList_Parallel` | 不适用：纯 HTTP 请求 | 全部用例对两边各跑一遍 |

要点：

- 格子写不出用例名，就是缺用例；写「不适用」必须说明原因，审查会逐格核对。
- 矩阵里的用例名必须能在代码里找到；矩阵和代码对不上的，退回。
- 接口很多的卡，先写生成用例的辅助代码（表驱动），再填矩阵，不要手写几十个雷同用例。
- 媒体类功能再加一张「推流协议 × 播放协议 × 编码」的矩阵（`AGENTS.md` 第 5 节第 11 条），格子的判据是 ffprobe 解析后的轨道、帧和时间戳比较。

## 覆盖率

交付评论里贴语句覆盖率（规则见 `AGENTS.md` 第 5 节第 12 条）。单元测试、进程测试和黑盒测试各出一份，合并后看总数。在仓库根目录一步完成：

```bash
go run ./tools/covmerge/cmd/covmerge
```

它依次做五件事：清空 `tmp/cov/{unit,proc,bb,all}`；跑单元测试（`go test -cover -covermode=atomic -coverpkg=./cmd/...,./internal/...`，覆盖数据写进 `tmp/cov/unit`）；再跑 `internal/app` 进程测试（`GOCOVERDIR=tmp/cov/proc go test ./internal/app/...`，子进程 MediaServer 的覆盖写进 `tmp/cov/proc`，**不**与单元测试共用 `-test.gocoverdir`，避免两路落盘互相干扰）；跑黑盒用例（`ZLM_TARGET=go ZLM_COVER_DIR=tmp/cov/bb go test ./conformance/...`）；把三路数据合并并打印每个包的覆盖率和总覆盖率。只合并已有目录用 `-skip-run`，目录用 `-unit`、`-proc`、`-bb`、`-out` 改（会被清空的目录必须在 `tmp/` 下）。某个目录没有覆盖数据时打印“提醒”并只汇总其余部分，所有目录都没有就报错，不输出假数字。

### 黑盒覆盖率开关 `ZLM_COVER_DIR`

- 设置 `ZLM_COVER_DIR=目录`（建议绝对路径；相对路径以测试进程的工作目录为准）后，测试台用 `go build -cover -covermode=atomic` 构建 Go 版进程（文件名 `MediaServer-cover`），启动时设置 `GOCOVERDIR` 指向该目录，命令行用例（`c.CLI`）也一样。不设置时行为与平时完全一样：普通构建，直接强杀。
- 用例结束时先给进程发中断信号（SIGINT），等它**正常退出**，覆盖数据才会写出；超过 10 秒（`coverExitWait`）还没退出才强杀，所以 MediaServer 必须在收到 SIGINT 后从 `main` 返回或调用 `os.Exit`（入口卡负责实现）。被强杀的进程没有覆盖数据。
- **只在 Linux、macOS 收集**：Go 在 Windows 上不能给子进程发中断信号（`Process.Signal(os.Interrupt)` 不支持），改用 Ctrl+Break 要改进程创建方式、收益很小。Windows 上设了开关也不报错，仍然直接强杀，没有黑盒覆盖数据。
- 只有会启动 Go 版进程的用例才产生黑盒数据；`PendingGo` 跳过的用例不会启动进程，实现功能前黑盒这一份是空的。

### 手工分步（排查用）

```bash
mkdir -p tmp/cov/unit tmp/cov/proc tmp/cov/bb tmp/cov/all
go test -cover -covermode=atomic -coverpkg=./cmd/...,./internal/... ./cmd/... ./internal/... -args -test.gocoverdir=$PWD/tmp/cov/unit
GOCOVERDIR=$PWD/tmp/cov/proc go test -count=1 ./internal/app/...
ZLM_TARGET=go ZLM_COVER_DIR=$PWD/tmp/cov/bb go test -count=1 ./conformance/...
go tool covdata merge -i=tmp/cov/unit,tmp/cov/proc,tmp/cov/bb -o=tmp/cov/all
go tool covdata percent -i=tmp/cov/all
go tool covdata textfmt -i=tmp/cov/all -o=tmp/cov/all.txt
go tool cover -func=tmp/cov/all.txt
```

- `go tool cover -func` 输出里覆盖率为 `0.0%` 的函数，逐个在评论里说明：补用例，或写明为什么测不到（比如只有 Windows 才会走到的分支）。
- 新增的包合并后语句覆盖率低于 80% 的，同样逐个说明。80% 是底线，不是目标，也不能代替覆盖矩阵。
- `tmp/` 已被 `.gitignore` 忽略，做完清理。

## 媒体流比较（mediadiff）

`tools/mediadiff` 比较两路媒体流（官方版和 Go 版对同一份推流输出的拉流结果）的轨道参数和逐帧信息。流程：`capture` 用 ffmpeg 把直播流按 `-c copy` 抓成文件，`probe` 用 ffprobe 读成轨道和逐包信息，`mediadiff.Compare` 逐条给出差异。需要本机有 `ffmpeg`、`ffprobe`，缺失时相关测试 `Skip`。

命令行（退出码 0 没有差异，1 有差异，2 参数或运行出错）：

```bash
go run ./tools/mediadiff/cmd/mediadiff [开关] A.flv B.flv
# 常用开关：-only video|audio  -tol 2（时间戳容差，毫秒）  -dur-tol 5  -fps-tol 1
#          -inband（比较关键帧里是否带齐 SPS/PPS/VPS）  -sizes（比较帧大小）
#          -skip-a N -skip-b N（丢掉两边视频开头的帧，对齐起点）  -no-rebase  -allow-non-key-first
```

在代码里用：先 `capture.Run(ctx, capture.Source{URL: ..., Frames: 30, Output: "a.flv"})` 抓流（秒数 `Duration` 和帧数 `Frames` 二选一，输出格式按文件后缀推断，RTSP 固定走 TCP），再 `probe.Run` 读文件，最后 `mediadiff.Compare(a, b, opt)`。`Report.String()` 逐行列出差异。

比较规则与取舍：

- 所有容差默认 0（严格相等），要放宽必须显式写在 `Options` 里并写明原因。时间戳在 ffprobe 里是秒，统一四舍五入成毫秒后比较，容差边界上算通过。
- 默认把每一边的时间戳平移到以 0 开始（用各轨首包里最小的那个时间做偏移，音视频之间的相对时间差保留），因为两次拉流的起点不同。`-no-rebase` 关掉。
- 两边帧数不同时，后面的帧会整体错位，只报第一处有差异的帧，不把后面每一帧都报一遍。
- 帧大小默认不比（编码器参数不同时大小本来就会不同），`-sizes` 打开。
- 参数集检查（`-inband`）只比“两边都是关键帧”的帧：FLV、RTMP 把 SPS/PPS 放在序列头里，包内不带，TS 每个关键帧前都带，所以只在同协议之间比较才有意义。
- 帧序号从 1 起，丢帧（`-skip-*`）只作用于视频轨。

在官方版上的实测（`ZLM_TARGET=oracle go test ./tools/mediadiff -run TestOracle -v`，H.264 + AAC，15 帧每秒，每秒一个关键帧，每次抓 30 帧，连跑 3 次结果一致）：

| 比较 | 容差 | 结果 |
|------|------|------|
| HTTP-FLV 连抓两次（视频） | 全部 0 | 没有差异 |
| HTTP-FLV 与 RTMP（视频、音频） | 全部 0 | 没有差异 |
| HTTP-FLV 与 HTTP-TS（视频） | 时间戳 2 毫秒、时长 5 毫秒 | 没有差异（不放宽时总时长相差 1 毫秒，是 TS 的 90kHz 时间基换算毫秒的舍入） |
| HTTP-TS 连抓两次，关键帧带 SPS/PPS | 全部 0 | 没有差异 |
| HTTP-FLV 与 HLS、HTTP-fMP4、RTSP（只比视频轨参数） | 总时长不比 | 没有差异（起点和封装不同，逐帧不比） |
| HTTP-FLV 与 HTTP-TS（音频） | — | 音频包数相差几个（封装不同），只记录不断言 |

用 Go 版对比官方版时，建议先用上表的容差（时间戳 2 毫秒、时长 5 毫秒）跑同协议比较，再逐项收紧或按实测放宽。

### MP4 文件摘要（probe 的盒子摘要）与 FLV 改写（flvpatch）

录制和 fMP4 的对照不比较直播流，而是比较录出来的文件。`tools/mediadiff/probe` 里有三层读法：

- `ReadBoxes(path)`：按文件顺序列出盒子路径和大小（容器盒子展开），看 `moov` 在 `mdat` 前还是后；`ReadFileType(path)` 读 `ftyp`。
- `ReadConfigBoxes(path)`：读出所有 `avcC`、`hvcC`、`esds` 盒子的载荷（十六进制，带盒子路径）。ffprobe 看不出的字节（avcC 末尾的档次扩展、hvcC 的位深和色度格式、esds 里 AAC 配置的长度）靠它逐字节比较；纯 G711 这类没有配置盒子的文件返回空列表。
- `Summarize(ctx, path)`：把以上结果加上 ffprobe 读出的轨道、逐包信息（时间戳、大小、关键帧）和总时长合成一份 `FileSummary`，官方版录出的文件存成金样（`testdata/golden/media/mp4write/*.json`），Go 版写出的文件用同样方式摘要后逐项比较。字段 `Configs` 就是 `ReadConfigBoxes` 的结果。

`tools/mediadiff/flvpatch` 改写 FLV 文件里 AAC 序列头（AudioSpecificConfig）的字节，用来构造「推流端送来各种长度、各种内容的 AAC 配置」的对照实验输入：

```go
raw, _ := os.ReadFile("in.flv")
old, err := flvpatch.ReadAACConfig(raw)            // 读出第一个 AAC 序列头里的配置（返回副本）
out, err := flvpatch.ReplaceAACConfig(raw, cfg)    // 换成任意长度的配置，同步改标签长度和 PreviousTagSize
for _, v := range flvpatch.AACConfigVariants() {}  // 对照实验用的全部变体（len2、len5、sbr4 等）
```

文件不是 FLV、没有 AAC 序列头、标签长度越界、序列头后面的 PreviousTagSize 被截断时返回错误，不 panic，也不修改输入。实际用法见 `conformance/mp4write_test.go` 的 `TestMP4Write_aacConfig`：把变体推给官方版录 MP4，用 `ReadConfigBoxes` 的结果当金样。

## 金样审查要点

- 看 `note`、每条规则的 `Reason`。
- 无随机 secret/cookie/端口字面量（应为 `{{变量}}` 或 `<ignored:tag>`）。
- `{{变量}}` 均在变量表内；amd64 版本串逐字比对（不做 buildTime 规范化）。
- 随时间变化的值（`Set-Cookie` 的过期时间、`Date`）必须被规则抹成占位符，否则连录 3 次不会一致。

## 常见问题

- **Docker 忙/端口冲突**：测试台用端口锁与唯一容器名；只清理带 `go-zlm-conformance=1` 标签的容器。
- **arm64 本机**：oracle 默认跑 amd64 镜像（Docker 转译），一个带服务的用例连容器启动约 4 到 6 秒；全部用例约 30 秒。
- **Go 版全绿**：还没实现的用例用 PendingGo 标记，`go test ./conformance/...` 仍应通过。
- **`--help` 的退出码和 `-t` 默认值**：官方版 `--help` 以退出码 255 结束（上游捕获异常后 `return -1`），`-v` 是 0。`-t` 的默认值是机器的逻辑 CPU 数（官方版跑在 Docker 虚拟机里，Go 版跑在宿主机上），所以用例用 `helpThreadsRules()` 把它规范化成 `<ignored:threads>`，只验证为数字加对齐空格；这一列其余各行的对齐仍逐字比对。
- **体里被忽略的数值会让 `Content-Length` 变化**：`getThreadsLoad`、`getStatistic` 的数值位数随机器忙闲变化（`delay` 从 0 变成 12 就多两个字节），所以这两个用例的 `Content-Length` 只验证为数字（`ignoredNumberBodyLengthRule`），体的其余字节仍逐字比对。新增带“忽略数值”的用例时要想一下这一点；改规则后用下面的方法验证，不要只在空闲机器上跑一次。
- **在 CPU 繁忙时验证不抖动**：`for i in $(seq 14); do (yes >/dev/null &); done`，再对官方版把全部用例比对几次，最后 `pkill -x yes`。不要用并行很多个 `go test` 的办法加压，本机的临时端口会被耗尽（`can't assign requested address`），那是压力方法的问题，不是用例的问题。
- **Hook 接收器的监听地址**：对官方版监听所有网卡（容器经 `host.docker.internal` 访问）；对 Go 版只监听 `127.0.0.1`。不这样做的话，macOS 上本机别的回环监听可能拿到同一个端口号，发给接收器的 Hook 会被它截走，表现成“等 Hook 超时、收到 0 次”这种偶发失败。
- **Hook 的 `Content-Length`**：Hook 体里含回调地址，官方版是 `host.docker.internal`，Go 版是 `127.0.0.1`，字节数不同，所以这个头只验证“存在且是数字”，体本身逐字比对。

## 残留容器清理

```bash
docker ps -a --filter label=go-zlm-conformance=1
# 本进程异常退出时 TestMain 会清理；也可手工 docker rm
```

## 仓库规则自动检查（repoguard）

`go test ./...` 会自动跑 `tools/repoguard`，把 `AGENTS.md` 里能用机器判断的规则变成测试，违规直接变红：

- 全仓 `.go` 文件（含 `_test.go`，不含 `testdata/`、`tmp/`、`.git`）逐个过 `tools/lintfuncs`：函数要有含中文的注释；函数体不超过 40 行（注释里写 `允许超长：<原因>` 放行）；不能把调用结果的最后一个返回值赋给 `_`（行尾写 `// 尽力清理：<原因>` 放行）。
- `docs/` 文档和 Go 注释里不得出现 `AGENTS.md` 第 8 节禁用的口径。
- 仓库里不能有 `NOTICE` 文件。
- 三平台交叉编译（`TestRepo_crossBuild`）：以 `CGO_ENABLED=0` 分别为 `linux/amd64`、`linux/arm64`、`windows/amd64`、`darwin/arm64`、`darwin/amd64` 编译仓库里每个含 Go 文件的一级目录（跳过 `tmp/`、`testdata/`、`.git` 和隐藏目录），任何一个目标编不过就变红，问题行原样报出。这样「本机 macOS 能编译、Linux 编不过」会在 `go test ./...` 里直接暴露。各目标并行构建，缓存热的时候约 5 秒，第一次要按目标平台重新编译依赖，会慢几分钟；它只保证能编译，不运行测试。单独跑：`go test ./tools/repoguard -run TestRepo_crossBuild -count=1`。

手工单独跑 lint：`go run ./tools/lintfuncs/cmd/lintfuncs <目录或文件>`，输出 `文件:行 规则 说明`，有违规时退出码为 1。这些检查只报告，不自动修复。

### 单独检查 README 与 CHANGELOG

只改根目录的 `README.md` 或 `LICENSE` 时，推送和拉取请求不会触发 CI。常规测试不读取 README、CHANGELOG 或 LICENSE。修改功能清单时，运行 `go test -tags doccheck -count=1 -run '^TestRepo_(readme|roadmap)' ./tools/repoguard` 检查以下内容。

- README 与 CHANGELOG 不得出现项目禁用的口径。
- CHANGELOG 功能清单：每行格式固定，编号唯一，总数 333 项（清单增减时同步改 `tools/repoguard/readme_test.go` 里的 `wantReadmeItems`），每个 `[x]` 的测试路径必须存在。
- `docs/roadmap.md`：每个清单编号恰好落在 M0–M6、M8 其中一个里程碑；M7 是验收行，不拥有编号；编号列里括号（全角或半角）包住的说明文字不算编号。
- `docs/roadmap.md` 的「当前进度」小节：进度表里 M0–M6、M8 和合计每一行的「已勾 / 总数」、「已勾 X / Y」一句、「★ 的项为 A / B」一句，都要和 CHANGELOG 清单实际勾选数一致（`TestRepo_roadmapProgress`）。CHANGELOG 勾选一项后，要在同一个提交里把这几处数字一起改掉，否则变红；不一致时报「M0 路线图写 58 / 70，CHANGELOG 实际 67 / 69」这样能直接照着改的话。

### FFmpeg 拉流接口的退出码对照

`TestAPIDiff/mutating/addFFmpegSource` 会触发连接被拒绝、文件名过长等系统错误。FFmpeg 把系统错误号带进退出码，macOS 与 Linux 的错误号不同。这个用例在 Go 目标下把当前工作区的 MediaServer 交叉编译成 Linux 程序，复制到固定官方镜像内的独立路径后启动。两端使用同一套 FFmpeg，对比原始退出码。缺少 Docker 时按上面的规则报告跳过，验收请设置 `ZLM_REQUIRE_DOCKER=1`。这一个容器内的进程不写宿主机的覆盖率目录。

`TestFFmpegSource_` 系列用例在 Go 目标下仍启动本机服务。需要真实进程的场景用 PATH 里的 FFmpeg，列表里的命令按实际安装路径校验。成功增查删用例使用合成视频和空输出，验证进程及接口，不证明本机 RTMP 接收或录制。

<details>
<summary>五组真实转推的复跑步骤（macOS、Bash、Docker、jq、curl、openssl、trash）</summary>

在仓库根目录用 Bash 运行下面的命令。脚本在 Docker 默认桥接网络里启动独立的官方接收端，循环播放本地生成的 MP4 作为 RTSP、HTTP-FLV 和 HLS 输入，依次验证官方和 Go 两个发送端。每端的前四组把 MP4、RTSP、HTTP-FLV、HLS 转到 RTMP，最后一组用自定义命令把 MP4 转到 RTSP。每组都要求接收端注册成功、ffprobe 得到 AAC 44100 Hz 和 H.264 256×144、删除成功、任务表清空、接收端注销。每端应打印五组轨道并以 0 退出。脚本结束时停止测试容器，把本次创建的临时目录移到废纸篓。

这组命令验证外部转推，不覆盖 Go 服务本机的推流入口和录制文件。注册表与录制请求单独运行 `go test -race -count=1 ./internal/webapi -run '^TestSourceRegistry'`，其中 HLS 用例检查实际创建的录制器，缺少 MP4 输出工厂时检查录制状态仍为假。

```bash
set -eo pipefail
mkdir -p "$PWD/tmp"
lab=$(mktemp -d "$PWD/tmp/ffmpeg-receiver.XXXXXX")
image=zlmediakit/zlmediakit@sha256:40559c9d9c6c46407dab6dca40f5a7bd17a125e3a59e2eef9b991e64a45f47fb
arch=$(go env GOHOSTARCH)
token=$(openssl rand -hex 16)
ids=()
# 只停止这次启动的容器，避免干扰其他并行测试。
cleanup_receiver() {
  for id in "${ids[@]}"; do docker stop -t 2 "$id" >/dev/null; done
  trash "$lab"
}
trap cleanup_receiver EXIT
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -o "$lab/GoLinux" ./cmd/MediaServer
run=(docker run --rm --platform "linux/$arch")
"${run[@]}" -v "$lab:/lab" "$image" ffmpeg -loglevel error -f lavfi -i testsrc2=size=256x144:rate=25 \
  -f lavfi -i sine=sample_rate=44100 -t 25 -c:v libx264 -g 25 -c:a aac /lab/source.mp4
cat > "$lab/config.ini" <<INI
[api]
secret=$token
[http]
port=8090
sslport=0
[rtmp]
port=1935
[rtsp]
port=8554
[protocol]
enable_hls=1
[hls]
segDur=1
[ffmpeg]
bin=/usr/bin/ffmpeg
rtspcmd=%s -re -i %s -c copy -f rtsp -rtsp_transport tcp %s
INI
# 每个实例单独复制配置，防止启动时改写同一个文件。
start_receiver_test() {
  id=$("${run[@]}" -d -p 127.0.0.1::8090 -v "$lab:/lab:ro" "$image" sh -c \
    'cp /lab/config.ini /tmp/receiver.ini && exec "$1" -c /tmp/receiver.ini -t 4 -l 2' sh "$1")
  ids+=("$id")
  base="http://$(docker port "$id" 8090/tcp)/index/api"
  curl -fsS --retry 10 --retry-connrefused --retry-delay 1 "$base/listFFmpegSource?secret=$token" | jq -e '.code==0' >/dev/null
}
# 等待源流就绪或删除事件，超时直接失败。
wait_for_source() {
  for n in {1..60}; do
    if curl -fsS "$origin/getMediaInfo?secret=$token&schema=$1&vhost=__defaultVhost__&app=live&stream=$2" | jq -e "$3" >/dev/null; then return; fi
    sleep 0.2
  done
  return 1
}
start_receiver_test ./MediaServer
receiver=$id
origin=$base
ip=$(docker inspect -f '{{.NetworkSettings.Networks.bridge.IPAddress}}' "$receiver")
docker exec -d "$receiver" ffmpeg -re -stream_loop -1 -i /lab/source.mp4 -c copy -f flv rtmp://127.0.0.1/live/feed
wait_for_source rtmp feed '.isRecordingHLS==true'
for binary in ./MediaServer /lab/GoLinux; do
  start_receiver_test "$binary"
  for name in mp4 rtsp flv hls rtspout; do
    src=/lab/source.mp4 proto=rtmp cmd=ffmpeg.cmd dst="rtmp://$ip/live/$name" opts=()
    case "$name" in
      rtsp) src="rtsp://$ip:8554/live/feed" ;;
      flv) src="http://$ip:8090/live/feed.live.flv" ;;
      hls) src="http://$ip:8090/live/feed/hls.m3u8" ;;
      rtspout) proto=rtsp cmd=ffmpeg.rtspcmd dst="rtsp://$ip:8554/live/$name" opts=(-rtsp_transport tcp) ;;
    esac
    key=$(curl -fsSG "$base/addFFmpegSource?secret=$token" --data-urlencode "src_url=$src" \
      --data-urlencode "dst_url=$dst" -d timeout_ms=2200 -d "ffmpeg_cmd_key=$cmd" | jq -er '.data.key')
    wait_for_source "$proto" "$name" '.code==0'
    tracks=$(docker exec "$receiver" ffprobe -v error -analyzeduration 1000000 "${opts[@]}" \
      -show_entries stream=codec_name,width,height,sample_rate -of csv "$dst" | sort)
    printf '%s %s\n%s\n' "$binary" "$name" "$tracks"
    test "$tracks" = $'stream,aac,44100\nstream,h264,256,144'
    curl -fsS "$base/delFFmpegSource?secret=$token&key=$key" | jq -e '.data.flag==true' >/dev/null
    curl -fsS "$base/listFFmpegSource?secret=$token" | jq -e '.=={"code":0}' >/dev/null
    wait_for_source "$proto" "$name" '.code==-500'
  done
done
```

</details>

### 在 macOS、Windows 上验证 Linux 下的真实行为

交叉编译通过只说明能编译。套接字选项、文件系统这类依赖操作系统的行为，要把某个包的测试编成 Linux 测试二进制，放进 Docker 的 Linux 容器里运行（Apple 芯片的 Docker 里 `linux/arm64` 是原生运行，`linux/amd64` 靠模拟，二进制是静态的，任何 Linux 镜像都能跑）：

```bash
# 以 internal/netx 为例：编出 linux/arm64 的测试二进制
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go test -c -o tmp/netx.arm64 ./internal/netx
# 把仓库按相同路径只读挂进容器（有的测试按编译时的源码路径找金样），在包目录里运行
docker run --rm --mount type=bind,source="$PWD",target="$PWD",readonly -w "$PWD/internal/netx" \
  ubuntu:24.04 "$PWD/tmp/netx.arm64" -test.count=1
```

挂载要用 `--mount type=bind,source=X,target=X`；在 Docker Desktop（macOS）上，`-v X:X` 把宿主路径挂到容器里的同一路径，容器里看不到仓库内容。容器里不能加 `-race`（交叉编译开竞态检测需要 CGO），竞态检查仍在本机跑。

## 媒体轨道（`internal/media`）的对照

轨道模型（编码名表、H.264/H.265/AAC 参数解析、统计、轨道 Factory）有两类官方版证据：

| 证据 | 位置 | Go 测试 |
|------|------|---------|
| 模块探针金样：编码名表、`getAVCInfo`、`getHEVCInfo`、AAC 配置读写、`FrameDispatcher` 统计 | `tools/probes/media/native/{codec,avc,hevc,aac,stats}.cpp` → `testdata/golden/probes/media_{codec,avc,hevc,aac,stats}.json` | `internal/media/{codec,h264,h265,aac,stats}_test.go` 逐条回放 |
| 黑盒金样：官方版收到 RTMP 推流后 `getMediaInfo` 报告的轨道（H264、H265、AAC、PCMA、PCMU） | `conformance/media_tracks_test.go` → `testdata/golden/conformance/TestMedia_trackInfo.json` | `internal/media/track_oracle_test.go` 用 `testdata/media` 里同参数的素材算出 `Info()`，和金样逐字段比 |

- 探针录制：`tools/probes/record.sh media <组>`（组名 `codec`、`avc`、`hevc`、`aac`、`stats`），连跑 3 次一致才写入。探针里的上游断言会让进程退出，所以探针用 try/catch 记录「是否抛异常」，Go 版对应返回 `ErrAACAssert`。
- 黑盒录制：`ZLM_TARGET=oracle ZLM_RECORD=1 go test -run TestMedia_trackInfo ./conformance`。它需要本机有 `ffmpeg`；Go 版的 `TestMedia_trackInfo` 在实现 `getMediaInfo` 的卡完成前用 `PendingGo` 跳过。
- 用 `getMediaInfo` 而不是 `getMediaList`：上游只在请求恰好落在流所属线程时才给 `getMediaList` 的轨道加 `loss`，金样会时有时无；`getMediaInfo` 总在流所属线程里生成，稳定。
- 随运行变化的字段（帧数、时长、关键帧数、GOP 大小与间隔、字节数、连接信息）在用例里用带原因的规则列出；编码、宽高、帧率、采样率、声道、位深、就绪状态不放宽。
- `testdata/media` 里的裸码流素材由 `testdata/media/README.md` 里的命令生成。

## HTTP 服务核心（`internal/httpx`）的对照

HTTP 核心（方法分发、响应头与响应行、长连接、404 页、WebSocket 握手判断、URL 与表单参数解析）有三类官方版证据：

| 证据 | 位置 | Go 测试 |
|------|------|---------|
| 模块探针金样：`Parser::parseArgs`、`strCoding` 的四个编码、解码函数、`HttpConst::getHttpStatusMessage` | `tools/probes/http/native/{args,status}.cpp` → `testdata/golden/probes/http_{args,status}.json` | `internal/httpx/{args,status}_test.go` 逐条回放（约 5800 条参数、编码用例，-3 到 600 加极端值的状态文字） |
| 黑盒金样：官方版对各种请求的完整响应（404 页、HEAD/POST/PUT/DELETE、405、501/400、`Connection: close`、HTTP/1.0、`Expect: 100-continue`、同一连接 102 个请求、WebSocket 握手判断） | `conformance/scenarios/http.go`（用例代码）→ `testdata/golden/conformance/TestHTTP_*.json`、`TestWS_*.json` | 见下 |
| 比对口径：金样里写的就是官方版的真实输出，Go 版的响应逐项和它一致 | — | — |

**一份用例两处使用**：用例代码只写一遍（`conformance/scenarios`），`conformance/http_test.go` 里每个 `TestHTTP_*`、`TestWS_*` 调 `scenarios.Run` 对整个 MediaServer 跑（官方版录制、Go 版比对）；`internal/httpx/server_test.go` 的 `TestScenariosReplayOfficialGoldens` 用 `harness.NewCaseWithServer` 把同一批用例对进程内的核心回放，读的是同一份金样。MediaServer 入口（ZLM-55）启动 HTTP 服务之前，黑盒的 Go 版标记为 `PendingGo`（卡号 ZLM-55），进程内回放就是 Go 版的证据。

- 新增用例：在 `scenarios.All()` 里加一项，在 `conformance/http_test.go` 里加同名测试函数（`TestEveryScenarioHasBlackBoxEntryAndGolden` 会检查入口和金样都在），官方版录制 3 次一致后才提交金样：`ZLM_TARGET=oracle ZLM_RECORD=1 go test ./conformance -run '^TestHTTP_名字$' -timeout 60m`。
- `harness.NewCaseWithServer(t, opts, harness.NewInProcessServer(port, secret))`：只回放，永远和金样比对，不读 `ZLM_TARGET`、`ZLM_RECORD`。
- `Case.HTTPOnUnrecorded` 在长连接上发请求但不记观测，用于“同一连接连发 102 个请求，只记第 1 个和最后 1 个”。
- 探针录制：`tools/probes/record.sh http args`、`tools/probes/record.sh http status`，连跑 3 次一致才写入。
- 已知差异不放宽断言：`knownDifferences`（`server_test.go`）显式列出回放时跳过的用例和原因，每条都在 `docs/deviations.md` 登记，并有专门用例断言 Go 版的实际行为。
- 变异检查：Date 格式、Keep-Alive 的 max、405 是否关连接、404 页内容、POST 404 是否带内容、`+` 解码、`%FF` 的处理、HEAD 状态码，改坏任何一项，上面的用例都会变红。

## RTMP 协议层（`internal/rtmp`）的对照

RTMP 协议层（握手、分块、控制消息、AMF、connect/createStream/publish/play 等命令、超时）有三类官方版证据：

| 证据 | 位置 | Go 测试 |
|------|------|---------|
| 黑盒金样：官方版对各种原始报文序列的回复，共 362 个用例、8 组（握手 20、分块 47、控制消息 42、AMF 133、命令与推拉流 76、鉴权 33、超时 7、并发 4） | `conformance/scenarios/rtmp*.go`（用例代码）→ `testdata/golden/conformance/TestRTMP_{handshake,chunk,control,amf,session,auth,timeout,concurrent}.json` | `internal/rtmp/replay_test.go` 逐组回放，会话里的每个字节都要一致 |
| 上游门禁用例 `tests/test_amf.cpp`（TEST-002） | 输入数据和期望结果改写成 `internal/rtmp/amf_gate_test.go`；黑盒里对应 `AM/depth_*`、`AM/data_leading_numbers_*`、`AM/amf3_*` | 单元测试加金样回放 |
| 内部逻辑的单元测试：AMF、握手、分块、地址解析、信箱、会话收尾 | `internal/rtmp/*_test.go` | 同上 |

**一份用例两处使用**：用例代码只写一遍（`conformance/scenarios`）。`conformance/rtmp_test.go` 里每组调 `scenarios.RunRTMP`，对整个 MediaServer 跑（官方版录制，Go 版比对）；`internal/rtmp/replay_test.go` 用 `scenarios.ReplayRTMP` 和 `harness.NewInProcessServerWithPorts` 对进程内的 RTMP 服务回放同一批金样，读的是同一份金样。MediaServer 启动 RTMP 服务（ZLM-45 接入 `internal/rtmp` 与 `internal/rtmpmedia`）之后，黑盒的 Go 版全部通过。

- 客户端库 `conformance/scenarios/rtmpwire`：能发任意字节的 RTMP 客户端，握手（简单、复杂、坏摘要）、块头四种格式、1 到 3 字节的块流 ID、AMF0 与 AMF3 的各种写法和畸形写法都能手工构造，并把服务端的每条消息整理成金样里的观测。它自己有单元测试（`rtmpwire_test.go`），编码和解码各自按规范独立写，互相印证。
- 观测写法：每个用例是一份 `Case.Doc`，会话按阶段（`Drain` 一次一个阶段）记录服务端发来的消息和是否被断开；音视频只记头部和摘要，不把大块数据写进金样。服务端“应该保持连接”和“应该断开”都是断言的一部分。
- 随运行变化的内容（时间戳、连接 ID、随机填充）在用例里用带原因的规则列出，握手随机块只检查长度和结构，不放宽别的字段。
- 回放时的两个测试替身：`internal/rtmp/fake_test.go` 的 `fakeRegistry`（媒体源登记、接管、等流出现）和 `hookmodel_test.go` 的 `hookModel`（Hook 的外部表现，包括超时、非法应答）。它们按官方版的对外表现写成，是将来媒体源卡、Hook 卡实现接口时必须满足的行为，不是产品代码；换成真实实现之后同一批金样必须仍然通过。
- 重新录制：`ZLM_TARGET=oracle ZLM_RECORD=1 go test ./conformance -run '^TestRTMP_(handshake|chunk|control|amf|session|auth|timeout|concurrent)$' -timeout 60m`，每一组都要连录 3 次一致才能提交；鉴权组需要官方版容器能连回测试机上的 Hook 接收器（对官方版测试台会让接收器监听全部网卡）。
- 会话行为的补充单元测试在 `internal/rtmp/session_test.go`：同一连接重复 `publish`、推流权的保留与归还（异常断开保留、主动结束不保留）、默认元数据、推流前配置帧的补写顺序、播放连接发音视频包、流量统计的上报阈值、RTMPS 的会话类型。
- 覆盖率：`go test -race -count=1 -coverpkg=./internal/rtmp,./conformance/scenarios/rtmpwire -coverprofile=tmp/rtmp.cover ./internal/rtmp` 之后用 `go tool cover -func=tmp/rtmp.cover` 看逐函数覆盖率。回放 8 组加单元测试大约需要 90 秒（-race）。

## RTMP 服务端的进程和黑盒验证

- 执行 `ZLM_TARGET=go go test -count=1 -timeout 30m ./conformance -run 'TestRTMP_|TestMedia_|TestAPI_getSnap_rtmpSource'`。对官方版用相同的命令，把 `ZLM_TARGET` 设为 `oracle`，超时用 `40m`。整包实测超过了 Go 默认的 10 分钟，发布前 CI 的两种目标都使用 40 分钟超时。
- 也可以通过脚本 `tools/test_rtmp_parallel.sh` 将 44 个黑盒用例拆分为 A 组（协议互通与桥接类 18 项）、B 组（边缘分发与边界状态类 16 项）和 C 组（协议层报文与重试类 10 项）三组并行运行，无遗漏无重叠覆盖全部 44 项用例，可将单次整批黑盒测试耗时从约 19 分钟压缩至约 8~10 分钟，不降低覆盖、不放宽断言，端口互不冲突。
- 除上述协议层 8 组外，服务端还跑 5 组桥接、流不存在时的 Hook（`TestRTMP_notFound`）和同名争用（`TestRTMP_publishRace`）。几路先拿到 Publish.Start，再按指定顺序推送媒体，只有先登记的一路保留。重录争用用例用 `ZLM_TARGET=oracle ZLM_RECORD=1 go test -count=1 ./conformance -run '^TestRTMP_publishRace$'`，连续 3 次文件相同才能提交。
- `conformance/rtmp_runtime_test.go` 还有 5 组。用 `ZLM_TARGET=oracle go test -p 2 -count=1 -timeout 5m ./conformance -run '^TestRTMP_(sourceBytes|metadataFallback|hotFlow|hotTimeout|flowRetry)$'` 对照，Go 版把目标改成 `go`。前两组核对首批载荷、元数据重发和缺省元数据的字节数。后三组在真实连接上热改流量阈值、握手和保活时限，验证连接结束后 HTTP 500 仍能按 11 秒间隔重试。
- `TestRTMPSIdentity` 在进程里把 `getAllSession` 的类型和标识与 `getMediaInfo` 来源对应起来。只检查动态描述符的格式，`internal/netx` 的 `TestRawFDTLS` 另核对系统套接字、已关闭连接和内存管道。
- `go test -race -count=1 ./internal/app -run 'TestRTMP|TestUpstreamStartupScript'` 对 Go 版进程验证端口占用和 TLS 推流，依次用明文和 TLS 订阅，再逐个退出，核对人数 0、1、2、1、0，以及有观众时非强制关流失败。上游启动脚本只测试启动辅助逻辑，缺少 python3 会跳过该项。
- `go test -race -count=1 ./internal/rtmpmedia -run 'TestDirect|TestRegistry'` 检查实际轨道、首帧就绪、争用和退订。`go test -race -count=1 ./internal/rtmp ./internal/hook -run 'TestFlowReportThreshold|TestNonObject|TestNotificationCalls|TestWaitingCalls'` 检查双向流量阈值，以及通知和鉴权对非对象响应的不同处理。
- 原版 `tests/integration/rtmp_setdataframe.py`、`tests/integration/av1_rtmp_metadata.py` 都用 `python3 脚本路径 --server MediaServer路径` 运行。前者需要 librtmp，两者都依赖 HTTP-FLV，单独验证 RTMP 播放和 API 轨道不能代替原脚本验收。AV1 这里只验证 Enhanced RTMP 直通的序列头、帧和播放，其他协议转 RTMP、MP4 录制另测。

## RTSP 协议层（`internal/rtsp`）的对照

第一期覆盖 SDP 解析、SDP 到轨道的映射、请求分帧三块，证据都是“同一批输入，官方版录一份金样，Go 版读同一份输入和金样比对”：

| 证据 | 输入 | 官方版金样 | 录制测试 | Go 测试 |
|------|------|------------|----------|---------|
| SDP 解析与轨道映射（97 个样本） | `testdata/rtsp/sdp/*.sdp`，来源见 `testdata/rtsp/README.md` | `testdata/golden/rtsp/sdp/*.json`（ANNOUNCE、SETUP、RECORD 各步状态，以及 `getMediaInfo` 里的轨道） | `conformance/rtsp_sdp_test.go` 的 `TestRTSP_sdpTracks` | `internal/rtsp/sdp_golden_test.go` 的 `TestParseSDP_oracleGolden` |
| 请求分帧（63 个用例） | `testdata/rtsp/framing/*.json`（原始字节分块，`setup` 为真时先握手到能收交织帧） | `testdata/golden/rtsp/framing/*.json`（响应序列和连接是否被关闭） | `conformance/rtsp_framing_test.go` 的 `TestRTSP_framing` | `internal/rtsp/splitter_golden_test.go` 的 `TestSplitter_oracleGolden` |

- 客户端库 `conformance/scenarios/rtspwire`：原始 RTSP 客户端，不补任何字节（`Client`），按 ANNOUNCE、SETUP、RECORD 推流的 `Publisher`，以及分帧用例文件的加载（`LoadFramingCases`）。用例文件里每个字符按 Latin-1 转成一个字节，`n` 是重复次数，大块数据不用写进文件。它自己有单元测试（`rtspwire_test.go`，用进程内的假服务）。
- 分帧用例的观测写法：每写完一块数据（后面还有）等 150ms 看有没有响应，用来确认“数据不全时不回应”；写完最后一块等 500ms，再确认连接有没有被关。只用 OPTIONS 做探针，其他方法的语义归会话层。
- Go 侧的“会话模型”（`modelServer`）只实现和分帧相关的规则：OPTIONS 回 200 并回显 `CSeq`（`atoi` 取整），其余方法回 403 并断开，交织帧不回应，所以它证明的是分帧器切对了，不是 RTSP 服务端已经完成。服务端黑盒用例对 Go 版现在是 `PendingGo`（ZLM-31），实现服务端后去掉。
- 官方版自身不稳定的用例不收：`header_value_300k`（头恰好在 256KB 附近，结果取决于 TCP 读分段，同样的输入有时回 200、有时断开）、`unterminated_300k_then_request`（超限丢弃之后剩下多少没丢的数据取决于读分段，后面的请求有时 200、有时因前面残留的垃圾被回 403 并断开）、`bad_aac_config_not_hex`（用了没初始化的值）。256KB 以内的头（`header_value_200k`）和确定超限的输入（`unterminated_*`）是稳定的。
- 重新录制：`ZLM_TARGET=oracle ZLM_RECORD=1 go test ./conformance -run 'TestRTSP_(sdpTracks|framing)' -count=1`，分帧大约 50 秒；要连录 3 次金样一致才能提交。
- 评估 gortsplib 用的是一次性的差分程序（不进仓库），输入就是上面两批样本和金样，结论和数字写在 `docs/architecture.md` 的 ADR-022。

## 子进程与 getSnap 截图（`internal/ffmpeg`、`internal/snap`）的对照

getSnap（实时截图）和 deleteSnapDirectory（删除截图目录）涉及：截图缓存目录与 0 字节占位文件、过期和重新截图、失败一律回默认截图、超时终止子进程、命令行切分、子进程日志文件。官方版证据有三类：

| 证据 | 位置 | Go 测试 |
|------|------|---------|
| 模块探针金样：`parse_shell_like` 对 111 条命令行语料的切分结果和报错位置 | `tools/probes/process/native/shellparse.cpp` → `testdata/golden/probes/process_shellparse.json` | `internal/ffmpeg/shellparse_golden_test.go` 逐条回放 |
| 黑盒金样：官方版对 getSnap、deleteSnapDirectory 的完整表现（响应、截图目录、子进程日志、来源地址收到的请求），共 20 份 | `conformance/snap_*_test.go` → `testdata/golden/conformance/TestAPI_getSnap_*.json`、`TestAPI_deleteSnapDirectory_*.json` | 同一批用例对 Go 版运行，需要本机有 `ffmpeg` |
| 内部逻辑的单元测试 | `internal/ffmpeg/*_test.go`、`internal/snap/*_test.go`、`internal/webapi/snap_api_test.go`；测试台辅助的单元测试在 `conformance/snap_helpers_unit_test.go`、`conformance/harness/ffmpeg_overlay_test.go`、`conformance/scenarios/mediahost/host_test.go` | 单元测试 |

- 截图来源：`conformance/scenarios/mediahost` 是测试台自己的 HTTP 媒体源，官方版容器通过 `host.docker.internal` 访问，Go 版通过 `127.0.0.1`（`URL(target, path)` 按目标生成地址）。它能让某个路径正常回 MP4、被 `Break` 之后回 404（模拟来源失效）、慢速（`Release` 之前一直不回）、挂起（永不回），没登记的路径回 404；并记录每个路径被请求的次数、查询串、有几个请求已经结束（用来证明 ffmpeg 被终止、连接断开）。
- ffmpeg 的位置：官方版固定用镜像里的 `/usr/bin/ffmpeg`；Go 版用本机 `PATH` 里的 `ffmpeg`，`harness.FFmpegOverlays(t)` 给 Go 版生成覆盖 `ffmpeg.bin` 的配置，本机没有 `ffmpeg` 时用例跳过。两边的 ffmpeg 版本不同，所以 JPEG 的字节不比对，只比对格式、宽高、响应头和目录结构。
- 观测写法：响应整理成文档（`snapDoc`：状态码、确定的几个响应头、图片格式和宽高、是否逐字节等于默认截图、来源有没有收到请求）；截图目录整理成 `<地址标签>/<ts>.jpeg` 的列表（`snapTree`：目录名是 URL 的 md5，换成用例里起的标签；时间戳换成 `<ts>`；0 字节的文件写成「（空）」）；子进程日志整理成头部各行加输出类型（`snapLogDoc`：pid、工作目录、地址、md5、时间戳换成占位符，头部的空行也保留）。
- 不放宽的：失败回的默认截图逐字节（47255 字节）相同；占位文件、缓存命中与过期、日志头每一行、日志文件名；响应里的 `Content-Type`（成功是 `image/jpeg`，默认截图是 `image/png`，排队超时文本是 `text/plain`，不带字符集）。
- 放宽的（原因写在用例里）：JPEG 字节（ffmpeg 版本不同）；`timeout_sec` 为 0 时回超时文本还是默认截图（取决于排队用了几毫秒）；同时发起的多个相同请求里几个回 JPEG、几个回默认截图（官方版没有互斥，取决于调度，只比对「每个响应都合法、至少一个是 JPEG」）；ffmpeg 对非 ASCII 地址会不会先转成 `%XX` 再发出（来源收到的查询串先解码再比较）。
- 用自己的流当来源：`TestAPI_getSnap_rtmpSource` 已在 ZLM-45 实现后通过；`TestAPI_getSnap_rtspSource` 对 Go 版用 `PendingGo` 跳过（卡号 ZLM-31，服务端实现后由对应的卡去掉）。
- 重新录制：`ZLM_TARGET=oracle ZLM_RECORD=1 go test ./conformance -run '^(TestAPI_getSnap_.*|TestAPI_deleteSnapDirectory_.*)$' -count=1 -timeout 60m`，约 2 分钟；要连录 3 次，金样不变才能提交。
