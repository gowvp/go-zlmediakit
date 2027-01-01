# go-zlm 项目规则

所有开发和审查的人（包括 AI 子 agent）开工前必须读完本文件。

## 1. 项目是什么
- go-zlm 是用 Go 从零实现的流媒体服务器，目标是和官方 C++ 版 ZLMediaKit **对外效果一致**：命令行参数、配置文件 config.ini、HTTP API、Hook 回调、各协议的对外行为，对客户端来说和官方版没有区别，连对外可见的怪癖也照旧（日志除外，日志用 `log/slog`，见第 8 节）。
- 核心是「功能一致」，不是「代码一致」。内部实现用 Go 的写法，不模仿 C++ 的类继承、虚函数、模板和标准容器；标准库和成熟第三方库能替代的，直接替代。拿不准时，以官方 C++ 版的真实运行结果为准。
- 可执行文件叫 MediaServer，入口在 cmd/MediaServer。
- 永久不做的功能：SRT、ONVIF；上游仓库里的 C API、各语言绑定、Python 插件、Android/iOS 工程、`player/`、`package/`、`docker/`、`k8s/`、`tools/`、`postman/`（均非官方 MediaServer 进程对外运行行为，详见 CHANGELOG「范围说明」）。本仓库自己的 `tools/` 下的工具（builder、probes 以及后面写的加速工具）是开发用工具，不在此列。不要碰 owl（gowvp/owl）。
- 必须同时支持 Linux、Windows、macOS。
- 优先级：先做 owl 现在用到的功能（CHANGELOG 功能清单里带 ★ 的项），再补齐其余功能。

## 2. 术语
- 官方版（oracle）：官方 C++ ZLMediaKit，用 Docker 镜像 zlmediakit/zlmediakit@sha256:40559c9d9c6c46407dab6dca40f5a7bd17a125e3a59e2eef9b991e64a45f47fb 运行，对应上游提交 874c96f7d07f4aedd486fdc465f4894f00ffaa60。镜像里带 ffmpeg。
- Go 版：本仓库实现的 MediaServer。
- 金样（golden）：官方版的真实输出保存成的文件，放在 testdata/golden/，Go 版的测试结果要和它一致。
- 探针（probe）：用上游 C++ 源码编译出的小程序，用来查看某个纯函数或解析器的真实输出，放在 tools/probes/。只在黑盒测试看不到细节、又必须知道官方版真实结果时才用。
- 对外效果：客户端（浏览器、播放器、推流端、owl、Hook 接收端）通过网络、命令行、配置文件和磁盘文件能观察到的一切。范围和比对标准见 docs/architecture.md 的 ADR-017。

## 3. 参考资料（只读，不要修改）
- 上游源码参考副本：/Users/pg506/Documents/go-zlmediakit-ref/（环境变量 ZLM_REF_DIR 可以覆盖位置，默认是仓库上一级目录里的 go-zlmediakit-ref）。里面四个目录都锁定了固定提交：
  - ZLMediaKit：874c96f7d07f4aedd486fdc465f4894f00ffaa60
  - ZLToolKit：ecd9fcf54ec0ff965187e7c12c9bb5013bbeb371
  - jsoncpp：ca98c98457b1163cca1f7d8db62827c115fec6d1
  - media-server：21c4451ff2e4c4bb1c817e606c8b4e5deac1e719
- 官方版实测数据包：go-zlmediakit-ref/oracle-baseline/（--help、-v、getApiList、getServerConfig、启动后被改写的 config.ini 等）。
- 上游自带的测试：ZLMediaKit/tests/（CMakeLists.txt 里有 11 个门禁用例）和 ZLMediaKit/tests/integration/*.py。
- 读上游源码是为了弄清行为和边界条件（包括对外可见的怪癖），不是为了照抄它的结构。功能和上游源码的对照见 docs/source-map.md。

## 4. 效果一致的写法
- 必须和官方版一致的是对外效果：命令行（参数、`--help`、`-v` 输出、退出码）、config.ini、HTTP API（路径、参数、校验顺序、错误码和错误信息、响应内容）、Hook 请求（时机、路径、JSON 字段）、协议里的控制文本（HTTP、RTSP、SDP、RTMP 命令、m3u8 等）、录制和切片在磁盘上的目录与文件名、媒体输出的轨道和参数。逐项的比对标准见 docs/architecture.md 的 ADR-017。
- 响应 JSON、Hook 请求里出现的文字（含中文、错别字、大小写、空格）原样保留；写进日志的文字不要求与官方版一致。
- JSON 响应要和官方版逐字节一致：键按字母序，缩进用制表符，冒号前后各一个空格，值是对象或数组时，冒号后面先跟一个空格再换行，即 `"data" : ` 行末保留这个空格，末尾带换行，非 ASCII 字符转成 \uXXXX（这是 jsoncpp 的输出风格）。
- config.ini 的章节、键名、默认值、注释沿用上游 conf/config.ini，一字不改。
- 内部写法用 Go 的风格：用 interface、结构体组合、goroutine、channel、`context`、标准库（`net/http`、`net`、`encoding/json`、`crypto/*`、`log/slog` 等）。不写虚函数、继承、模板、`std::` 容器、`shared_ptr` 的模拟，不为了「长得像上游」加抽象层。包按功能分，放 internal/ 下，名字和文件名按 Go 习惯起，不要求和上游的目录、文件、类名对应。
- 工作方式：先写测试（黑盒用例加官方版金样），再读上游对应的 .cpp/.h 弄清行为和边界，然后用 Go 的风格写实现，只要请求和响应和官方版一致，代码怎么写由 Go 的习惯决定。
- 对外可见的怪癖（错别字、字段大小写、奇怪的状态码、参数缺省行为）照旧；只存在于内部实现里的怪癖不照抄。
- 和上游源码字面不一致时，以官方版实际运行结果为准，并在代码注释里写明依据。
- 想偏离官方版的对外效果（比如 Go 做不到）时，先在卡片评论里写明原因，审查通过后登记到 docs/deviations.md（模块、官方版行为、Go 版行为、原因）。只登记对外可见的差异，内部实现不同不用登记。
- 可以写工具加快开发，放在 tools/ 下：从上游源码提取接口规格、生成用例骨架、比对两个服务地址的返回等。工具要有测试和用法说明；它们产出的规格和用例骨架提交进仓库，由功能卡引用。

## 5. 测试先行（最重要）
每张功能卡都按这个顺序做，审查会逐步核对：
1. 先写测试，再写实现。黑盒测试是主力：HTTP 接口、Hook、协议、命令行、媒体输出，用 conformance 测试台。同一份测试代码既能对官方版跑（ZLM_TARGET=oracle），也能对 Go 版跑（ZLM_TARGET=go）。用法见 docs/testing.md。
2. 纯函数、解析器这类内部逻辑，用 Go 自己的单元测试。只有「必须知道官方版真实结果才能写出期望值」时，才在 tools/probes/ 写 C++ 探针，用上游源码编译运行，得到真实输出存成金样（testdata/golden/）。用法见 docs/probes.md。
3. 先对官方版跑，把结果录成金样（ZLM_RECORD=1）。金样连录 3 次必须一致才算稳定。
4. 再写 Go 实现，用同一套测试跑 Go 版，结果必须和金样一致。
5. 确实允许不同的地方（时间戳、随机串、端口、耗时）必须在测试里显式列出并写明原因，不许悄悄放宽断言。
6. 提交顺序：先提交测试和金样（test: ...），再提交实现（feat: ...）。
7. 功能还没实现的测试，按 docs/testing.md 标成「Go 版待实现」，实现这个功能的卡负责去掉标记。不能为了加快测试而新增跳过条件、缩短协议观察时间或放宽断言。标记里必须写负责的卡片编号和去掉标记的条件，缺一不合入。
8. 上游自带的测试按功能复用：tests/integration/*.py 直接对 Go 版 MediaServer 运行；tests/CMakeLists.txt 里的 11 个门禁用例（test_av1_rtmp、test_amf、test_hls_cookie_data、test_http_cookie_path_bounds、test_media_source_tracks、test_rtcp_xr_bounds、test_rtmp_audio_bounds、test_rtp_session_bounds、test_sortor、test_stun_attribute_bounds、test_webrtc_regression），由实现对应功能的卡，把用例里的输入数据和期望结果改写成 Go 测试（断言对外行为，不要求结构相同）。
9. 测试之间互相独立，不依赖执行顺序和别的用例留下的状态；有并发的代码要加 -race 跑。
10. 测试要全：每张功能卡在开工前的研发方案评论里写「覆盖矩阵」——行是这张卡的功能点，列是下面的用例类别，每格写对应的用例名，或写「不适用：原因」。审查逐格核对，有空格的不合入。用例类别：
    - 正常路径；
    - 必填参数缺失（每个必填参数各一例）；
    - 参数类型或取值非法（空串、超长、特殊字符、中文、负数、零、越界）；
    - 鉴权（`api.secret` 缺失、错误；Hook 放行、拒绝、超时、返回非法内容）；
    - 重复调用与幂等（重复添加、重复关闭、关闭不存在的对象）；
    - 状态变化（先建后删、断线重连、重启之后的表现）；
    - 并发（多个客户端同时操作，加 -race 跑）；
    - 对端异常（超时、半包、乱序、畸形报文、中途断开）；
    - 官方版与 Go 版对照（同一个用例两边各跑一遍，结果一致）。
11. 协议转换和媒体输出按「推流协议 × 播放协议 × 编码」的矩阵逐格对照，用 ffprobe 解析后比较（ADR-017 第二条）。官方版本身不支持的格子，也要对照「不支持时的表现」（状态码、错误信息、连接是否断开）。
12. 覆盖率：交付评论里贴语句覆盖率。单元测试用 `go test -race -cover`；黑盒用例跑到的代码（对照台启动的 Go 版进程）用 `go build -cover` 加 `GOCOVERDIR` 统计，两份合并后看总数，做法见 docs/testing.md。新增的包合并后低于 80% 的，逐个列出没覆盖的函数并说明原因（比如只有 Windows 才会走到的分支）。覆盖率只是底线，不能代替第 10 条的覆盖矩阵。

## 6. 选库规则
1. 标准库能做的用标准库，不引第三方库，也不自己重写（HTTP 服务和客户端、JSON、TLS、定时器、并发都有现成的）。
2. 标准库不够，先看有没有现成的成熟 Go 库（比如 WebRTC 用 pion）。能用，并且用测试证明效果和官方版一致，就用。引入第三方库时在卡片评论里写明用途、维护是否活跃、依赖多不多、许可证、`CGO_ENABLED=0` 下能不能在三平台构建。
3. 没有可用的库，需要的功能代码量不大，就读上游弄清行为后用 Go 自己写。
4. 前三条都行不通才用 CGO。用之前必须在卡片评论里说明理由，并保证 Linux、Windows、macOS 都能构建。
5. HTTP 服务和客户端只用标准库 `net/http`（路由用 `http.ServeMux`），不引入 gin、echo、fiber、chi 等 Web 框架。`net/http` 的默认行为和官方版不同的地方，在它之上做薄封装。
6. 整块功能如果已有成熟的开源 Go 库或开源项目能直接用，就直接用，不自己重写。WebRTC 用 pion（`webrtc`、`ice`、`dtls`、`srtp`、`turn`）；RTSP、RTMP、HLS、MPEG-TS、fMP4 先评估 bluenviron 系列（`gortsplib`、`gortmplib`、`gohlslib`、`mediacommon`），再评估 `mp4ff`、`go-mp4`、`go-astits`；WebSocket 用 `coder/websocket`。库的行为和官方版对不上时，先在库外做薄封装，封装不了才自己写，并在评论里写明原因。评估记录按第 2 条写。

## 7. 三平台要求
- 代码要能在 Linux、Windows、macOS 上 go build ./... 和 go test ./...。平台专属代码放在带后缀的文件（_linux.go、_windows.go、_unix.go、_darwin.go）或用 build tag。
- 交付前至少跑：CGO_ENABLED=0 下 GOOS=linux、GOOS=windows、GOOS=darwin 的 go build ./...。
- 官方镜像只能验证 Linux 行为。Windows、macOS 专有分支（比如 Windows 下 restartServer 写 RestartServer.cmd、不支持 daemon）按上游源码里的行为实现，并用单元测试覆盖。

## 8. 写作规矩
- 写 Go 代码用现代写法（按 go.mod 里的 Go 版本）：any、slices、maps、min/max 内建函数、for range 整数、errors.Join 等，不写过时的写法。
- 每个函数（包括很简单的）都要有中文白话注释，写明职责和这样设计的理由；注释只写现在的行为，不写修改历史。局部变量不用注释。
- 文档、README、注释、提交信息一律用「实现××功能」的口径，不写「移植」「转移」「转写」「翻译 ZLM」。
- 函数尽量不超过 40 行、嵌套不超过 3 层、参数不超过 5 个；必须超出时，在注释里说明理由。
- 固定的阈值、上限、前缀放在文件顶部，用有名字的常量并写注释。
- 外部输入（网络、文件、命令行）要校验长度上限、格式和空值；但对外效果以和官方版一致为先，官方版没有校验的地方先和官方版保持一致，并在卡片评论里写明。
- 错误处理：只有「尽力清理」类调用（关闭句柄、删临时文件、回收资源）允许写 `_ =`，且该行行尾必须有 `// 尽力清理：<原因>`；其余错误一律处理或返回。不用全局变量传递业务状态（进程级共享对象在 main 里创建，通过参数或字段传入）；不静默吞异常。
- 标准库已有的功能不自己重写（例如 `slices.Contains`、`net/http`）。
- 日志一律用标准库 `log/slog`：官方版的 Trace、Debug、Info、Warn、Error 依次对应 slog 级别 -8、-4、0、4、8（Trace 用自定义级别 `slog.Level(-8)`）。不实现上游的 `Logger`、`LogChannel`、`ConsoleChannel`、`FileChannel`、`AsyncLogWriter`，不照抄上游日志的格式和文字。命令行的日志选项（`--level`、`--max_day`、`--log-slice`、`--log-size`、`--log-dir`）仍要接受，`--help` 输出和官方版一致，再映射到 slog 的级别和日志文件滚动。
- 测试里不用固定 `time.Sleep` 等结果，必须用事件或轮询加超时。
- 不重构、不优化与当前卡片无关的代码。
- 通道累计流量统计是可选扩展：未配置有效回调地址时不得启动流量 Tracker、扫描或定时报告，优先复用现有计数位置，绝不修改既有对外接口/回调语义。新统计代码需比较旧版、新版关闭及启用三组真实相同场景性能。
- 不要新增 NOTICE 文件，不要改 LICENSE，不要改 owl 相关内容。

## 9. 提交与交付
- 一个提交只做一件事，信息格式：feat|fix|refactor|docs|chore|test: 简述变更内容。
- 只在自己卡片的 worktree 里改动，不动主工作区和别的 worktree；不 push，不合并（审查通过后由调度者统一合入）。
- 开发、提交、独立审查和合入时按改动范围验证。提交前要求 `gofmt -l .` 无输出，`go vet ./...`、`go build ./...`、三平台交叉编译和 `go test -count=1 -skip '^TestRepo_crossBuild$' ./tools/repoguard` 通过。另跑受影响的测试、真实链路和必要的竞态检查，保留每卡独立审查。同一提交、环境和参数的检查复用已有结果或等待在跑的任务，普通测试、测试台竞态和被测进程竞态分别记录。
- 整个批次开发、审查和合入完成后，在发布前对最终候选提交统一跑一次全量 `go test ./...`，按 [docs/testing.md](docs/testing.md#发布前全量检查) 执行并保留日志和退出码。开发和合入不逐卡跑全量。未跑、跳过和失败都要单列，不计通过。失败须保留原始证据，定位、修复后定向复验，最终候选提交全量通过才能发布。
- 临时文件放仓库根目录的 tmp/ 下（已被 .gitignore 忽略），做完清理。
- 每张功能卡交付时同步更新 CHANGELOG.md 的功能清单：把已实现且有测试证据的项勾上，并在行尾补「（测试：`路径`）」；没有测试证据的不能勾。
- 交接时写清楚：做了什么；怎么验证的（命令和结果）；官方版与 Go 版结果对照；已知差异和风险；提交了哪些内容。
