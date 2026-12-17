# go-zlm 项目规则

所有开发和审查的人（包括 AI 子 agent）开工前必须读完本文件。

## 1. 项目是什么
- go-zlm 是用 Go 从零实现的流媒体服务器，目标是和官方 C++ 版 ZLMediaKit 在对外行为上 1:1 一致：Hook 回调、HTTP API、配置文件 config.ini、命令行参数、日志、数据结构、业务逻辑都要一样，连怪癖也照旧。
- 核心不是「更好的代码」，而是「一份行为一模一样的 Go 版 ZLM」。拿不准时，以官方 C++ 版的真实运行结果为准。
- 可执行文件叫 MediaServer，入口在 cmd/MediaServer。
- 永久不做的功能：SRT、ONVIF；上游仓库里的 C API、各语言绑定、Python 插件、Android/iOS 工程、`player/`、`package/`、`docker/`、`k8s/`、`tools/`、`postman/`（均非官方 MediaServer 进程对外运行行为，详见 README「范围说明」）。本仓库自己的 `tools/builder`、`tools/probes` 是测试用工具，不在此列。不要碰 owl（gowvp/owl）。
- 必须同时支持 Linux、Windows、macOS。
- 优先级：先做 owl 现在用到的功能（README 功能清单里带 ★ 的项），再补齐其余功能。

## 2. 术语
- 官方版（oracle）：官方 C++ ZLMediaKit，用 Docker 镜像 zlmediakit/zlmediakit@sha256:40559c9d9c6c46407dab6dca40f5a7bd17a125e3a59e2eef9b991e64a45f47fb 运行，对应上游提交 874c96f7d07f4aedd486fdc465f4894f00ffaa60。镜像里带 ffmpeg。
- Go 版：本仓库实现的 MediaServer。
- 金样（golden）：官方版的真实输出保存成的文件，放在 testdata/golden/，Go 版的测试结果要和它一致。
- 探针（probe）：用上游 C++ 源码编译出的小程序，用来产出模块级金样，放在 tools/probes/。

## 3. 参考资料（只读，不要修改）
- 上游源码参考副本：/Users/pg506/Documents/go-zlmediakit-ref/（环境变量 ZLM_REF_DIR 可以覆盖位置，默认是仓库上一级目录里的 go-zlmediakit-ref）。里面四个目录都锁定了固定提交：
  - ZLMediaKit：874c96f7d07f4aedd486fdc465f4894f00ffaa60
  - ZLToolKit：ecd9fcf54ec0ff965187e7c12c9bb5013bbeb371
  - jsoncpp：ca98c98457b1163cca1f7d8db62827c115fec6d1
  - media-server：21c4451ff2e4c4bb1c817e606c8b4e5deac1e719
- 官方版实测数据包：go-zlmediakit-ref/oracle-baseline/（--help、-v、getApiList、getServerConfig、启动后被改写的 config.ini 等）。
- 上游自带的测试：ZLMediaKit/tests/（CMakeLists.txt 里有 11 个门禁用例）和 ZLMediaKit/tests/integration/*.py。

## 4. 一比一的写法
- 目录、文件、类型、函数、配置项、JSON 字段都和上游一一对应。上游 src/Rtsp/RtspSession.cpp 对应 Go 的 src/rtsp/rtsp_session.go：目录全小写，文件名把驼峰改成下划线小写。类型名保持上游类名（如 RtspSession）；方法名只为满足 Go 的导出规则改首字母大小写，其余字符不变。
- 逻辑照搬：先读懂上游对应的 .cpp/.h 再写 Go。不要自作主张「改进」，不要合并或拆分上游没有拆开的流程。日志、响应 JSON、Hook 请求里出现的文字（含中文、错别字、大小写、空格）原样保留。
- JSON 响应要和官方版逐字节一致：键按字母序，缩进用制表符，冒号前后各一个空格，值是对象或数组时，冒号后面先跟一个空格再换行，即 `"data" : ` 行末保留这个空格，末尾带换行，非 ASCII 字符转成 \uXXXX（这是 jsoncpp 的输出风格）。
- config.ini 的章节、键名、默认值、注释沿用上游 conf/config.ini，一字不改。
- 和上游源码字面不一致时，以官方版实际运行结果为准，并在代码注释里写明依据。
- 想偏离上游行为（比如 Go 做不到）时，先在卡片评论里写明原因，审查通过后登记到 docs/deviations.md（模块、上游行为、Go 版行为、原因）。

## 5. 测试先行（最重要）
每张功能卡都按这个顺序做，审查会逐步核对：
1. 先写测试，再写实现。测试分两类：
   - 黑盒测试（HTTP 接口、Hook、协议、命令行）：用 conformance 测试台。同一份测试代码既能对官方版跑（ZLM_TARGET=oracle），也能对 Go 版跑（ZLM_TARGET=go）。用法见 docs/testing.md。
   - 模块测试（纯函数、解析器、数据结构）：在 tools/probes/ 写 C++ 探针，用上游源码编译运行，得到真实输出，存成金样（testdata/golden/），Go 测试读金样断言。用法见 docs/probes.md。
2. 先对官方版跑，把结果录成金样（ZLM_RECORD=1）。金样连录 3 次必须一致才算稳定。
3. 再写 Go 实现，用同一套测试跑 Go 版，结果必须和金样一致。
4. 确实允许不同的地方（时间戳、随机串、端口、耗时）必须在测试里显式列出并写明原因，不许悄悄放宽断言。
5. 提交顺序：先提交测试和金样（test: ...），再提交实现（feat: ...）。
6. 功能还没实现的测试，按 docs/testing.md 标成「Go 版待实现」，这样 go test ./... 在每次合入后都是绿的；实现这个功能的卡负责去掉标记。标记里必须写负责的卡片编号和去掉标记的条件，缺一不合入。
7. 上游自带的测试也要翻成 Go 测试跑一遍：tests/CMakeLists.txt 里的 11 个门禁用例（test_av1_rtmp、test_amf、test_hls_cookie_data、test_http_cookie_path_bounds、test_media_source_tracks、test_rtcp_xr_bounds、test_rtmp_audio_bounds、test_rtp_session_bounds、test_sortor、test_stun_attribute_bounds、test_webrtc_regression），以及 tests/integration/*.py（直接对 Go 版 MediaServer 运行）。谁实现对应模块，谁负责翻对应的用例。
8. 测试之间互相独立，不依赖执行顺序和别的用例留下的状态；有并发的代码要加 -race 跑。

## 6. 选库规则
1. 先看有没有现成的 Go 库能做同样的事（比如 WebRTC 用 pion）。能用，并且用测试证明结果和官方版一致，就用 Go 库。标准库能做的不引第三方库。引入第三方库时在卡片评论里写明用途、维护是否活跃、依赖多不多。
2. 没有可用的 Go 库，而且需要的上游 C/C++ 代码量不大，就用 Go 重写需要的函数。
3. 前两条都行不通才用 CGO。用之前必须在卡片评论里说明理由，并保证 Linux、Windows、macOS 都能构建。

## 7. 三平台要求
- 代码要能在 Linux、Windows、macOS 上 go build ./... 和 go test ./...。平台专属代码放在带后缀的文件（_linux.go、_windows.go、_unix.go、_darwin.go）或用 build tag。
- 交付前至少跑：CGO_ENABLED=0 下 GOOS=linux、GOOS=windows、GOOS=darwin 的 go build ./...。
- 官方镜像只能验证 Linux 行为。Windows、macOS 专有分支（比如 Windows 下 restartServer 写 RestartServer.cmd、不支持 daemon）按上游源码实现，并用单元测试覆盖。

## 8. 写作规矩
- 写 Go 代码用现代写法（按 go.mod 里的 Go 版本）：any、slices、maps、min/max 内建函数、for range 整数、errors.Join 等，不写过时的写法。
- 每个函数（包括很简单的）都要有中文白话注释，写明职责和这样设计的理由；注释只写现在的行为，不写修改历史。局部变量不用注释。
- 文档、README、注释、提交信息一律用「实现××功能」的口径，不写「移植」「转移」「转写」「翻译 ZLM」。
- 函数尽量不超过 40 行、嵌套不超过 3 层、参数不超过 5 个；为了和上游保持 1:1 必须超出时，在注释里说明。
- 固定的阈值、上限、前缀放在文件顶部，用有名字的常量并写注释。
- 外部输入（网络、文件、命令行）要校验长度上限、格式和空值；但行为以和上游一致为先，上游没有校验的地方先和上游保持一致，并在卡片评论里写明。
- 错误处理：只有「尽力清理」类调用（关闭句柄、删临时文件、回收资源）允许写 `_ =`，且该行行尾必须有 `// 尽力清理：<原因>`；其余错误一律处理或返回。不用全局变量传递业务状态（上游本来就是单例的除外，加注释说明）；不静默吞异常。
- 标准库已有的功能不自己重写（例如 `slices.Contains`）。
- 测试里不用固定 `time.Sleep` 等结果，必须用事件或轮询加超时。
- 不重构、不优化与当前卡片无关的代码。
- 不要新增 NOTICE 文件，不要改 LICENSE，不要改 owl 相关内容。

## 9. 提交与交付
- 一个提交只做一件事，信息格式：feat|fix|refactor|docs|chore|test: 简述变更内容。
- 只在自己卡片的 worktree 里改动，不动主工作区和别的 worktree；不 push，不合并（审查通过后由调度者统一合入）。
- 提交前必须通过：gofmt -l . 无输出、go vet ./...、go build ./...、go test ./...、三平台交叉编译。
- 临时文件放仓库根目录的 tmp/ 下（已被 .gitignore 忽略），做完清理。
- 每张功能卡交付时同步更新 README.md 的功能清单：把已实现且有测试证据的项勾上，并在行尾补「（测试：`路径`）」；没有测试证据的不能勾。
- 交接时写清楚：做了什么；怎么验证的（命令和结果）；官方版与 Go 版结果对照；已知差异和风险；提交了哪些内容。
