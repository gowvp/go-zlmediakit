# 架构决策记录（ADR-016 起）

## 用途

本文档记录 go-zlm（MediaServer）影响全局的设计取舍。目标是和官方 C++ ZLMediaKit **对外效果一致**；内部用 Go 的写法实现，不模仿 C++ 的类继承、虚函数、模板和标准容器。后续功能卡先对照本文档，避免各卡各自发明规则。

依据以固定提交的上游参考副本为准（见根目录 `AGENTS.md` 第 3 节）；与上游源码字面不一致时，以官方版实测行为为准，并在代码注释里写明依据。

## 使用规则

1. 已通过评审的 ADR，「决定」与「对各卡的约束」是全体后续卡的硬约束，不改旧条正文。
2. 需要变更时，只能新增 ADR（编号继续递增），并在「理由」里写明取代哪一条、依据是什么。
3. 审查功能卡时，对照各 ADR 的「对各卡的约束」逐条核对。
4. 旧的 ADR-001～015 是按「代码与上游 1:1 对应」写的，已被 ADR-016 取代；全文保存在 `docs/archive/architecture-1to1.md`，只供查阅，不再作为约束。

## 目录

| 编号 | 标题 | 一句话决定 |
|------|------|------------|
| ADR-016 | 效果一致、Go 风格实现 | 目标是对外效果一致，不是代码一致；内部按 Go 习惯写，标准库和第三方库能替代的直接替代；先写测试再读上游再写实现 |
| ADR-017 | 对外效果的范围与比对标准 | 控制面（命令行、配置、API、Hook、协议文本、磁盘布局）逐字节或逐字段一致；媒体数据面用 ffprobe 等价标准；日志、内部计数、性能不比；差异分 A、B、C 三级 |
| ADR-018 | 选库与自己实现 | 标准库，然后成熟第三方库，然后自己用 Go 写，最后才是 CGO；第三方库要评估并留下记录 |
| ADR-019 | 并发、生命周期与错误 | goroutine、`context` 与幂等 `Close`；对外可见的时机（注册、注销、鉴权、无人观看）必须一致；错误用 `error`，API 边界转成官方版的 `code` 与 `msg` |
| ADR-020 | 配置、时间、平台与统计 | 配置进程内缓存且改后效果一致；超时用单调时间；平台差异按官方版；`getStatistic`、`getThreadsLoad` 的取值规则 |
| ADR-021 | RTMP 协议层 | 握手、分块、AMF、会话状态机自己用 Go 写在 `internal/rtmp`，不用 gortmplib 的服务端；协议层只管协议，鉴权、媒体源通过 `Handler` 接口交给上层；行为以 362 个对官方版录制的金样用例（8 组）为准 |
| ADR-022 | RTSP 协议层 | SDP 解析、SDP 到轨道的映射、请求分帧自己用 Go 写在 `internal/rtsp`，不用 gortsplib 的 `pkg/sdp`、`pkg/description`、`pkg/conn`；官方行为以 97 个 SDP 样本和 63 个分帧用例的官方版金样为准；RTP 与帧的互转、UDP 端口与组播另评估 |
| ADR-023 | WebRTC 底座 | STUN、SDP 会话描述、ICE、DTLS-SRTP、DataChannel、TURN 用 pion 全家桶（webrtc/v4、ice/v4、dtls/v3、srtp/v3、stun/v3、sdp/v3、turn/v4）；`[rtc]` 配置映射到 SettingEngine 与 `internal/webrtc`；官方 ZLM 特有的 SDP 调整与 STUN 边界校验在库外做薄封装 |
| ADR-024 | RTP 打包与解包 | H264、H265、AAC、G711 的 RTP 打包解包自己用 Go 写在 `internal/rtp`，不用 gortsplib 的 `rtph264` 等；官方行为以 16 个打包金样和畸形输入金样为准 |

---

## ADR-016 效果一致、Go 风格实现

### 决定

1. 目标是**对外效果一致**，不是代码一致。对外效果的范围见 ADR-017。
2. 内部用 Go 的写法：
   - 用 interface、结构体组合、goroutine、channel、`context`、`sync`，以及标准库 `net/http`、`net`、`encoding/json`、`crypto/*`、`log/slog`、`errors`。
   - 不模仿 C++ 的类继承、虚函数、成员函数模板、`std::` 容器、`shared_ptr` 与 `weak_ptr`、`EventPoller`、`Socket`、`Buffer`、`onceToken`；也不写 `Std_` 前缀的类型。
   - 命名按 Go 习惯（驼峰，`HTTP`、`URL`、`ID` 这类缩写保持大写），不要求和上游的类名、方法名、文件名一样。
3. 包按功能分，放在 `internal/` 下，入口是 `cmd/MediaServer`。包名全小写、简短、不带下划线；一个包讲清一件事，依赖单向。**用到时才建包，不预建空目录。**
4. 工作顺序：先写测试（黑盒用例，对官方版录金样）；再读上游对应代码，弄清行为和边界（包括对外可见的怪癖）；然后用 Go 的风格写实现；最后用同一套用例对 Go 版跑到一致。读上游代码是为了弄清行为，不是为了照抄结构。
5. 允许并鼓励写加速工具，放 `tools/` 下：从上游源码提取接口规格、生成用例骨架、比对两个服务地址的返回、解析 ffprobe 输出等。工具要有测试和用法说明；产出的规格和用例骨架提交进仓库。
6. 对外可见的怪癖照旧（错别字、字段大小写、奇怪的状态码、参数缺省行为）；只存在于内部实现里的怪癖不照抄。

### 理由

- 用户 2026-12-18 的决定：目标是最终效果一致，不是最终代码一致；标准库和第三方库能替代的直接替代。
- 上游的网络、线程、工具基础库约 2.2 万行，JSON 库约 1.3 万行，Go 标准库已经覆盖。复刻它们不会改变任何用户可见的效果，只会让 Go 代码更难读、更难维护。
- ADR-001～015 为「代码 1:1」写成，随这个决定一起作废。

### 对各卡的约束

- 新卡不得再引用 ADR-001～015 作为依据。
- 审查时不再要求「能指出上游源文件」，改为要求「能指出对应的黑盒用例和金样」。
- 不得为了像上游而引入抽象层、基类或工具类型。
- 提交加速工具时，同时提交测试和 `tools/<名字>/README.md`。

### MP4 与 fMP4 写入的选库记录（ZLM-25）

- 候选：`mp4ff`、`mediacommon/v2` 的 `fmp4`、`mp4`、`pmp4`、`abema/go-mp4`。这几个库写出的盒子排列、`free` 盒子、时长公式、`stts`/`ctts`/`stsc` 的合并规则都和官方录制的文件不同，而验收要求 `fastStart` 的 moov 位置和每个包的时间戳、大小、关键帧与官方版一致，用库需要在库外重排盒子，比直接写更复杂。
- 决定：`internal/record` 自己写 `MP4Writer`、`FMP4Writer`（盒子总量小，`internal/record` 非测试代码约 1900 行，读 libmov 源码弄清字段取值）；`mediacommon/v2/pkg/bits` 用来读 SPS、VPS 的位域生成 avcC、hvcC；`abema/go-mp4`（v1.8.0，MIT，依赖少，近期有发布）只在 `tools/mediadiff/probe` 里读盒子做对照，不进服务进程。
- 验证：`internal/record/mp4golden_test.go` 把 5 组样片经过同样的 MediaSink、时间戳修正和封装路径写成文件，和官方版录出的文件摘要（盒子顺序、轨道、逐包时间戳大小关键帧、时长）逐项比对；fMP4 用 ffprobe 读回并与同输入的 MP4 比对，再用 ffmpeg 解码验证。

---

## ADR-017 对外效果的范围与比对标准

### 决定

**一、控制面：逐字节或逐字段一致。**

| 类别 | 必须一致的内容 |
|------|----------------|
| 命令行 | 参数名与短名、`--help` 与 `-v` 的输出、各种错误的提示和退出码、默认值 |
| config.ini | 章节、键名、默认值、注释、键顺序；启动时的写回行为（如 `api.secret`）；热加载后的效果 |
| HTTP API | 路径、方法、参数名、必填与可选、校验顺序、错误码和错误信息、响应 JSON（逐字节，jsoncpp 风格见 `AGENTS.md` 第 4 节）、响应头的名和值 |
| Hook | 触发时机和条件、请求方法与路径、JSON 字段和取值、超时与重试、对 Hook 响应的处理 |
| 协议控制文本 | HTTP 状态行和关键响应头、RTSP 请求与响应及 SDP、RTMP 命令及其参数、m3u8 内容、HTTP-FLV 与 WebSocket-FLV 的头部结构 |
| 磁盘布局 | 录制文件、HLS 切片、截图的目录与文件名规则，`on_record_mp4` 里的路径与字段 |
| 外部状态统计 | API 里表示外部状态的数值（流数、会话数、观看人数、字节数）必须与实际一致 |

HTTP 响应头按「头名不区分大小写、顺序不比、同名多个头按出现顺序比、值逐字比」处理；响应体逐字节比。畸形请求（非法请求行、超长头等）的处理在功能卡里逐项决定：能和官方版一致的就一致，`net/http` 做不到的登记偏差。

**二、媒体数据面：分层标准。**

- 重新封装或转协议后输出的媒体（RTMP 转 HLS、RTSP 转 FLV、MP4 录制等；以及非直通模式下的 RTP 重新打包输出，包括 `rtsp.directProxy=0`、跨协议 RTMP/PS 转 RTSP、WebRTC 打包）：用 `ffprobe` 解析后一致——轨道数量和类型、编码名与 profile/level、分辨率、帧率、采样率、声道、时间戳（起点和单调性一致，与官方版的差值在容差内）、关键帧间隔、切片时长。**字节不要求相同。**
- 原样转发的负载（RTMP 推流再 RTMP 拉流的音视频数据、`rtsp.directProxy=1` 的 RTP 原始直通转发）：负载字节一致。
- 容差由用例显式写出数值和原因，不设隐含的默认值；审查时核对。

**三、不要求一致的内容。** 日志文字、线程名与线程内部分配、内存和对象池行为、性能数据、内部类名；随机串、时间戳、端口、耗时这类（在用例里显式列出并写原因）。

**四、差异分级。** 写卡和审查时用同一把尺：

| 级别 | 含义 | 要求 |
|------|------|------|
| A 级 | 影响客户端能否正常工作：能不能连上、鉴权结果、命令序列、媒体能不能播放 | 必须一致 |
| B 级 | 对外可见的文字与字段细节：响应 JSON 的字段与取值、错误码与错误信息、状态行与关键响应头、Hook 字段、SDP 与 m3u8 的行内容 | 也必须一致（见第一条）；确实做不到时，先在卡片评论里写明原因，审查通过后登记 `docs/deviations.md` |
| C 级 | 对外看不出来的内部细节，以及第三条列出的内容（线程、缓冲、日志文字、响应头顺序、随机值、时间戳、端口、耗时） | 允许不同；用例里要显式列出并写明原因，不许悄悄放宽断言 |

A 级和 B 级的差异都算「调用结果不一致」，不能因为「只是文字」就放过。

### 理由

- 用户明确要求「只要请求参数和响应参数一样，代码按 Go 风格写」。
- 客户端（owl、浏览器、播放器、Hook 接收端）只看得到上表里的内容；其他差异对它们没有影响。
- 媒体字节受编码器、复用器的实现细节影响，逐字节比对既不稳定也没有必要；轨道、参数、时间戳和切片时长才是播放器真正依赖的。

### 对各卡的约束

- 每张卡的验收用例要覆盖该功能涉及的控制面各项；某一类不涉及就在卡片评论里写明。
- 偏差只登记对外可见的差异；先在卡片评论里写原因，审查通过后写入 `docs/deviations.md`。
- 内部实现不同、对外看不出来的差异不登记。
- 当前对照测试台按「顺序和大小写」比对响应头，改成上述口径由专门的卡完成；改完之前，已有用例不受影响。

---

## ADR-018 选库与自己实现

### 决定

1. **标准库能做的用标准库。** HTTP 服务和客户端用 `net/http`，JSON 用 `encoding/json`，TLS 用 `crypto/tls`，日志用 `log/slog`，定时用 `time`，并发用 goroutine 和 `context`。不自己重写这些。
2. 标准库不够，用成熟的第三方库（例如 WebRTC 用 pion；RTSP、RTP、MP4、FLV、TS 封装类的库也只是候选，每个都要评估）。引入前在卡片评论里写明：
   - 用途；
   - 维护是否活跃（最近 12 个月有提交或发布）；
   - 依赖多不多（传递依赖数量）；
   - 许可证是否允许使用；
   - `CGO_ENABLED=0` 下 Linux、Windows、macOS 能否构建；
   - 用黑盒测试证明效果和官方版一致。
3. 没有合适的库，需要的功能代码量不大，就读上游弄清行为后用 Go 自己写。
4. 前三条都行不通才用 CGO。用之前必须在卡片评论里说明理由，并保证三平台都能构建。

5. **HTTP 不引入 Web 框架。** 服务端和客户端只用 `net/http`，路由用 `http.ServeMux`，中间件写成 `func(http.Handler) http.Handler`；不引入 gin、echo、fiber、chi 等。
6. **整块功能优先用成熟的开源库或项目。** 已有成熟实现的，直接用，不自己重写：WebRTC 用 pion（`webrtc`、`ice`、`dtls`、`srtp`、`turn`）；RTSP、RTMP、HLS、MPEG-TS、fMP4 先评估 bluenviron 系列（`gortsplib`、`gortmplib`、`gohlslib`、`mediacommon`），再评估 `mp4ff`、`go-mp4`、`go-astits`；WebSocket 用 `coder/websocket`。库的行为和官方版对不上时，先在库外做薄封装，封装不了才自己写，并在评论里写明原因。

标准库做得到、但默认行为和官方版不同的地方（比如响应头的组织、`Date` 头、连接保持），在标准库之上做薄封装，并用黑盒用例锁住；不为此重写整个 HTTP 服务。

### 理由

- 用户要求标准库和第三方库能替代的直接替代。
- 用户 2026-12-18 补充：目标是调用结果一致，不是代码风格或所用的库一致；能有 Go 库的用库，有开源项目能用的就用（WebRTC 用 pion）；HTTP 直接用标准库，不用 gin 框架；测试一定要全。
- 维护成本、三平台构建和安全修复，成熟库比自己写的可靠。

### 对各卡的约束

- 引入第三方库必须有卡片评论里的评估记录，审查时核对；缺少记录的不合入。
- 不得为了「和上游一样」重写标准库已有的功能。
- 用 CGO 的卡要附三平台构建说明。
- 审查时核对覆盖矩阵（`AGENTS.md` 第 5 节第 10 条）和覆盖率数字：矩阵有空格、新增包覆盖率低于 80% 又没有说明的，不合入。

---

## ADR-019 并发、生命周期与错误

### 决定

1. **并发**：每个网络连接一个读 goroutine；共享状态用互斥锁或 channel 保护；有并发的包用 `go test -race` 跑过。不要求「一个线程串行处理所有回调」的模型；某个对外可见的行为依赖执行顺序时，才给该对象一个串行队列（一个 goroutine 加 channel）。
2. **生命周期**：用 `context.Context` 取消，加幂等的 `Close()`（用 `sync.Once`）。不用 `runtime.SetFinalizer` 做业务（注销流、发 Hook、关录制）。
3. **对外可见的时机必须和官方版一致**：流注册和注销触发 `on_stream_changed` 的时机与顺序；无人观看触发 `on_stream_none_reader` 的时机（含延时）；推流和播放鉴权 Hook 先于数据放行；录制开始和结束 Hook；退出时的 `on_server_exited`。
4. **错误**：函数返回 `error`，用 `%w` 包装；API 边界把错误转成和官方版一致的 `code` 和 `msg`。`panic` 只用于程序 bug；每个 goroutine 的入口要有 `recover` 并记录日志，不让一个连接的 panic 带崩整个进程，效果上对应官方版「捕获异常、断开该连接」。
5. **全局状态**：不用全局变量传递业务状态。配置、流注册表、Hook 发送器这类进程级共享的对象，在 `main` 里创建，通过参数或字段传入；测试可以替换。

### 理由

- Go 的 goroutine 加 `net` 本来就是一连接一 goroutine 的模型，用不着自己再造事件循环。
- 客户端能看到的只是「什么时候发生了什么」，而不是线程怎么调度。

### 对各卡的约束

- 涉及上面第 3 条的功能卡，必须有黑盒用例锁住时机和顺序（Hook 接收器记录收到的顺序和间隔）。
- goroutine 泄漏要有测试：功能卡的用例结束后，不得残留该功能起的 goroutine 和监听端口。
- 不得在包级变量里保存「当前正在处理的流」这类跨请求状态。

---

## ADR-020 配置、时间、平台与统计

### 决定

**配置**

- `config.ini` 启动时读入进程内缓存，不在每次请求时读磁盘。`setServerConfig`、`reloadConfig` 修改配置后，依赖配置的模块在**对外可见的行为**上和官方版一致。
- 启动时 `api.secret` 为默认值就换成随机 32 位字符串并写回文件（CFG-017、CFG-018）；写回的格式、键序和注释以官方版实测为准。
- `config.ini` 共 184 个键（含 `api.secret`）；`getServerConfig` 返回 183 个键（不含 `api.secret`）。

**时间**

- 超时、定时和统计用单调时间（Go 的 `time.Now()` 自带单调读数，不受系统时间回拨影响）。日志、HTTP `Date`、API 返回里的创建时间用墙钟。
- 媒体时间戳按 ADR-017 的容差比对。

**平台**

- 平台专属代码放 `_linux.go`、`_windows.go`、`_darwin.go`、`_unix.go` 或 build tag；交付前三平台 `CGO_ENABLED=0 go build ./...`。
- 对外可见的平台差异按官方版：
  - `-d` 守护进程：Linux、macOS 支持，Windows 不支持；
  - `--affinity`：只有 Linux 真的绑核；其他平台接受参数、不绑核、不报错；
  - `restartServer`：Windows 写 `RestartServer.cmd`；
  - HTTP 大文件发送不要求用 `sendfile`。

**统计类接口**

- `getStatistic` 返回的键与官方版一致（`MediaSource`、`MultiMediaSourceMuxer`、`TcpServer`、`TcpSession`、`UdpServer`、`UdpSession`、`TcpClient`、`Socket`、`FrameImp`、`Frame`、`Buffer`、`BufferRaw`、`BufferLikeString`、`BufferList`、`RtpPacket`、`RtmpPacket`）。表示外部状态的字段（流数、会话数）必须与实际一致；只由 C++ 内部类决定的字段（`Buffer`、`BufferRaw`、`BufferLikeString`、`BufferList`、`Socket`、`TcpServer`、`TcpClient`、`UdpServer`、`FrameImp`、`Frame`、`RtpPacket`、`RtmpPacket` 等）按偏差登记，对照测试里只验证为数字。
- `getThreadsLoad` 的条数等于 `-t` 指定的线程数（默认是机器的逻辑 CPU 数），`name` 形如 `event poller N`；`load`、`delay`、`fd_count` 只验证为数字。

### 理由

- 这些是客户端能直接看到的行为（配置文件、接口返回、命令行行为），官方版实测数据包 `oracle-baseline/` 里有依据。
- `getStatistic` 里的对象计数来自 C++ 内部类，Go 版没有这些类，逐值对齐没有意义；外部状态仍然必须一致。

### 对各卡的约束

- 新增配置键时，键名、默认值和注释必须和 `conf/config.ini` 一致。
- 涉及上表平台行为的功能，对应代码必须落在对应的 `GOOS` 文件里，并用单元测试覆盖 Windows 和 macOS 专有分支。
- 实现 `getStatistic`、`getThreadsLoad` 的卡，要把上面的取值规则写进用例的规则里，并在卡片评论里列出登记的偏差字段。

---

## ADR-021 RTMP 协议层

### 决定

**评估结论：自己实现协议层，不用 gortmplib 的服务端。**

评估对象是 `github.com/bluenviron/gortmplib` v1.0.7（`ServerConn`、`Reader`、`Writer` 以及 `pkg/rawmessage`、`pkg/amf0`、`pkg/handshake`）。结论分两层：

- 推拉流这类“正常使用”它能满足，但对外效果和官方版有一批对不上的地方，都是写死的文字、固定的消息顺序和对畸形输入的处理，库外面做薄封装改不了。
- 官方版对畸形输入非常宽容，库会报错断开，而这些宽容行为已经用官方版实测录成金样，Go 版必须一致。

差距表（A 级：ffmpeg、OBS 等能正常推拉流；B 级：客户端能看到的消息、文字、断开时机不同）：

| 项 | 官方版 | gortmplib | 级别 |
|---|---|---|---|
| connect 之后的控制消息 | SetChunkSize 60000、窗口确认 5000000、PeerBandwidth 5000000（类型 2），再发 `onBWDone` | 窗口确认和 PeerBandwidth 都是 2500000、SetChunkSize 65536，不发 `onBWDone` | B |
| connect 的 `_result` | `fmsVer` 为 `FMS/3,0,1,123`，`capabilities` 为 31，`objectEncoding` 回显客户端的值 | `fmsVer` 为 `LNX 9,0,124,2`，`objectEncoding` 固定 0 | B |
| play 成功 | StreamBegin、`NetStream.Play.Reset`、`Play.Start`、`Play.PublishNotify`，再发元数据和配置帧 | StreamIsRecorded、StreamBegin，文字不同，多一条 `NetStream.Data.Start` | B |
| publish、play 失败 | `Play.StreamNotFound`、`Play.BadAuth`、`Publish.BadAuth`、`Publish.BadName`，之后断开连接 | `Play.Failed`、`Publish.Unauthorized`，不主动断开 | B |
| 其他命令 | pause、seek、play2、onPlayCtrl、deleteStream 由会话自己回复，未知命令静默忽略 | 只处理 createStream、play、publish，其余交给调用方 | B |
| 握手 | C0 不是 3 就断开；复杂握手摘要不符退回简单握手 | 支持 RTMPE（C0 为 6） | B |
| 块流 ID | 接受 1 字节、2 字节、3 字节三种写法（`CK/csid_320_three_bytes`、`CK/csid_65599_three_bytes`） | 不接受扩展写法（`pkg/rawmessage/reader.go` 报 “extended chunk stream IDs are not supported”） | B |
| 没有上下文的块头 | 格式 1、2、3 的块头出现在没有前一条消息的块流上时静默处理，连接保持（`CK/fmt1_noctx_*`、`CK/fmt2_noctx`、`CK/fmt3_noctx`） | 报错并断开 | B |
| 块大小与消息体长度 | 块大小不校验（0 也接受，之后解析错乱但不断开，`CK/chunk_size_0_then_command`）；单次解析缓存超过 4 MiB 才断开（`CK/single_chunk_3mib_accepted`、`CK/single_chunk_6mib_closes`） | 消息体最大 10 MiB，块大小超过上限报错 | B |
| AMF | 嵌套 64 层放行、65 层拒绝；重复键保留第一个；AMF3 只能经 0x11 切换进入；数据消息开头最多跳过两个数字 | `amf0` 有 64 层限制，其余行为没有对应 | B |

**实现方式**

- 包 `internal/rtmp`，纯 Go，`CGO_ENABLED=0` 三平台构建；不依赖 gortmplib。
- 文件分工：`handshake.go`（简单与复杂握手）、`chunk.go`（分块解析与切块）、`amf.go`（AMF0 与 AMF3 的解码、AMF0 编码）、`session*.go`（连接主循环与命令处理）、`server.go`（接到 `internal/netx` 的 TCP 服务）、`handler.go`（对上层的接口）。
- 地址解析不在这里重写：流标识 `MediaInfo` 直接用 `internal/media` 的定义。官方版 RTMP 会话在同一个对象上先后解析 tcUrl 和流名，地址里没出现的部分保留上一次的值，所以给 `media.MediaInfo` 增加了原地解析的 `Parse` 方法（`ParseMediaInfo` 在它上面实现，行为不变）。
- 并发：一个连接一个主循环 goroutine，网络读单独一个 goroutine；鉴权、查找流这类可能阻塞的调用放在别的 goroutine 里，结果通过信箱（`mailbox.go`）投回主循环，所以连接状态只有主循环一个人改，不加锁。
- 协议层不管媒体源和鉴权：`Handler` 负责推流鉴权与取得写入权（`Publish`）、播放鉴权（`AuthPlay`）、查找或等待流（`FindSource`）；`Publisher` 写元数据和音视频包，`Source` 给播放端提供元数据、配置帧和订阅。媒体源注册表（`internal/media`）和 Hook（`internal/hook`）已经有了，把它们接到这些接口上由 ZLM-45 实现，帧与 RTMP 消息的互转由 ZLM-46 实现。
- 日志用 `log/slog`。

**对外效果的取舍**

- 官方版的所有对外行为（包括消息文字、消息顺序、各种畸形输入下“是否断开”）照旧。
- 唯一故意不同的两处已登记到 `docs/deviations.md`：同一连接第二次 `publish` 官方版会 `assert` 崩溃，Go 版回复 `NetStream.Publish.BadName` 并断开；AMF 字符串超过 65535 字节时官方版源码里的 `assert` 会失败（未实测之后的表现），Go 版截断。

### 理由

- 目标是对外效果一致，而不是代码一致（ADR-016）。库的“能用”和“与官方版逐字节一致”之间差的恰好是客户端看得见的部分，用 362 个金样用例逐项核对，只有自己实现才能做到。
- 握手只有 150 行左右（`crypto/hmac`、`crypto/sha256`），分块解析和 AMF 各 200 到 300 行，自己写的成本很小，却能把官方版的宽容行为原样保留。
- 协议层和媒体源通过接口隔离，用官方版金样验证协议层时不需要启动真正的媒体源和 Hook 服务（测试里用 `internal/rtmp/fake_test.go` 的假注册表和 `hookmodel_test.go` 的 Hook 模型），协议问题和对接问题不会混在一起。

### 对各卡的约束

- 实现 RTMP 与媒体源对接的卡（ZLM-45、ZLM-46、ZLM-51）实现 `rtmp.Handler`、`rtmp.Publisher`、`rtmp.Source`，不改协议层的消息文字和顺序；`internal/rtmp/fake_test.go` 里的元数据补标题、配置帧顺序、续推保留与接管的规则就是这些接口应有的行为，换成真实实现后同一批金样必须仍然通过。
- 鉴权失败时返回给推流端的文字（`[auth failed]: code:%d msg:%s`、`[bad http status code]:%d`、`[network err]:…`、`[parse json failed]:…`、`[json code]:…`）以及应答 JSON 是数组或数字时既不回复也不断开的行为，由 `internal/hook` 提供；金样里已有这些观测（`TestRTMP_auth.json`），回放时用的是测试里的 `hookModel`，ZLM-45 接入真实的 Hook 之后，同一批金样必须仍然通过。
- 之后新增或改动 RTMP 行为，先在 `conformance/scenarios/rtmp_*.go` 加用例并对官方版录制，再改实现；不要只改 Go 版。
- RTMPS 复用同一个协议层，只在 `Config.Secure` 上区别；TLS 由上层接入。

### RTMP 客户端

客户端复用同一套分块、握手和 AMF 编解码。评估过 gortmplib v1.0.7 的客户端。它在 `Client.initialize3` 里固定生成 `connect` 和 `play`，播放时声明九种 fourCC，缺少官方 `play` 的起始参数 `-2000`，拒绝时返回格式为 `bad result` 的文本。库外封装无法替换这些内部命令。它的 `Reader` 和 `Writer` 按编码轨道拆装媒体，代理则需要直接传递原始 RTMP 包、时间戳和元数据。为保留这些行为，客户端使用仓库已有协议层，连接和 TLS 用 Go 标准库。

`rtmp.NewPuller(url).PullTo(ctx, publisher)` 把远端流写入本地媒体源，退出时释放写入权。`rtmp.NewPusher(url).PushFrom(ctx, source)` 发送元数据、配置帧、缓存和实时数据，退出时退订。两者也实现 `proxy.Puller` 和 `proxy.Pusher` 的 `Run` 方法。重试由调用方安排。

查询串原样发给服务器鉴权。地址中的用户名和口令只做解析，未实现 Adobe challenge 鉴权。RTMPS 沿用上游 SSLBox 默认设置，接受自签名证书，无法验证对端身份。双协议推拉的对照用例见 `conformance/rtmp_client_test.go`。

---

## ADR-022 RTSP 协议层

### 决定

**评估结论（第一期）：SDP 解析、SDP 到轨道的映射、请求分帧三块自己用 Go 实现，不用 gortsplib 的对应部分。**

评估对象是 `github.com/bluenviron/gortsplib/v5` v5.7.1。评估方法是把同一批输入分别交给官方版和 gortsplib，比较结果；输入和官方版结果就是金样，所以结论有数据，不靠读代码猜：

- SDP：`testdata/rtsp/sdp` 下 97 个样本（ffmpeg 生成、官方版自己输出、厂商形态、畸形输入），官方版结果在 `testdata/golden/rtsp/sdp`。gortsplib 用 `sdpunmarshaler.Unmarshal` 加 `description.Session.Unmarshal2`（服务端 ANNOUNCE 的同一条路径）。
- 分帧：`testdata/rtsp/framing` 下 63 个用例（粘包、半包、LF 结尾、`Content-Length` 异常、超长头、`$` 交织帧混入、缓存溢出），官方版结果在 `testdata/golden/rtsp/framing`。gortsplib 用 `pkg/conn` 的 `Read`、`ReadRequest`。

差距表（A 级：客户端能不能推流、拉流；B 级：客户端能看到的状态码、文字、断开时机不同）：

| 项 | 官方版 | gortsplib | 数据 | 级别 |
|---|---|---|---|---|
| SDP 的接受与拒绝 | 几乎什么都接受：只要有一个音频或视频段就回 200；端口、负载类型可以是负数或越界；`PCMA/0` 取固定 8000；`config=` 非法也不拒绝 | 严格校验：端口、负载类型越界、采样率为 0、声道超限、`sprop-parameter-sets` 不是 base64、缺 `sizelength`、缺 `clock rate` 都拒绝（返回 400） | 97 个样本里 14 个接受或拒绝的判断不同（`bad_port_*`、`bad_pt_*`、`bad_samplerate_zero`、`bad_channels_huge`、`bad_sprop_not_base64`、`bad_aac_config_*`、`bad_no_rtpmap_dynamic_pt`、`struct_case_insensitive_attr`）；官方 403 的 `struct_application_only` 它却接受 | A |
| SDP 到轨道 | 只取第一个音频段和第一个视频段；认不得的编码、类型对不上的段、没有 `config` 的 AAC 不建轨道；L16 静态类型 10、11 不建轨道；MPEG4-LATM 不建轨道 | 每个段都保留，不认识的编码变成 Generic 格式；LATM、静态 L16 会建格式；同一个 `rtpmap` 出现两次时取第一个（官方取最后一个） | 97 个样本里 30 个轨道结果不同（含上一行 14 个）：`ffmpeg_l16`、`codec_aac_latm`、`codec_audio_codec_in_video`、`bad_rtpmap_two_entries`、`ffmpeg_vp8`（格式名和官方不同）等 | A |
| 请求分帧 | 头结束只认 `\r\n\r\n`；`\r\n\r\n` 单独出现忽略；`Content-Length` 按 `atoi`（非数字当 0，超 32 位截断，负数表示之后所有数据都是正文）；NUL 之后的数据不参与找结尾；缓存超过 256KB 找不到结尾就静默丢弃；超过 4MB 断开；握手之后的垃圾头只丢包不断开 | 按行读头，`Content-Length` 严格校验，LF 结尾、前导空行、超长头、协议版本、地址里的空格等的处理和官方不同 | 63 个用例里 24 个结果不同，其中 4 个只是 `CSeq` 文字没有按 `atoi` 取整（会话层可补），其余 20 个是真实分歧（`header_value_64k`、`header_value_200k`、`many_headers_300`、`http_version`、`url_with_space`、`lf_headers_crlf_end`、`content_length_*`、`leading_*_crlf`、`unterminated_*` 等） | A |
| 未知方法 | 回 403 Forbidden 并断开（`unknown_method`、`lowercase_method`） | 回 501 Not Implemented，不断开（`server_conn.go` 的 `StatusNotImplemented`） | 读源码核对，没有做会话级差分 | B |
| `pkg/headers`（Transport）、`pkg/auth`、`Server` 状态机 | 解析用字符串查找，宽容；认证有 Basic 与 Digest 两种，由 `rtsp.authBasic` 选择；会话行为见 `RtspSession.cpp` | 解析严格；Server 自己管理会话状态机和 RTP 读写 | 没有做差分，需要先有会话层用例 | 留给 ZLM-31 用同一方法评估 |

**实现方式**

- 包 `internal/rtsp`，纯 Go，`CGO_ENABLED=0` 三平台构建；不依赖 gortsplib。
- `scan.go`：复刻 C 的 `sscanf` 里用到的 `%d`、`%N[^x]` 和字面字符（包括 glibc 对溢出的截断规则和 NUL 截断），因为官方的 SDP 解析、`Content-Length`、`CSeq` 都靠它，畸形输入下的取舍必须一样。
- `sdp.go`：`ParseSDP` 永不失败，认不出的行忽略；`Available` 对应 ANNOUNCE 的 403 判断；`AvailableTracks` 只取第一个音频段和第一个视频段。
- `track.go` 和 `payload.go`：`SDPTrack.TrackInfo` 按官方 `Factory::getTrackBySdp` 的规则分派；H264、H265、AAC、G711、Opus 复用 `internal/media` 的轨道（宽高、帧率、就绪状态由它们给出），其余编码按官方的通用轨道处理；静态负载类型表来自官方 `RTP_PT_MAP`。
- `request.go` 和 `splitter.go`：`Splitter` 是纯状态机，不碰网络，`Feed` 进字节、出 `Packet`（请求或交织帧）；会话层决定怎么应答。
- 对官方版的几个实测怪癖照旧：AAC 的 `config=` 先取到分号、取出空串再取到结尾；`config=12ZZ` 这类非法十六进制，官方的 `sscanf` 不写目标变量，沿用上一字节（得到 `0x12 0x12`），`config=zzzz` 这种第一字节就非法的输入官方结果每次不同，没有放进金样；同名 `CSeq` 取第一个；两个轨道时官方 `getMediaInfo` 的顺序恰好和 SDP 里相反（属于媒体信息模块，测试里倒序比较）。

### 理由

- 对外效果以官方版为准（ADR-016）。上面表里 A 级差异意味着换成 gortsplib 后，原来能推的流会被拒绝、原来被忽略的段会多出轨道、原来能解析的请求会断开，薄封装解决不了：差异在解析器内部的校验，库没有开关。
- SDP 解析、分帧各 200 到 300 行，成本小；并且这两块是金样最密集的地方，自己写才能把官方的宽容和怪癖原样保留。

### 对各卡的约束

- 第一期只覆盖三块：SDP 解析、SDP 到轨道、请求分帧。`internal/rtsp` 目前没有会话、没有网络。RTSP 服务端（ZLM-31）、客户端拉流与推流用同一套 `ParseSDP`、`Splitter`；会话层的 401、404、454 等状态码按官方版金样另行录制。
- 还没有评估的两块：RTP 包与帧的互转（H264 的 FU-A、STAP-A，H265，AAC 的 AU header，G711，Opus），以及 UDP 端口对与组播地址分配。评估对象是 `gortsplib/pkg/format/rtph264`、`rtph265`、`rtpmpeg4audio` 和 `pkg/multicast`，评估方法同上：先用官方版录制，再比较。这两块由后续卡负责，不在本期结论内。
- 之后新增或改动 RTSP 行为，先在 `testdata/rtsp` 加样本，对官方版录制，再改实现；不要只改 Go 版。
- Go 版的服务端黑盒用例（`conformance/rtsp_sdp_test.go`、`conformance/rtsp_framing_test.go`）现在标记为「Go 版待实现」（负责卡 ZLM-31），实现 RTSP 服务端后去掉标记。

---

## ADR-023 WebRTC 底座（pion 选型）

### 决定

**WebRTC 协议栈采用 pion 全家桶，不在 Go 里复刻上游 `StunPacket`、`Sdp`、`RtpExt` 的类结构。**

| 库 | 版本（选型时） | 用途 |
|---|---|---|
| `github.com/pion/webrtc/v4` | v4.2.30 | `PeerConnection`、`SettingEngine`、`MediaEngine` |
| `github.com/pion/ice/v4` | v4.4.10 | ICE 代理、UDP/TCP mux、`SetNAT1To1IPs`、`SetLite` |
| `github.com/pion/dtls/v3` | v3.1.16 | DTLS 握手与角色 |
| `github.com/pion/srtp/v3` | v3.1.3 | SRTP/SRTCP 加解密 |
| `github.com/pion/stun/v3` | v3.1.7 | STUN 编解码（入口 `internal/webrtc.ParsePacket`） |
| `github.com/pion/sdp/v3` | v3.0.20 | SDP 解析与序列化 |
| `github.com/pion/turn/v4` | v4.1.4 | TURN 服务（`rtc.enableTurn` 后续卡接入） |

许可证均为 MIT；`CGO_ENABLED=0` 下 Linux、Windows、macOS 均可构建。依赖数量多于纯标准库方案，但覆盖 ICE/DTLS/SRTP/ DataChannel 全链路，维护活跃（2025–2026 持续发版）。

**实现方式**

- 包 `internal/webrtc`：`LoadSettings` 读取 `[rtc]` 全部 36 键；`ApplySettingEngine` 把网络/NAT/ICE 凭证等映射到 pion；NACK/jitter 等内部队列键保留在 `Settings` 字段，供后续 RTP 层消费（见 `docs/deviations.md` C 级登记）。
- STUN：在调用 `pion/stun` 前做与官方 `StunPacket::loadAttrMessage` 同款的 32 位对齐长度校验与属性最小长度校验；门禁用例 `tests/test_stun_attribute_bounds.cpp` 改写为 `internal/webrtc/stun_bounds_test.go`。
- SDP：`Negotiator` 在 pion 生成的会话描述上按官方 `RtcConfigure` 规则插入 `a=ice-lite`、按 `preferredCodecA`/`preferredCodecV` 重排负载类型、写入 `x-google-*-bitrate` fmtp。
- 随机字段（ufrag、pwd、指纹、SSRC、端口）不比逐字节；编解码选择与 `a=ice-lite` 行的有无按官方语义比对。

### 理由

- AGENTS.md 第 6 条：WebRTC 用 pion；自写完整 ICE/DTLS/SRTP 成本高且易与浏览器互操作出现细微偏差。
- 上游 `StunPacket` 长度回绕（CWE-190）已有专门门禁用例；pion 自带校验，再叠官方同款边界判断，保证恶意 STUN 不导致进程崩溃。

### 对各卡的约束

- WebRTC 传输、WHIP/WHEP、`/index/api/webrtc` 等后续卡共用 `internal/webrtc.NewAPI` 与 `Negotiator`；不要另引第二套 WebRTC 栈。
- `iceTransportPolicy`、`max_stun_retry` 等在官方版作用于候选对检查与重传状态机，完整对外效果由 ICE 传输卡与黑盒用例录制后对齐；底座阶段只保证配置键与默认值在 `getServerConfig`/`setServerConfig` 中存在。
- 新增 WebRTC 行为先对官方版录金样，再改 Go 实现。



---

## ADR-024 RTP 打包与解包

### 决定

**RTP 包与帧的互转（H264、H265、AAC、G711）自己用 Go 实现，放在 `internal/rtp`，不用 gortsplib 的 `rtph264`、`rtph265`、`rtpmpeg4audio` 编码器和解码器。**

评估对象是 `github.com/bluenviron/gortsplib/v5` v5.7.1 的 `pkg/format/rtph264`。评估方式：对照官方版抓包金样（`testdata/golden/rtp/packetize`，16 个用例）和官方版的真实行为，读该库编码器的源码核对；没有把该库的输出逐包跑一遍金样，所以下表是源码层面的判断，不是跑数据得出的结论。

| 项 | 官方版（金样） | gortsplib 编码器 | 影响 |
|---|---|---|---|
| 小 NAL | 默认打成只含一个 NAL 的 STAP-A（`rtp.h264_stap_a` 开启时），关闭时才是单 NAL 包 | 一个 NAL 只能打成单 NAL 包；STAP-A 只在多个 NAL 聚合时出现 | 每个小帧的首字节和长度都不同，客户端看到的包不一样 |
| SPS、PPS | 每个关键帧前自动补发 | 不补发，由调用方把它们放进一帧里 | 包序列不同 |
| marker | 同一时间戳的最后一个包置位，但要等到下一帧时间戳不同才确定，延迟一帧（`low_latency` 开启才立即置位） | 一帧（AU）结束时立即置位 | marker 位置不同 |
| 分片 | FU-A 每片 `MTU-12-2`，不足一片再多 1 到 2 字节时合并，所以包可能比 MTU 大 1 到 2 字节 | 按 `PayloadMaxSize-2` 分片 | 切分点不同 |
| AAC、G711 | AAC 一包一个 AU；G711 固定 20 毫秒一包，时间戳向上取整到 20 毫秒的倍数 | 另有规则 | 未逐项比对 |

解包方向同理：官方版的丢包状态机（序号断档后丢帧到下一个关键帧、FU-A 缺片丢弃、坏长度的 STAP-A 或不支持的类型包标记丢帧、丢帧期间只放行配置帧）和 AAC 的时间戳滞后一个包，都是官方版对外可见的行为，库没有对应开关。

**实现方式**

- `maker.go`：`Maker` 负责 RTP 头（序号、时间戳、SSRC、负载类型）和 MTU 限制（32 到 65000）。
- `h264enc.go`、`h265enc.go`、`audioenc.go`：打包器，按官方版的字节逐个对上。
- `h264dec.go`、`h265dec.go`、`audiodec.go`：解包器，丢包状态机与官方版一致。
- 同一个编码器或解码器对象只能由一个 goroutine 使用；不同对象之间没有共享状态，可以并发（`TestConcurrentReplay` 在 `-race` 下验证）。

### 理由

- 对外效果以官方版为准（ADR-016）。上面表里的差异客户端能直接看到（包的数量、marker、首字节），库没有开关，薄封装也只能自己重做一遍编码，不如直接自己写。
- 代码量小（打包加解包不到 1000 行），并且金样很密：16 个打包金样、畸形输入金样都能直接复用。

### 对各卡的约束

- 打包和解包的所有改动，先在 `conformance/rtp_packetize_test.go`、`conformance/rtp_loss_test.go` 增加用例并对官方版录制，再改 `internal/rtp`。
- 畸形输入的金样用 HTTP-FLV 记录（解包之后的结果）。没有 RTCP SR 时官方版按包到达时间算时间戳，所以 Go 侧测试不比较标签时间戳和 cts。
- 两类用例没有放进金样或 Go 侧比对：官方版里结果取决于拉流端接入时机的（STAP-A 坏长度、不支持类型）；属于 AAC 轨道层的（`aac_adts_in_payload`，金样已录，等实现 AAC 轨道的卡去掉 `depDeferred` 里的跳过项）。
- Go 版的黑盒用例（`conformance/rtp_loss_test.go`）标记为「Go 版待实现」，负责卡 ZLM-31，实现 RTSP 服务端与 FLV 输出后去掉标记。
