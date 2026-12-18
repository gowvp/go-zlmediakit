> **已作废（2026-12-18）**：本文件是旧版 `docs/architecture.md` 的原文。新原则是「对外效果一致，内部用 Go 的写法」，其中的 ADR-001～015 已被 `docs/architecture.md` 里的 ADR-016 取代，只供查阅，不再作为约束。

# 架构决策记录（ADR-001 ～ ADR-015）

## 用途

本文档记录 go-zlm（MediaServer）在实现与官方 C++ ZLMediaKit 对外行为 1:1 一致时，**影响全局**的设计取舍。后续功能卡实现协议、HTTP API、Hook、配置与基础设施时，应先对照本文档，避免各卡各自发明规则。

依据以固定提交的上游参考副本为准（见根目录 `AGENTS.md` 第 3 节）；与上游源码字面不一致时，以官方版实测行为为准，并在代码或 `docs/deviations.md` 中登记。

## 使用规则

1. **评审通过后**，已有 ADR（ADR-001 ～ ADR-015）的「决定」与「对各卡的约束」视为全体后续卡的硬约束，**不得改写旧条正文**。
2. 需要变更已通过的决策时，只能 **新增 ADR**（从 ADR-016 起递增），并在新 ADR 的「理由」中说明取代哪一条、依据是什么。
3. 审查功能卡时，应对照各 ADR 的「对各卡的约束」逐条在代码与测试中核对。

## 目录

| 编号 | 标题 | 一句话决定 |
|------|------|------------|
| ADR-001 | 目录与命名 | 路径、文件名、类型名、配置键与上游一一对应，按 `AGENTS.md` 与 `docs/source-map.md` 映射 |
| ADR-002 | EventPoller 模型 | 每个 `EventPoller` 对应单线程串行执行；跨线程用 `async`/`async_first`/`sync`；Go 用 goroutine + netpoll 等价此模型 |
| ADR-003 | Buffer 与发送 | 保留 `Buffer`/`BufferRaw`/`BufferLikeString`/`BufferList` 语义；发送背压由 `SEND_TIME_OUT_SEC` 与发送队列决定，非 config.ini 键 |
| ADR-004 | 对象生命周期 | 无 GC 析构：在等价时刻显式 `Close`/`Release`；计数用 `ObjectStatistic`；循环引用用 `weak_ptr` 同等手段 |
| ADR-005 | 错误与异常边界 | 网络错误用 `SockException`；HTTP API 边界用 `ApiRetException` 族，仅在同 poller 任务边界 recover |
| ADR-006 | 单例与全局状态 | 仅上游本为单例的类型可做包级单例；`onceToken` 登记默认配置；业务状态不得借全局变量传递 |
| ADR-007 | 配置读取与热加载 | `GET_CONFIG` 为进程内缓存 + `kBroadcastReloadConfig` 刷新，不是每次读文件 |
| ADR-008 | 时间 | 默认 `getCurrentMillisecond()` 为单调流逝时间；`system_time=true` 为墙钟；日志与 HTTP `Date` 用墙钟 |
| ADR-009 | 测试分层 | 探针金样 + conformance 黑盒 + `-race`；金样连录 3 次一致 |
| ADR-010 | Linux / Windows / macOS | 平台差异进 `_linux.go` 等；daemon/绑核/sendfile/`SO_REUSEPORT` 按上游分支实现 |
| ADR-011 | `getStatistic` 空闲金样 | 与 `oracle-baseline/getStatistic.json` 逐字段对齐（同启动条件与 `-t`）；做不到则登记 `deviations.md` |
| ADR-012 | C++ 语法特性的固定对应写法 | 静态成员、构造函数、重载、运算符、参数/默认实参、基本类型与整数提升的固定 Go 写法，补充 ADR-001 |
| ADR-013 | 类继承、虚函数与接口 | 公有继承写成嵌入；虚函数用接口加 vptr 字段分派，`Init`、`Close` 复现构造与析构顺序；多态类的引用写成 `I类名`；继承模板参数的类模板按实例展开 |
| ADR-014 | 标准容器的固定对应写法 | `std::X` 写成 `toolkit/util` 里的 `Std_X`；有序容器带比较函数；遍历顺序可观察的无序容器必须复现 libstdc++ 的顺序；继承容器的类嵌入对应的 `Std_X` |
| ADR-015 | 成员函数模板、`std::` 类型名与 `nullptr_t` 形参 | 成员函数模板写成 `类名_方法名[T](接收者, …)`；`std::` 类型统一 `Std_` 前缀；异常用 panic 与 recover；`nullptr_t` 形参省略并保留编号 |

---

## ADR-001 目录与命名

### 决定

- 上游 `ZLMediaKit/src/<Module>/FooBar.cpp` 对应 Go `src/<module>/foo_bar.go`（模块目录全小写，文件名驼峰转下划线小写）。
- **类型名、函数名、方法名**与上游同名；只有需要导出时才把首字母改成大写，**其余字符（含下划线）一律不变**。例如 `onRecv` → `OnRecv`，`async_first` → `Async_first`，`for_each` → `For_each`；**不得**擅自改成驼峰（如 `AsyncFirst`）。
- **公开数据成员**（上游无 `_` 前缀）：需要导出时同样只改首字母，如 `app` → `App`，`vhost` → `Vhost`。
- **私有数据成员**（上游以 `_` 开头）：去掉前导下划线，其余字符不变，首字母保持小写，如 `_media_info` → `media_info`、`_sessionid` → `sessionid`（示例见 `ZLMediaKit/src/Rtsp/RtspSession.h:93`）。下列两种情形**保留**前导下划线：(a) 去掉后会与同类型的方法同名，例如私有成员 `_size` 与私有方法 `size()`，写成 `_size`；(b) 去掉后是 Go 关键字、不能作字段名，例如上游 `SockType _type`（`ZLToolKit/src/Network/Socket.h:177`）、`_map`（`ZLMediaKit/server/WebApi.h:264`）、`MediaSinkInterface::Ptr _interface`（`ZLMediaKit/src/Rtp/RtpSender.h:123`），Go 中分别保持 `_type`、`_map`、`_interface`。
- 上游配置键常量形如 `General::kEnableVhost`、`Rtsp::kDirectProxy`（定义见 `ZLMediaKit/src/Common/config.h:241`、`config.cpp:98`、`config.cpp:252`）：Go 中包名小写，导出常量按 `kXxx` → `KXxx`（如 `KEnableVhost`、`KDirectProxy`），字符串值与 `mINI` 键名一致（如 `general.enableVhost`）。
- **局部变量与参数**不强制命名，但优先沿用上游原名；若与 Go 关键字冲突则自行改名（如 `type` → `typ`）。
- `cmd/MediaServer`、`server/`、`toolkit/*`、`jsoncpp/`、`src/*` 等顶层布局以 `docs/source-map.md` 为准，不得擅自合并上游未合并的模块。

### 理由

- 项目规则 `AGENTS.md` 第 4 节要求目录、类型、配置项、JSON 字段与上游一一对应。
- `docs/source-map.md` 给出各模块行数级对照与固定提交哈希，避免实现漂移到错误上游版本。

### 对各卡的约束

- 新增 .go 文件前，在参考副本中定位对应 `.cpp/.h`，路径与命名符合本节与 `docs/source-map.md`。
- 代码评审须能指出每张卡改动文件的上游源文件路径。
- 不得引入 `AGENTS.md` / `source-map` 未列出的顶层包来承载 MediaServer 本体逻辑（`api/`、`Onvif`、`srt` 等明确排除项除外）。

---

## ADR-002 EventPoller 模型

### 决定

- **一个 `EventPoller` = 一个轮询线程**（Go：一个 goroutine），线程名为 `event poller 0`、`event poller 1`、…（`ZLToolKit/src/Thread/TaskExecutor.cpp:234-244`；官方空闲态 `getThreadsLoad.json` 中 `name` 字段同格式）。
- **Work 池**独立：`WorkThreadPool` 创建名为 `work poller N` 的 `EventPoller`，优先级更低，且 `register_thread=false`（`ZLToolKit/src/Thread/WorkThreadPool.cpp:28-31`）。
- 绑定到某 poller 的对象（`Socket`、`Session`、定时器回调）应在该 poller 线程上执行业务逻辑；同线程免锁与上游一致。
- **跨 poller / 跨线程**：使用 `async` / `async_first`；`may_sync=true` 且当前已是 poller 线程时任务同步执行（`ZLToolKit/src/Poller/EventPoller.cpp:324-328`）。需要阻塞等待完成时用 `sync` / `sync_first`（信号量 + `async`，`ZLToolKit/src/Thread/TaskExecutor.cpp:93-105`）。
- **定时器**：`doDelayTask` 将任务放入按触发时间排序的 `_delay_task_map`，在 `getMinDelay`/`flushDelayTask` 中驱动（`ZLToolKit/src/Poller/EventPoller.cpp:646-672`）。
- **命令行 `-t` / `--threads`**：同时设置 `EventPollerPool::setPoolSize` 与 `WorkThreadPool::setPoolSize`，默认 `thread::hardware_concurrency()`（`ZLMediaKit/server/main.cpp:172-177`、`281-282`）。`setPoolSize` 须在创建网络对象之前调用（`main.cpp:276-277`）。
- **`--affinity`**：同时作用于 `EventPollerPool::enableCpuAffinity` 与 `WorkThreadPool::enableCpuAffinity`（`main.cpp:283-284`）。实际绑核调用 `setThreadAffinity(cpu_index)`，**仅在 Linux 且非 Android** 使用 `pthread_setaffinity_np`；其他平台调用无效并返回 false（`ZLToolKit/src/Util/util.cpp:626-642`）。关闭 affinity 时仍创建线程，只是不绑核。
- **Go 等价策略（上游无 netpoll，属 Go 版设计取舍）**：
  - 每个 poller 一个 goroutine + 任务队列 + 定时器堆，语义对齐上游 `EventPoller`。
  - TCP/UDP 读使用 `net.Conn` 阻塞读放在**独立读 goroutine**（或 `netpoll` 唤醒后读），读到数据后通过对应 `EventPoller.Async` 投递 `onRead`/session 处理，保证业务回调仍在 poller goroutine 上串行执行。
  - poller goroutine 上不得长时间阻塞（不含 `sync` 等待自己的任务这种与上游一致的行为）。

### 理由

- 上游网络栈以 `EventPoller` 为轴心（`ZLToolKit/src/Poller/EventPoller.h`）；`Socket` 跨线程改事件通过 `async` 投递（`EventPoller.cpp:306-308`）。
- 官方 `help.txt` 与 `getThreadsLoad.json` 证实线程名与 `-t` 含义。

### 对各卡的约束

- `Socket`、`Session`、`MediaSource` 等持有 `getPoller()` 的类型，可变状态默认只在所属 poller goroutine 读写；其他 goroutine 必须通过 `Async`/`Async_first`/`Sync`/`Sync_first` 切换。
- 实现 `-t`、`--affinity` 时须同时配置 event 池与 work 池，顺序与 `main.cpp` 一致。
- 实现 `getThreadsLoad` API 时，`name` 字段须为 `event poller N`，`load`/`delay`/`fd_count` 语义对齐 `TaskExecutor` 统计（见 `ZLToolKit/src/Thread/TaskExecutor.cpp`）。
- 不得在 poller 上直接做磁盘 IO、同步 SQL、无超时的外部 HTTP 等长时间阻塞。

---

## ADR-003 Buffer 与发送

### 决定

- 类型语义与上游一致（`ZLToolKit/src/Network/Buffer.h`）：
  - **`Buffer`**：抽象缓冲；`BufferRaw` 可扩容字节块（池化见 `Buffer.cpp`）；`BufferLikeString` 带头部偏移的字符串缓冲；`BufferList` 批量发送抽象（`BufferSock.h:53-70`）。
- **批量发送**：`BufferList::create` 按平台选择实现（`ZLToolKit/src/Network/BufferSock.cpp:464-492`）：
  - Windows：TCP 用 `BufferSendMsg`（WSASend）；UDP 用 `BufferSendTo`。
  - Linux：TCP 用 `sendmsg`（`BufferSendMsg`）；UDP 用 `sendmmsg`（`BufferSendMMsg`）。
  - 其他 Unix（含 macOS）：TCP `sendmsg`；UDP `sendto` 循环（`BufferSendTo`）。
- Go 对应：多片发送优先 `net.Buffers`（等价 `writev`/`sendmsg` 语义），分支结构与上游 `#if` 一致，放入 `_linux.go` / `_windows.go` / `_darwin.go`。
- **发送队列与背压**（`ZLToolKit/src/Network/Socket.cpp`）：
  - 待发数据进 `_send_buf_waiting`，刷出时组成 `BufferList` 放入 `_send_buf_sending`（约 `778-811` 行）。
  - 不可写时累计 `_send_flush_ticker`；超过 `_max_send_buffer_ms` 则 `emitErr(SockException(Err_other, "socket send timeout"))` 并断开（`458-462` 行）。
  - 默认超时秒数为宏 **`SEND_TIME_OUT_SEC`（10）**（`Socket.h:56`、`776`），可通过 `setSendTimeOutSecond` 调整（`Socket.cpp:973-974`）。
  - **不存在** `config.ini` 键 `sock_flush_timeout`；实现不得凭空增加该配置项。

### 理由

- 官方行为由 `Socket` 实现与常量宏定义，而非 `mINI`。
- `BufferList` 平台分支在上游已固定，Go 需保持同一优选路径与回退路径。

### 对各卡的约束

- 实现 `toolkit/network` 的 `Buffer*` 与 `Socket` 发送路径时，须保留 waiting/sending 两级队列与超时断开文案 `"socket send timeout"`。
- 性能优化不得绕过 `BufferList::create` 的平台分支约定。
- conformance 若比对发送超时行为，超时门槛以 `SEND_TIME_OUT_SEC` 为准，不从 config.ini 读。

---

## ADR-004 对象生命周期

### 决定

- 上游依赖 **`shared_ptr` 析构** 触发的侧效应，Go **无 finalizer 业务**，须在**同一逻辑时刻**显式调用幂等的 `Close()`/`Release()`/`unregist` 等等价函数。
- **已核实的析构/释放侧效应示例**：
  - `MediaSource::~MediaSource` → `unregist()`；成功则从全局表移除并 `emitEvent(false)` 触发流注销广播（`ZLMediaKit/src/Common/MediaSource.cpp:88-94`、`563-575`）。
  - `ObjectStatistic<T>`：构造 `++`、析构 `--`，供 `getStatistic` 使用（`ZLToolKit/src/Util/util.h:193-216`；`WebApi.cpp:568-587`）。
  - `getOwnership()` 用带 `weak_ptr<MediaSource>` 的自定义 deleter 在最后一个 ownership 释放时清 `_owned` 标志（`MediaSource.cpp:96-110`）。
- **`weak_ptr` 用法**：流注册表 `weak_ptr<MediaSource>`（`MediaSource.cpp:32`）；`setListener(weak_ptr<MediaSourceEvent>)`（`147` 行）；定时器与异步回调中 `weak_ptr` + `lock()` 判断对象仍存活（如 `MultiMediaSourceMuxer.cpp:55-62`）。
- Go 对应：
  - 打破循环引用：优先 `weak.Pointer`（Go 1.27+）或显式关闭标志 + 回调内检查，语义等同 `weak_ptr::lock()`。
  - **对象计数**：每个需纳入 `getStatistic` 的类型嵌入与 `ObjectStatistic` 等价的计数器；**创建成功 +1，`Close` 完成 -1**（与 C++ 构造/析构计数对齐，不以 GC 回收为准）。

### 理由

- 流媒体注册、Hook、录像停止等依赖确定性的销毁时机；上游在析构和 `unregist` 中完成，Go 必须显式化。

### 对各卡的约束

- 实现 `MediaSource` 及派生流时，注销表项与 `kBroadcastMediaChanged` 等事件须在 `Close`/注销路径触发，不得仅依赖 goroutine 退出。
- `getStatistic` 列出的每一类型须有计数钩子，类名与 JSON 键与 `WebApi.cpp:565-587` 一致。
- 禁止 `runtime.SetFinalizer` 做注销流、关录像、发 Hook 等业务。
- 异步回调持强引用导致泄漏时，必须用 `weak` 或取消注册机制修复，行为对齐上游 `weak_ptr`。

---

## ADR-005 错误与异常边界

### 决定

- **`SockException`**：携带 `ErrCode` 与消息（`ZLToolKit/src/Network/Socket.h:69-114`），用于连接断开、读写失败、发送超时等；Go 为同名结构体并实现 `error`。
- **HTTP API**：`ApiRetException`（及子类 `AuthException`、`InvalidArgsException`、`SuccessException`，`ZLMediaKit/server/WebApi.h:61-97`）在 API 处理函数内 `throw`。
- **捕获边界**：`WebApi` 在 **所属 `HttpSession` 的 poller** 上下文中 `async` 执行 handler，并在**同一 lambda** 内 `catch (ApiRetException &ex)` → `responseApi` → 必要时 `shutdown(SockException(...))`（`WebApi.cpp:350-364`）。`SqlException`、`std::exception` 同级捕获。
- Go 对应：在 **同一包** 的 API 分发边界使用 `panic` 携带 `ApiRetException` 等价类型 + `recover` 转 JSON 响应；**不得**让此类 panic 逃逸到其他 goroutine 的无 recover 栈。普通业务错误在 poller 任务内用 `error` 返回，不用 panic。

### 理由

- 上游将「可预期 API 失败」与「网络异常」分型；Web API 集中在 poller 任务边界统一转 HTTP JSON。

### 对各卡的约束

- `server` 包 HTTP API 注册与分发须复现 `WebApi.cpp:350-364` 的捕获顺序与 `responseApi` 行为。
- `SockException` 的 `ErrCode` 枚举值与字符串消息在 conformance 可观测处与上游一致（如发送超时文案）。
- 不得在 worker goroutine 无 recover 地 panic `ApiRetException`。

---

## ADR-006 单例与全局状态

### 决定

- 允许包级单例的类型限于上游本为单例者，例如：
  - `mINI::Instance()`（`ZLToolKit/src/Util/mini.cpp:28-30`）
  - `Logger::Instance()`（`logger.cpp` 中 `INSTANCE_IMP`）
  - `NoticeCenter::Instance()`（`NoticeCenter.cpp`）
  - `EventPollerPool::Instance()`、`WorkThreadPool::Instance()`（`EventPoller.cpp:681`、`WorkThreadPool.cpp:18`）
  - `MediaSource` 全局表 `s_media_source_map`（`MediaSource.cpp` 静态成员）
  - `SSL_Initor::Instance()`（`SSLBox.cpp:37-38`）
- **`onceToken`**：构造时执行一段逻辑，析构时可选执行清理；广泛用于静态初始化阶段注册默认 `mINI` 键（如 `config.cpp` 中各 `onceToken` 块）、`GET_CONFIG` 的监听注册（`config.h:190-193`）、`initMillisecondThread` 等。语义是 **RAII 一次性注册**，不是 Go `init()` 的替代品名称等价。
- Go **`init()`**：仅做无副作用的默认配置键注册（对应上游 `onceToken` + `mINI::Instance()[key]=default`）；**禁止**在 `init()` 里起 goroutine、读配置文件、连网络。
- 业务请求上下文（当前流、Session、播放器状态）不得用包级变量传递；须通过参数、接收者字段或明确 session 对象传递。

### 理由

- 上游 `INSTANCE_IMP` 与 `mINI::Instance` 模式固定；`onceToken` 避免静态初始化顺序问题并集中注册配置。

### 对各卡的约束

- 新增全局单例前须在上游找到对应 `Instance()`；否则用结构体注入，并在评审中说明。
- 配置默认值注册方式对齐 `ZLMediaKit/src/Common/config.cpp` 的 `onceToken` + `mINI::Instance()[...]` 模式。
- `grep` 业务包时不应出现用 `var` 保存「当前正在处理的流」这类跨请求状态（测试替身除外，须 build tag 隔离）。

---

## ADR-007 配置读取与热加载

### 决定

- **`GET_CONFIG(type, arg, key)`**（`ZLMediaKit/src/Common/config.h:196-199`）：
  - 首次展开时从 `mINI::Instance()[key]` 填入 **静态存储** `arg##_storage_`，后续通过引用 `arg` 读取缓存。
  - 通过 `LISTEN_RELOAD_KEY` 在 **`kBroadcastReloadConfig`** 触发时用 `RELOAD_KEY` 从 `mINI` 重新取值；值变则打日志 `reload config:`（`176-184` 行）。
- **`GET_CONFIG_FUNC`**：对需转换的配置（字符串切片等），在 reload 时重新跑 lambda（`201-214` 行）。
- 热加载入口：`loadIniConfig` 成功合并 ini 后 `NOTICE_EMIT(..., kBroadcastReloadConfig)`（`ZLMediaKit/src/Common/config.cpp:49`）；`setServerConfig` 等 API 路径亦会 emit（`WebApi.cpp:929`）。
- Go 对应：提供与 `GET_CONFIG` 等价的生成代码或宏式 helper：**进程内缓存 + 订阅 reload 事件**，不是每次 API 请求读磁盘 ini。

### 理由

- 上游刻意用静态缓存降低 `mINI` 访问开销；热加载依赖广播统一刷新。

### 对各卡的约束

- 模块读配置须通过 `GET_CONFIG` 模式或显式 listen `kBroadcastReloadConfig`；不得在热路径反复 `parse config.ini`。
- 实现 `setServerConfig` / `reloadConfig` 后，依赖配置的模块须在 reload 后表现出与上游一致的可见变化（与上游一样对变更键打 Info 日志）。
- 新增配置键时，键名字符串、`config.ini` 默认值与注释须与 `conf/config.ini` 一致（`AGENTS.md` 第 4 节）。

---

## ADR-008 时间

### 决定

- **`getCurrentMillisecond(bool system_time = false)`** / **`getCurrentMicrosecond`**（`ZLToolKit/src/Util/util.h:348-358`）：
  - 默认 `system_time=false`：**单调流逝时间**（毫秒），由独立 **「stamp thread」** 每约 0.5ms 根据 `gettimeofday`/系统时钟增量累加，系统时间回拨时累加量不减少（`util.cpp:427-475`）。
  - `system_time=true`：**墙钟**毫秒（可回拨），用于需要真实时间的场景。
- **用途区分**：
  - RTP/RTCP 超时、定时器、`EventPoller` 延迟任务、`Ticker` 统计：默认单调时钟（如 `EventPoller.cpp:653`、`Kcp.cpp:35` 使用无参 `getCurrentMillisecond()`）。
  - 日志时间、`time(NULL)` 类存活秒数、HTTP `Date`：墙钟（`MediaSource` 构造 `_create_stamp = time(NULL)`，`MediaSource.cpp:85`）。
- Go 对应：抽象 `Clock` 接口注入；测试可替换。默认单调时钟行为须对齐 stamp thread 语义（非简单 `time.Now()` 直接当单调时钟）。

### 理由

- 上游注释明确区分「流逝时间戳，不可回退」与「系统时间戳，可回退」（`util.cpp:444-450`）。

### 对各卡的约束

- 超时与定时逻辑使用单调时钟源；日志与 HTTP 日期使用墙钟。
- 实现 `getCurrentMillisecond` 时须提供 `system_time` 布尔参数，行为与 `util.cpp:470-475` 一致。
- conformance 中允许忽略的时间字段须在测试中显式列出，不得全局放宽。

---

## ADR-009 测试分层

### 决定

- **模块级**：纯函数、解析器、数据结构——`tools/probes/` 编译 C++ 探针生成金样到 `testdata/golden/`，Go 测试字节级对比（`AGENTS.md` 第 5 节）。
- **黑盒**：HTTP API、Hook、协议、命令行——`conformance` 测试台，`ZLM_TARGET=oracle|go` 同源用例（`AGENTS.md` 第 5 节）。
- **并发**：涉及共享状态的包在 CI 本地须能用 `go test -race ./...` 跑过。
- **金样稳定性**：`ZLM_RECORD=1` 连录 3 次一致才入库。
- **未实现功能**：测试可标「Go 版待实现」，保证默认 `go test ./...` 绿色，由对应功能卡去掉标记。

### 理由

- 项目规则将测试先行列为最重要流程；oracle 镜像提供对外行为金标准。

### 对各卡的约束

- 每张功能卡先提交 `test:`（含金样），再 `feat:` 实现。
- 不得在未声明的差异项下放宽金样断言。
- 新解析器/序列化器无探针金样不得合并（除非卡片明确仅为薄封装且上游无独立行为）。

---

## ADR-010 Linux / Windows / macOS

### 决定

- 平台专属实现放在 `*_linux.go`、`*_windows.go`、`*_darwin.go`、`*_unix.go` 或 build tag；交付前 `CGO_ENABLED=0` 下 `GOOS=linux|windows|darwin` 均可 `go build ./...`（`AGENTS.md` 第 7 节）。
- **默认不引入 CGO**；仅当 ADR 或功能卡评审批准且三平台可构建时例外。

| 能力 | Linux | macOS | Windows | 上游依据 |
|------|-------|-------|---------|----------|
| **daemon `-d`** | `fork` 守护 + 子进程托管（`System.cpp:135-185`） | 同左（非 `_WIN32`） | **不支持**（`main.cpp:130-138` 无 daemon 选项） | `main.cpp:266-273` |
| **CPU affinity `--affinity`** | `pthread_setaffinity_np`（`util.cpp:626-638`） | 调用存在但无 Linux 专用分支，**实际不绑核**（函数末尾 `return false`） | 同 macOS | `TaskExecutor.cpp:247-248` |
| **`SO_REUSEPORT`** | 宏存在时 `setsockopt`（`sockutil.cpp:179-185`） | 随 OS 是否定义宏 | 无 `SO_REUSEPORT` 分支 | `sockutil.cpp:172-187` |
| **`sendfile` HTTP 发送** | `HttpFileBody::sendFile` 使用 `sendfile()`（`HttpBody.cpp:242-249`） | `#else` 返回 -1 | 返回 -1 | `HttpBody.cpp:242-252` |
| **HTTP 路径是否走 sendfile** | 主路径 **禁用**（`#if 0`，`HttpSession.cpp:892-900`），走 mmap/普通发送 | 同左 | 同左 | `HttpSession.cpp:892-900` |

- **信号 / 崩溃**：Unix 下 `System::systemSetup` 设置 core、`SIGINT/SIGTERM` 等（`System.cpp:214+`）；Windows 用 `SetUnhandledExceptionFilter` 写 minidump（`System.cpp:188-211`）。
- **`restartServer`**：Windows 写 `RestartServer.cmd` 等分支按 `WebApi` / `main` 上游实现，须单测覆盖（`AGENTS.md` 第 7 节）。

### 理由

- 三平台差异散落在上游 `#if defined` 中，Go 须集中对照，避免仅在 Linux 开发踩坑。

### 对各卡的约束

- 涉及上表每一行时，实现文件须落在对应 `GOOS` 源文件，不得用运行时 `if runtime.GOOS` 替代整文件分支（除非上游同样无编译期分支）。
- macOS/Windows 上 `--affinity` 为 true 时行为须为「不绑核、不报错」，与 `setThreadAffinity` 一致。
- HTTP 大文件发送默认**不**启用 sendfile 快路径，与 `HttpSession.cpp` `#if 0` 一致；Linux 仅保留 `HttpFileBody::sendFile` 能力供对齐测试。

---

## ADR-011 `getStatistic` 空闲金样

### 决定

- HTTP `getStatistic`（或 `/index/api/getStatistic`）返回 JSON 的 `data` 对象字段集合与 `WebApi.cpp:565-587` 一致，键名 PascalCase：
  `MediaSource`、`MultiMediaSourceMuxer`、`TcpServer`、`TcpSession`、`UdpServer`、`UdpSession`、`TcpClient`、`Socket`、`FrameImp`、`Frame`、`Buffer`、`BufferRaw`、`BufferLikeString`、`BufferList`、`RtpPacket`、`RtmpPacket`。
- **空闲对照金样**：`oracle-baseline/getStatistic.json`（官方镜像空闲探针，探针时仍有监听端口导致的 Socket/TcpServer/Buffer 等非零计数）。
- 对比条件须一致：**相同 `-t`（线程数）**、相同监听端口集、空闲无业务流。金样中示例（`-t` 与镜像默认一致时）包括：`Buffer:194`、`BufferRaw:193`、`BufferLikeString:1`、`Socket:55`、`TcpServer:42`、`TcpSession:1`、`UdpServer:19`、流相关为 `0` 等（见金样文件）。
- 若 Go 版因监听时机或池化策略导致**某字段**不可与金样逐值一致，须在 `docs/deviations.md` **按字段**登记，并在测试中仅对该字段放宽；不得整体跳过 `getStatistic` 对比。

### 理由

- 对象计数直接映射 `ObjectStatistic<T>::count()`，用于泄漏检测；官方 baseline 是权威空闲参考。

### 对各卡的约束

- 实现 `getStatistic` 时每个键须来自计数器，不得硬编码常数。
- conformance 或金样测试读取 `testdata/golden/` 或 `oracle-baseline/getStatistic.json`，环境中注明允许的偏差字段列表。
- 合并前若 Buffer/Socket 类计数与金样不同，须证明等价于上游计数语义或已登记 deviation。
---

## ADR-012 C++ 语法特性的固定对应写法（命名与基本类型）

### 决定

本 ADR 只补充 ADR-001 没写清楚的 C++ 语法形态；**每个名字片段仍遵守 ADR-001 的首字母规则**（导出则大写，包内私有则小写）。

#### 一、名字

1. **总则**：本节覆盖 ADR-001 未列出的情形；已与 ADR-001 冲突时以 ADR-001 的路径与类型名为准，本节只约束「多出来的」语法对应。
2. **命名空间里的自由函数**：写成**包级函数**，首字母大写导出。例：`toolkit::split` → `util.Split`。命名空间与 Go 包的对应以 `docs/source-map.md` 为准；**嵌套命名空间不体现在 Go 包结构里**。
3. **静态成员函数**：`类名_方法名`，两段各自按 ADR-001 处理首字母（导出时两段首字母均大写），中间一个下划线。例：`File::create_path` → `File_Create_path`；`Byte::Get8BytesLE` → `Byte_Get8BytesLE`；`strCoding::UrlEncodeComponent` → `StrCoding_UrlEncodeComponent`。上游 `private` / `protected` 的静态函数在 Go 里包内私有，两段首字母均小写。
4. **静态数据成员、类内常量**：同上，`类名_成员名`。例：`Value::maxInt` → `Value_MaxInt`。
5. **构造函数**：`New` + 类名，返回 `*类名`；拷贝构造、移动构造也算构造函数，各占用一个编号。同一类的多个构造函数按**一·7** 编号：`NewValue`、`NewValue_2`、`NewValue_3`……。**`= delete` 的构造函数不实现**，在类型注释里写明「上游禁止 xxx」。析构函数见 ADR-004，不在本节。
6. **类内嵌套类型与别名**：`外层名_内层名`；`typedef` / `using` 写成 `type 外层名_内层名 = …`（别名，不是新类型）。例：`MD5::size_type` → `MD5_size_type`；`Foo::Ptr`（`shared_ptr<Foo>`）→ `type Foo_Ptr = *Foo`。**命名空间级**的 `typedef` / `using`（如 jsoncpp 的 `Int`、`UInt`、`Int64`、`UInt64`、`ArrayIndex`、`String`）写成**包级别名**，例：`type Int = int32`；签名里写别名名或底层类型均可，**同一包内须统一**。枚举常量：**不加类型名前缀**；上游 `private` / `protected` → 包内私有（首字母小写，如 `blocksize`）；`public` → 导出（首字母大写）；同包内重名时才加 `枚举名_` 前缀并在注释里说明。
7. **重载一律分开，不合并**。同一重载集合（同名的成员函数、静态函数、自由函数、构造函数、运算符）按上游头文件里的**声明顺序**编号：第一个保留原名，之后依次 `_2`、`_3`……理由见「理由」一节。
   - 只统计**官方构建实际编译进去**的声明；被 `#ifdef` / `#if` 排除的不占编号（`value.h` 里 `JSONCPP_HAS_STRING_VIEW` 分支须对照官方 C++ 标准核实，见验算表说明）。
   - 已声明但**尚未实现**的重载**也占编号**，后续补实现时不得改号。
   - 调用点选哪个重载，以 C++ 在该处的重载决议为准（是否 `const`、实参类型）；拿不准用探针验证。
8. **运算符**：固定为 `Operator_` + 下表中的词；同一运算符的重载按**一·7** 编号。

   | 运算符 | 名字 | 运算符 | 名字 |
   |--------|------|--------|------|
   | `=` | `Operator_assign` | `==` `!=` | `Operator_eq`、`Operator_ne` |
   | `[]` | `Operator_index` | `<` `>` `<=` `>=` | `Operator_lt`、`Operator_gt`、`Operator_le`、`Operator_ge` |
   | `()` | `Operator_call` | `+` `-` `*` `/` `%` | `Operator_add`、`Operator_sub`、`Operator_mul`、`Operator_div`、`Operator_mod` |
   | `->` | `Operator_arrow` | `+=` `-=` `*=` `/=` `%=` | `Operator_add_assign`、`Operator_sub_assign`、`Operator_mul_assign`、`Operator_div_assign`、`Operator_mod_assign` |
   | 一元 `*` | `Operator_deref` | `<<` `>>`（含流插入） | `Operator_lshift`、`Operator_rshift` |
   | `++` `--`（前缀与后缀各占编号） | `Operator_inc`、`Operator_dec` | `&&` `\|\|` `!` | `Operator_and`、`Operator_or`、`Operator_not` |
   | `operator bool` | `Operator_bool` | `&` `\|` `^` `~` | `Operator_bitand`、`Operator_bitor`、`Operator_xor`、`Operator_compl` |
   | `operator 其他类型` | `Operator_` + 类型名（去掉命名空间与符号，如 `operator std::string` → `Operator_string`） | | |

   **友元**与**自由函数**形式的运算符（例：`friend std::ostream& operator<<(std::ostream&, MD5)`）写成**包级函数**，名字固定为 **`类名_Operator_词`**：「类名」取运算符所操作的那个**非流**类（两个操作数都是类时取左操作数），「词」仍用上表。例：`MD5_Operator_lshift(w io.Writer, md5 MD5)`、`Value_Operator_rshift(is io.Reader, root *Value)`。同一类的同名重载仍按**一·7**编号。上游全仓没有调用方的运算符可以不实现，但须在 `docs/deviations.md` 登记。
9. **宏**：函数式宏 → 同名函数；对象式宏 → 常量；条件编译宏 → ADR-010（build tag 或带后缀文件）。
10. **与 Go 关键字冲突**：非导出名加前缀 `_`（同 ADR-001 对个别数据成员的做法）。

#### 二、参数、返回值与默认实参

1. **默认实参**：Go 不支持；形参列表里**不**写默认值，**每个调用点显式传入**，函数注释写明上游默认值。例：`exePath(bool isExe = true)`（`util.h:229`）→ `ExePath(isExe bool)`，注释「默认 `isExe == true`」。
2. **参数传递**：
   - 按值 → 按值；`T&&` → 按值（所有权交出，调用方之后不得再使用原对象）。
   - `const T&`：`std::string`、标准容器、整数、浮点、布尔、枚举、`std::function` → **按值**；自定义类 → `*T`（不复制对象）。
   - 非 `const` 的 `T&`、`T*` → `*T`（含 `std::string&`、`vector<T>&` 等，保留调用方可见的修改）。例：`bool parse(const std::string&, Value &root, …)`（`reader.h:77`）里 `root` 用 `*Value`，失败时仍保留已解析片段，这是上游依赖的行为。
   - **指针 + 长度**成对出现 → 一个切片。例：`MD5::update(const char *buf, size_type length)` → `[]byte`；`parse(const char* beginDoc, const char* endDoc, …)` → 文档区间 `[]byte`。切片比上游短时由调用方截取。
   - **基址指针 + 下标**（如 `uint8_t *data, size_t i`）→ `data []byte, i uint64`，**两个形参都保留**，**不要**在形参里改成 `data[i:]`；切片与调用方共享底层数组，写入对调用方可见。
   - 以 `\0` 结尾的 `const char*` → `string`；`std::function<R(A…)>` → `func(A…) R`（空函数对象 → `nil`）；`shared_ptr<T>` / `unique_ptr<T>` → `*T`（生命周期见 ADR-004）。
3. **返回值**：返回引用的函数（如 `std::string& trim(std::string& s)`）返回**同一对象**的指针 `*string` / `*T`；`bool` 加输出参数的风格**不**改成多返回值；抛异常 → `panic`，边界见 ADR-005。

#### 三、基本类型（官方版 amd64、LP64）

| C++ | Go | 备注 |
|-----|----|------|
| `bool` | `bool` | |
| `char` | `byte`（当文本字节）或 `int8`（参与有符号算术） | 官方版 `char` 有符号；用 `int8` 时注释写明 |
| `unsigned char`、`uint8_t` | `uint8` | |
| `short`、`int16_t` / `unsigned short`、`uint16_t` | `int16` / `uint16` | |
| `int`、`int32_t` / `unsigned`、`uint32_t` | `int32` / `uint32` | **不用** Go 的 `int` 表示 C++ `int` |
| `long`、`long long`、`int64_t` / 对应无符号 | `int64` / `uint64` | |
| `size_t`、`uintptr_t` / `ssize_t`、`ptrdiff_t`、`time_t` | `uint64` / `int64` | 仅支持 64 位平台 |
| `float`、`double` | `float32`、`float64` | |
| `std::string` | `string` | 字节串，可含 `\0` 与非法 UTF-8；`size()` ↔ `len()` |
| `std::vector<T>` | `[]T` | |
| `FILE *` | `*os.File` | C 的 `fwrite` 先进缓冲、`fflush` / `fclose` 才落盘；`*os.File` 是直写。需要缓冲语义的功能卡按上游调用点决定是否套 `bufio.Writer`，并在函数注释里写明 |
| `std::istream` / `IStream`（如 `reader.h`） | `io.Reader` | 流状态位（`failbit` 等）本 ADR 不建模；用到的卡自己在评论里提案 |
| `std::ostream` | `io.Writer` | 同上 |
| 类模板（如 `List<T>`，`List.h:20-40`） | 泛型类型 `List[T any]` | |
| 函数模板 | 模板参数**仅**表示「任意可调用对象」时，写成具体 `func(…) …`（按上游实际调用形态写参数与返回值），**不用 Go 泛型**；其余可变参数模板（如 `_StrPrinter::operator<<`，`util.h:62`）用 `...any` 加类型分支，输出须与 C++ `ostream` 一致 | 具体写法由使用方功能卡在评论里说明 |
| 其余标准库容器（`map`、`set`、`unordered_*`、`list`、`deque`、`pair`、`tuple`、`optional` 等） | **本 ADR 不决定** | 由首个用到的卡评论提案，审查通过后新增 ADR（从 ADR-013 起）；顺序敏感容器须说明迭代顺序如何与官方版一致 |

**整数提升陷阱（必须遵守）**：C++ 里宽度小于 `int` 的整数做算术、移位、比较时会先提升为 `int`；Go 不会。例：`uint8_t a = 200, b = 100; a + b` 在 C++ 为 300，Go 里 `uint8` 相加为 44；`data[i] << 8`（`data` 为 `uint8_t*`）在 C++ 得到 16 位宽结果，Go 若按 `uint8` 移位则为 0。实现上游表达式时，凡小于 32 位的整数参与算术、移位、比较，须先转成 `int32`（或 `uint32`）计算，再按上游赋值目标类型截断。

#### 四、不在本 ADR 内

- 类继承、虚函数、多重继承、接口与嵌入 → 后续 **ADR-013**（计划在 ZLM-63 Socket/Session 开工前另开卡）。
- 标准库容器与智能指针循环引用 → 见上表最后一行与 ADR-004。
- 同一 Go 目录承接多个上游目录时的**文件名冲突**（例：`media-server/libflv` 与 `ZLMediaKit/src/Rtmp` 的 `flv-muxer`）→ M2 开工前另行决定。

### 理由

- 固定写法的目标，是让审查者从上游头文件里的**声明**直接推出 Go 名字，并能用 `rg` 在参考副本与 Go 代码之间**双向检索**（搜 C++ 方法名或搜 `File_Create_path` 都能命中）。
- **重载不合并**：上游同名重载的行为可以完全不同，合并会掩盖差异。例：`trim(std::string& s, …)` 原地修剪并返回同一字符串的引用（`util.h:236`）；`trim(std::string&& s, …)` 在右值上操作并**按值返回新串**（`util.h:237`）。`Value::operator[](const char* key)` 会在缺成员时**创建** null 成员（`value.h:502-503`）；`const` 版本不会（`value.h:505`）。因此每个重载单独成函数并按声明顺序编号。
- **固定宽度整数**：C++ 官方构建在 amd64 LP64 下，`int`/`long`/`size_t` 与 Go 内置 `int` 的宽度不一致；且整型提升与回绕语义必须能逐表达式对照上游，故禁止用 Go `int` 代替 C++ `int`。

### 验算表

**官方构建与 `JSONCPP_HAS_STRING_VIEW`**：`ZLMediaKit` 与 `ZLToolKit` 的 `CMakeLists.txt` 均设 `CMAKE_CXX_STANDARD 11`；`jsoncpp/include/json/value.h:42-44` 仅在 `__cplusplus >= 201703L` 时定义 `JSONCPP_HAS_STRING_VIEW`。故 MediaServer 官方构建走 `value.h:498-512` 的 `const char*` / `String` 分支，**不占编号**的 `string_view` 分支见 `value.h:490-497`（本表不列为主推条目）。

下表「规则」列用 **一·n**（名字）、**二·n**（参数/默认实参）、**三**（基本类型）指本节「决定」中的条目。

| 上游声明（摘要） | 文件:行号 | 规则 | Go 名字 | 参数与返回值（Go） |
|------------------|-----------|------|---------|-------------------|
| `static bool create_path(const std::string &file, unsigned int mod)` | `File.h:69` | 一·3、二·2 | `File_Create_path` | `(file string, mod uint32) bool` |
| `static FILE *create_file(const std::string &file, const std::string &mode)` | `File.h:73` | 一·3、二·2、三 | `File_Create_file` | `(file, mode string) *os.File` |
| `static bool is_dir(const std::string &path)` | `File.h:77` | 一·3 | `File_Is_dir` | `(path string) bool` |
| `static bool is_special_dir(const std::string &path)` | `File.h:81` | 一·3 | `File_Is_special_dir` | `(path string) bool` |
| `static int delete_file(..., bool del_empty_dir = false, bool backtrace = true)` | `File.h:85` | 一·3、二·1 | `File_Delete_file` | `(path string, del_empty_dir, backtrace bool) int32`；调用点传上游默认 `false`/`true` |
| `static bool fileExist(const std::string &path)` | `File.h:89` | 一·3 | `File_FileExist` | `(path string) bool` |
| `static std::string loadFile(const std::string &path)` | `File.h:101` | 一·3 | `File_LoadFile` | `(path string) string` |
| `static bool saveFile(const std::string &data, const std::string &path)` | `File.h:115` | 一·3 | `File_SaveFile` | `(data, path string) bool` |
| `static std::string parentDir(const std::string &path)` | `File.h:127` | 一·3 | `File_ParentDir` | `(path string) string` |
| `static std::string absolutePath(..., bool can_access_parent = false)` | `File.h:143` | 一·3、二·1 | `File_AbsolutePath` | `(path, current_path string, can_access_parent bool) string` |
| `static void scanDir(..., const std::function<bool(...)> &cb, bool enter_subdirectory = false, bool show_hidden_file = false)` | `File.h:159-160` | 一·3、二·1、二·2 | `File_ScanDir` | `(path string, cb func(string, bool) bool, enter_subdirectory, show_hidden_file bool)` |
| `static uint64_t fileSize(FILE *fp, bool remain_size = false)` | `File.h:172` | 一·3、一·7、二·1、三 | `File_FileSize` | `(fp *os.File, remain_size bool) uint64` |
| `static uint64_t fileSize(const std::string &path)` | `File.h:186` | 一·3、一·7 | `File_FileSize_2` | `(path string) uint64` |
| `static void deleteEmptyDir(const std::string &dir, bool backtrace = true)` | `File.h:198` | 一·3、二·1 | `File_DeleteEmptyDir` | `(dir string, backtrace bool)` |
| `std::string exePath(bool isExe = true)` | `util.h:229` | 一·2、二·1 | `ExePath` | `(isExe bool) string` |
| `std::string exeDir(bool isExe = true)` | `util.h:230` | 一·2、二·1 | `ExeDir` | `(isExe bool) string` |
| `std::string exeName(bool isExe = true)` | `util.h:231` | 一·2、二·1 | `ExeName` | `(isExe bool) string` |
| `std::vector<std::string> split(const std::string& s, const char *delim)` | `util.h:233` | 一·2 | `Split` | `(s string, delim string) []string` |
| `std::string& trim(std::string &s, const std::string &chars=" \r\n\t")` | `util.h:236` | 一·2、一·7、二·1、二·3 | `Trim` | `(s *string, chars string) *string` |
| `std::string trim(std::string &&s, const std::string &chars=" \r\n\t")` | `util.h:237` | 一·2、一·7、二·1 | `Trim_2` | `(s string, chars string) string` |
| `std::string &strToLower(std::string &str)` | `util.h:240` | 一·2、一·7、二·3 | `StrToLower` | `(str *string) *string` |
| `std::string strToLower(std::string &&str)` | `util.h:241` | 一·2、一·7 | `StrToLower_2` | `(str string) string` |
| `std::string &strToUpper(std::string &str)` | `util.h:244` | 一·2、一·7、二·3 | `StrToUpper` | `(str *string) *string` |
| `std::string strToUpper(std::string &&str)` | `util.h:245` | 一·2、一·7 | `StrToUpper_2` | `(str string) string` |
| `typedef unsigned int size_type` | `MD5.h:56` | 一·6、三 | `type MD5_size_type = uint32` | 别名 |
| `enum { blocksize = 64 }`（`private` 匿名枚举） | `MD5.h:70` | 一·6 | `blocksize` | 包内私有常量 |
| `MD5()` | `MD5.h:58` | 一·5 | `NewMD5` | `() *MD5` |
| `MD5(const std::string& text)` | `MD5.h:59` | 一·5、一·7 | `NewMD5_2` | `(text string) *MD5` |
| `void update(const unsigned char *buf, size_type length)` | `MD5.h:60` | 一·7、二·2 | `Update` | `(buf []byte)` |
| `void update(const char *buf, size_type length)` | `MD5.h:61` | 一·7、二·2 | `Update_2` | `(buf []byte)` |
| `MD5& finalize()` | `MD5.h:62` | 二·3 | `(*MD5).Finalize` | `() *MD5` |
| `friend std::ostream& operator<<(std::ostream&, MD5 md5)` | `MD5.h:65` | 一·8、一·2 | `MD5_Operator_lshift` | `(w io.Writer, md5 MD5) error`（包级；`md5` 按值） |
| `static void Set1Byte(uint8_t *data, size_t i, uint8_t value)` | `Byte.hpp:47` | 一·3、二·2 | `Byte_Set1Byte` | `(data []byte, i uint64, value uint8)` |
| `static void Set2Bytes(uint8_t *data, size_t i, uint16_t value)` | `Byte.hpp:48` | 一·3、二·2 | `Byte_Set2Bytes` | `(data []byte, i uint64, value uint16)` |
| `static void Set4Bytes(uint8_t *data, size_t i, uint32_t value)` | `Byte.hpp:50` | 一·3、二·2 | `Byte_Set4Bytes` | `(data []byte, i uint64, value uint32)` |
| `static void Set8Bytes(uint8_t *data, size_t i, uint64_t value)` | `Byte.hpp:51` | 一·3、二·2 | `Byte_Set8Bytes` | `(data []byte, i uint64, value uint64)` |
| `static uint32_t PadTo4Bytes(uint16_t size)` | `Byte.hpp:54` | 一·3、一·7 | `Byte_PadTo4Bytes` | `(size uint16) uint32` |
| `static uint32_t PadTo4Bytes(uint32_t size)` | `Byte.hpp:55` | 一·3、一·7 | `Byte_PadTo4Bytes_2` | `(size uint32) uint32` |
| `static uint8_t Get1Byte(const uint8_t *data, size_t i)` | `Byte.hpp:42` | 一·3、二·2 | `Byte_Get1Byte` | `(data []byte, i uint64) uint8` |
| `static std::string UrlEncodeComponent(const std::string &str)` | `strCoding.h:22` | 一·3 | `StrCoding_UrlEncodeComponent` | `(str string) string` |
| `static std::string UrlEncodePath(const std::string &str)` | `strCoding.h:21` | 一·3 | `StrCoding_UrlEncodePath` | `(str string) string` |
| `static std::string UrlDecodeComponent(const std::string &str)` | `strCoding.h:24` | 一·3 | `StrCoding_UrlDecodeComponent` | `(str string) string` |
| `static std::string UrlDecodePath(const std::string &str)` | `strCoding.h:23` | 一·3 | `StrCoding_UrlDecodePath` | `(str string) string` |
| `static std::string UrlEncodeUserOrPass(const std::string &str)` | `strCoding.h:25` | 一·3 | `StrCoding_UrlEncodeUserOrPass` | `(str string) string` |
| `static std::string UrlDecodeUserOrPass(const std::string &str)` | `strCoding.h:26` | 一·3 | `StrCoding_UrlDecodeUserOrPass` | `(str string) string` |
| `Value(ValueType type = nullValue)` | `value.h:324` | 一·5、二·1 | `NewValue` | `(typ ValueType) *Value`；默认 `nullValue` 由调用点显式传入 |
| `Value(Int value)` | `value.h:325` | 一·5、一·7、三 | `NewValue_2` | `(value int32) *Value` |
| `Value(UInt value)` | `value.h:326` | 一·5、一·7、三 | `NewValue_3` | `(value uint32) *Value` |
| `Value(Int64 value)` | `value.h:328` | 一·5、一·7、三 | `NewValue_4` | `(value int64) *Value`（官方构建定义 `JSON_HAS_INT64`，`config.h:125`） |
| `Value(UInt64 value)` | `value.h:329` | 一·5、一·7、三 | `NewValue_5` | `(value uint64) *Value` |
| `Value(double value)` | `value.h:331` | 一·5、一·7、三 | `NewValue_6` | `(value float64) *Value` |
| `Value(const char* value)` | `value.h:332` | 一·5、一·7、二·2 | `NewValue_7` | `(value string) *Value` |
| `Value(const char* begin, const char* end)` | `value.h:333` | 一·5、一·7、二·2 | `NewValue_8` | `(value []byte) *Value`（`const char*` 区间） |
| `Value(const StaticString& value)` | `value.h:351` | 一·5、一·7、二·2 | `NewValue_9` | 本包不实现，编号保留（`StaticString` 见 ADR-001；ZLM-68 已登记不实现） |
| `Value(const String& value)` | `value.h:352` | 一·5、一·7、二·2 | `NewValue_10` | `(value string) *Value` |
| `Value(bool value)` | `value.h:356` | 一·5、一·7 | `NewValue_11` | `(value bool) *Value` |
| `Value(std::nullptr_t ptr) = delete` | `value.h:357` | 一·5 | （不实现） | 类型注释：上游禁止 `nullptr` 构造 |
| `Value(const Value& other)` | `value.h:358` | 一·5、一·7、二·2 | `NewValue_12` | `(other *Value) *Value` |
| `Value(Value&& other) noexcept` | `value.h:359` | 一·5、一·7、二·2 | `NewValue_13` | `(other Value) *Value`（按值接右值） |
| `Value& operator=(const Value& other)` | `value.h:364` | 一·8、二·3 | `Operator_assign` | `(other *Value) *Value` |
| `Value& operator=(Value&& other) noexcept` | `value.h:365` | 一·8、一·7、二·2 | `Operator_assign_2` | `(other Value) *Value` |
| `Value& operator[](ArrayIndex index)` | `value.h:463` | 一·8、一·7、二·3 | `Operator_index` | `(index uint32) *Value` |
| `Value& operator[](int index)` | `value.h:464` | 一·8、一·7 | `Operator_index_2` | `(index int32) *Value` |
| `const Value& operator[](ArrayIndex index) const` | `value.h:471` | 一·8、一·7 | `Operator_index_3` | `(index uint32) *Value` |
| `const Value& operator[](int index) const` | `value.h:472` | 一·8、一·7 | `Operator_index_4` | `(index int32) *Value` |
| `Value& operator[](const char* key)` | `value.h:502` | 一·8、一·7、二·2 | `Operator_index_5` | `(key string) *Value`（官方 C++11 分支） |
| `const Value& operator[](const char* key) const` | `value.h:505` | 一·8、一·7 | `Operator_index_6` | `(key string) *Value` |
| `Value& operator[](const String& key)` | `value.h:508` | 一·8、一·7 | `Operator_index_7` | `(key string) *Value` |
| `const Value& operator[](const String& key) const` | `value.h:512` | 一·8、一·7 | `Operator_index_8` | `(key string) *Value` |
| `explicit operator bool() const` | `value.h:443` | 一·8 | `Operator_bool` | `() bool` |
| `static constexpr Int minInt` | `value.h:240` | 一·4、三 | `Value_MinInt` | 常量 `int32` |
| `static constexpr Int maxInt` | `value.h:242` | 一·4 | `Value_MaxInt` | 常量 `int32` |
| `static constexpr UInt maxUInt` | `value.h:244` | 一·4、三 | `Value_MaxUInt` | 常量 `uint32` |
| `static constexpr Int64 maxInt64` | `value.h:250` | 一·4、三 | `Value_MaxInt64` | 常量 `int64` |
| `bool Reader::parse(const std::string& document, Value& root, bool collectComments = true)` | `reader.h:77-78` | 一·7、二·1、二·2 | `Parse` | `(*Reader).Parse(document string, root *Value, collectComments bool) bool` |
| `bool Reader::parse(const char* beginDoc, const char* endDoc, Value& root, bool collectComments = true)` | `reader.h:96-97` | 一·7、二·2 | `Parse_2` | `(*Reader).Parse_2(doc []byte, root *Value, collectComments bool) bool` |
| `bool Reader::parse(IStream& is, Value& root, bool collectComments = true)` | `reader.h:101` | 一·7、二·1、三 | `Parse_3` | `(*Reader).Parse_3(is io.Reader, root *Value, collectComments bool) bool` |
| `template<typename FUNC> onceToken(const FUNC &onConstructed, task onDestructed = nullptr)` | `onceToken.h:23-24` | 一·5、二·1、三 | `NewOnceToken` | `(onConstructed func(), onDestructed func()) *OnceToken`；`onDestructed` 默认 `nil` |
| `onceToken(std::nullptr_t, task onDestructed = nullptr)` | `onceToken.h:29` | 一·5、一·7、二·1 | `NewOnceToken_2` | `(onDestructed func()) *OnceToken` |
| `onceToken() = delete` | `onceToken.h:40` | 一·5 | （不实现） | 类型注释：上游禁止默认构造 |
| `onceToken(const onceToken &) = delete` 等 | `onceToken.h:41-44` | 一·5 | （不实现） | 类型注释：上游禁止拷贝/移动 |
| `Ticker(uint64_t min_ms = 0, LogContextCapture ctx = …, bool print_log = false)` | `TimeTicker.h:33-35` | 一·5、二·1 | `NewTicker` | `(min_ms uint64, ctx LogContextCapture, print_log bool) *Ticker` |
| `SmoothTicker(uint64_t reset_ms = 10000)` | `TimeTicker.h:99` | 一·5、二·1 | `NewSmoothTicker` | `(reset_ms uint64) *SmoothTicker` |

### 对各卡的约束

- **审查怎么核对**：从上游头文件复制声明，按本节规则逐段推出 Go 名与形参；用 `rg 'File::create_path'`（参考副本）与 `rg 'File_Create_path'`（Go 树）应能互相对应。
- **函数注释**：每个导出的对应函数须在注释中写明**完整上游签名**与**头文件路径:行号**（与验算表同类信息）。
- **重载编号表**：放在该 Go 包目录下的 `doc.go` 中，以注释块列出「上游签名 → Go 名」，顺序与上游头文件声明一致；新增重载时先改 `doc.go` 再实现，**不得**改动已有编号。
- 实现 jsoncpp、util、strCoding 等功能卡（如 ZLM-68、ZLM-69）时，本节与 ADR-001、ADR-004、ADR-005 同时适用；基本类型与整数提升陷阱须在模块测试中与金样一并验证。

---

## ADR-013 类继承、虚函数与接口

### 决定

本 ADR 落实 ADR-012「四、不在本 ADR 内」的第一项。编号规则、命名规则沿用 ADR-001、ADR-012，不重复。

#### 一、总则

1. **术语**：「多态类」指自己声明了虚函数（含虚析构函数），或继承了多态类的类。「根多态类」指没有多态基类的多态类（例：`SockInfo`、`SockSender`，`ZLToolKit/src/Network/Socket.h:286、871`）。
2. **整体模型**：Go 结构体嵌入负责「数据和非虚函数的复用」；虚函数靠「接口 + vptr 字段」分派。C++ 的构造顺序、析构顺序、构造和析构期间虚函数的行为，都用显式的 `Init`、`Close` 和 vptr 重置复现（二、三）。
3. **取代 ADR-012 二·2 的一部分**：ADR-012 二·2 规定 `shared_ptr<T>`、`T*`、`T&` 写成 `*T`。本 ADR 起，**多态类**的指针、引用、智能指针一律写成接口 `I类名`（三·1）；非多态类仍写 `*T`。理由见「理由」。

#### 二、类继承与嵌入

1. **公有继承写成嵌入**：基类写成派生结构体里的匿名嵌入字段，放在所有其他字段之前；基类的公有方法和字段因此被提升，`d.Foo()` 找到基类的 `Foo`。派生类写同名方法就遮蔽基类的方法，这与 C++ 的名字隐藏一致。
2. **多重继承与构造顺序**：嵌入顺序 = 上游基类列表顺序。每个类提供「原位构造」`Init类名`、`Init类名_2`……（编号与 ADR-012 一·5 的 `New类名`、`New类名_2` 一一对应），对已经分配好的对象就地初始化；`New类名` 只是 `x := &类名{}; x.Init类名(…); return x`。抽象类只提供 `Init`，不提供 `New`。`Init` 的步骤固定：
   - 按基类声明顺序，依次调用各基类的 `Init`；
   - 非抽象类此时执行三·7 的 vptr 设置；
   - 按**成员声明顺序**初始化成员（C++ 保证按声明顺序，与初始化列表里的写法顺序无关）；
   - 执行构造函数体。
3. **析构顺序**：析构用 `Close`（ADR-004，幂等）。`Close` 的步骤固定：先执行三·7 的 vptr 设置，再执行析构函数体，再按**成员声明的逆序**清理成员，最后按基类声明的**逆序**调用各基类的 `Close`。虚析构函数不另起名字：`Close()` 列在每个多态类的接口里，经接口调用 `Close()` 就等于 C++ 对基类指针 `delete`。
4. **私有、保护继承不嵌入**：写成非导出的具名字段，字段名是类名首字母改小写（`private PacketCache<RtpPacket>` → `packetCache PacketCache[RtpPacket]`），调用写 `x.packetCache.方法()`。嵌入会把基类方法公开提升，等于公有继承，所以不用。
5. **访问权限与导出**：`public` 导出；`private` 包内私有；`protected` 在 Go 里没有对应物，派生类在另一个 Go 包里用到就导出，否则包内私有（审查时用 `rg` 在派生类所在的包里核对）。**所有虚函数一律导出**，不论上游写成 `public`、`protected` 还是 `private`：接口的方法要让别的包里的派生类实现，必须导出。
6. **没有虚继承**：参考副本里 `rg 'virtual public|public virtual'` 在 `ZLToolKit/src`、`ZLMediaKit/src`、`ZLMediaKit/server`、`ZLMediaKit/webrtc` 下没有命中，所以不会出现菱形继承，本 ADR 不规定它的写法；以后出现再新增 ADR。
7. **工具基类**：
   - `noncopyable`（`util.h:79`）写成导出类型 `util.Noncopyable`：零大小，带空的 `Lock()`、`Unlock()` 方法，让 `go vet` 的 copylocks 检查拦住复制，效果等于 C++ 删除拷贝构造和赋值。继承它的类在结构体里写**空白字段** `_ util.Noncopyable`（不嵌入，免得 `Lock`、`Unlock` 被提升成公有方法）。保护的构造和析构函数不用实现。
   - `std::enable_shared_from_this<X>`：给 `X` 加两个方法 `Shared_from_this()` 和 `Weak_from_this()`。`X` 是多态类时，前者返回 `IX`（实现是 `x.Vptr_X()`，即最派生对象），后者返回 `weak.Pointer[X]`（用 `weak.Make(x)`，`x` 是 `*X`）；`X` 不是多态类时，前者返回 `*X`。Go 的垃圾回收下 `*X` 已经是共享所有权（ADR-004）。`weak_ptr<X>::lock()` 写成 `w.Value()`，结果为 `nil` 表示对象已释放，需要最派生对象时再接 `.Vptr_X()`。在 `Init` 期间调用 `shared_from_this()` 上游会抛 `std::bad_weak_ptr`，上游没有这种调用，Go 不做检查。
8. **继承模板参数的类模板**（例：`SessionWithSSL<SessionType>`、`TcpClientWithSSL<T>`、`PusherImp<Parent, Delegate>`、`PlayerImp<Parent, …>`、`FrameInternalBase<Parent>`、`SessionTypeImp<SessionType>`）：Go 的泛型不能嵌入类型参数，所以**每个上游实际用到的实例写一个具体类型**。名字：上游有 `using` 别名就用别名（`RtmpPusherImp`）；没有别名就用 `模板名_实参名`（实参去掉命名空间，多个实参用下划线连接，如 `SessionWithSSL_RtspSession`）。模板体里的共用逻辑放成包级泛型函数（类型约束写成最小接口），各实例的覆盖方法各写一行转调。转发构造函数（`template<typename ...Args> X(Args&&...)`）按调用点实际出现的 `Parent` 构造函数，每种各写一个 `New实例名[_n]`。

#### 三、虚函数与接口

1. **接口**：每个多态类一个接口，名字 `I` + 类名（`ISockInfo`、`ISession`）。接口的方法集 = 各多态基类的接口（嵌入）+ 本类声明的全部虚函数（含 `private`、`protected`，一律导出）+ 本类和基类的**公有非虚函数** + `Close()` + 上转型访问器 `As类名() *类名`。
   - 为什么含非虚函数：基类指针上调用非虚函数（`session->getPoller()`）在 Go 里就是接口调用。
   - 为什么要 `As类名()`：接口取不到字段；公有数据成员、必须按静态类型取基类子对象的地方，写 `p.AsSockInfo().字段`。它是 `func (x *类名) As类名() *类名 { return x }`，嵌入后被提升。
   - 派生类若用同名非虚函数**隐藏**基类的非虚函数（C++ 按静态类型选择），通过接口调用时会落到派生类的方法上。上游遇到这种写法时，在验算表里单列，派生类改用不同的名字并写注释。
2. **vptr**：每个多态类的结构体里有一个非导出字段 `vptr_类名 I类名`，并提供导出方法 `Vptr_类名() I类名` 和 `SetVptr_类名(I类名)`（非导出字段别的包访问不到）。`vptr_类名` 的值是「当前构造或析构阶段的动态类型」，所有虚函数调用都经它分派。
3. **纯虚函数与抽象类**：纯虚函数只写在接口里，类型上不写方法；有纯虚函数的类是抽象类，`*类名` 不满足它自己的接口，所以抽象类的 vptr 在构造阶段保持 `nil`，在构造或析构里误调纯虚函数会因 `nil` 接口 panic（C++ 是 `pure virtual method called` 直接终止，同样不可恢复）。抽象类的构造或析构里若出现虚函数调用，上游本身就容易出错；遇到时由该卡在评论里单独提案。
4. **带默认实现的虚函数**：在类型上写同名方法作为默认实现，同时列入接口。派生类用同名方法覆盖。
5. **覆盖（`override`）**：派生类写同名方法，Go 名**沿用被覆盖的基类虚函数的 Go 名**（不重新编号，见四）。类型旁边写一行 `var _ I基类 = (*派生类)(nil)`：它等价于 `override` 关键字，让编译器核对方法集是否完整、签名是否一致。
6. **虚函数调用**：
   - 上游在类内部写 `foo()` 或 `this->foo()`，`foo` 是虚函数 → `x.Vptr_X().Foo()`（`X` 是声明 `foo` 的那个类，即使本类覆盖了它也这样写，因为更晚的派生类可能再覆盖）；
   - 上游通过指针、引用或智能指针调用 → 变量本来就是接口，直接 `p.Foo()`；
   - **限定名调用** `Base::foo()` 不分派 → 沿嵌入字段点到基类的方法：`x.Base.Foo()`；
   - 调用非虚函数 → 直接 `x.Foo()`，它找到的就是静态类型对应的那一个。
7. **构造和析构期间的虚函数**：C++ 在基类构造期间对象的动态类型是基类，派生类的覆盖函数不会被调用；析构期间同理。Go 用 vptr 复现：`Init类名` 在所有基类的 `Init` 返回之后，对**自己和所有多态祖先类**各调用一次 `SetVptr_类（接收者）`，`Close` 的第一步做同样的事。因此 `RtmpPusher::~RtmpPusher() { teardown(); }`（`RtmpPusher.cpp:28`）调到的是 `RtmpPusher::teardown`，不会调到更晚的派生类的版本；最派生类的 `Init` 返回时，所有 vptr 已经指向最派生对象，`New` 不用额外步骤。
8. **类型转换**：向上转型（`static_cast<Base*>(d)`、隐式转换）→ 赋给接口变量 `var b IBase = d`，或取嵌入字段 `&d.Base`；`dynamic_cast<D*>(b)`、`dynamic_pointer_cast<D>(b)` → 类型断言 `d, ok := b.(*D)`；`static_pointer_cast<D>(b)` → `b.(*D)`（失败时 panic）；多重继承里跨基类的转换（`dynamic_cast<Other*>(base)`）→ 断言到 `IOther`。
9. **RTTI 类型名**：`typeid(静态类型).name()`（经 `demangle`）→ 调用点写上游类名的字符串常量，如 `"mediakit::RtmpSession"`；`typeid(*this).name()`（动态类型，`MediaSource.h:83`）→ 在接口里加方法 `Typeid_name() string`，每个具体类返回自己的上游全限定名，用 `x.Vptr_X().Typeid_name()` 调用。只有上游真的对该类调用了 `typeid` 才加。

#### 四、重载与继承

ADR-012 一·7 的编号规则对「同一个类里」的同名函数不变，这里补继承链：**同名函数的编号沿继承链连续**，从最老的基类开始，各类内部按声明顺序依次往下编。覆盖基类虚函数的函数沿用基类的 Go 名，不占新编号；派生类新增的同名重载接着基类已用的最大编号往下编。`using Base::f;`（把基类的同名重载带进派生类）不用写：Go 按完整名字提升方法，`Send_2` 与 `Send` 是两个名字，不会互相遮蔽。

多重继承里两个**不相关**的基类有同名函数：派生类上这个名字有歧义，Go 编译器在用到它时报错（C++ 也要求写限定名），调用写 `d.某基类.方法()`；而且派生类的方法集会缺这个方法，不满足接口，所以派生类必须自己写一个同名方法（C++ 里它也必须覆盖或限定调用）。

#### 五、与既有 ADR 的关系

- ADR-012 二·2：多态类部分被本 ADR 三·1 取代，其余不变。ADR-012 一·7：本 ADR 四只补继承链。ADR-012 四的第一项到此落实。
- ADR-004：`Close`、`weak.Pointer` 沿用；本 ADR 只补 `Close` 里各步骤的顺序和 vptr 重置。
- ADR-005：异常类的继承写法见 ADR-015 二。
- 以上之外没有冲突。

### 理由

- 嵌入给了「复用数据和非虚方法」；但 Go 的嵌入没有虚函数分派：基类方法里调 `x.Foo()` 永远落在基类自己的 `Foo` 上，覆盖不了。上游 433 处 `virtual`（`rg -c 'virtual '` 在 `ZLToolKit/src`、`ZLMediaKit/src`、`ZLMediaKit/server`、`ZLMediaKit/webrtc` 下合计）里很多是「基类的模板方法调用子类的钩子」（`SocketHelper` 的 `onRecv`、`onError`、`onManager` 等），必须有 vptr 才能一比一。
- 用 vptr 字段而不是「基类里存一个 `self` 指针」：vptr 的值随构造和析构的阶段变化，才能复现上游「构造期间调用的是当前类的版本」这种行为（`RtmpPusher.cpp:28` 就依赖它）；`self` 指针一次设定就不变，复现不了。
- 多态类的引用写成接口，是因为基类方法里要把「自己」交给别人（`shared_from_this()`），别人拿到的必须能分派到最派生对象；写成 `*Base` 就只剩基类视角。
- 所有虚函数一律导出：不导出的接口方法只有同一个包里的类型能实现，而 `Session`（`toolkit/network`）的派生类 `RtspSession` 在 `src/rtsp` 里。
- 继承模板参数的类模板按实例展开：Go 语言本身不允许嵌入类型参数，用「装饰器 + 手写转调全部接口方法」的写法每个模板都要手写几十行转调，不如实例展开直观，实例数量也是有限、可数的（`rg` 可穷举）。

### 验算表

下表「规则」列用 **二·n**、**三·n**、**四** 指本节「决定」里的对应条目。每一行的文件和行号都能用 `rg` 在参考副本里查到。

| 上游声明（摘要） | 文件:行号 | 规则 | Go 写法 |
|------------------|-----------|------|---------|
| `class noncopyable`（保护构造与析构，四个 `= delete`） | `ZLToolKit/src/Util/util.h:79` | 二·7 | 空白字段 `_ util.Noncopyable`，不嵌入 |
| `class BufferList : public noncopyable` | `ZLToolKit/src/Network/BufferSock.h:53` | 二·7 | `type BufferList struct { _ util.Noncopyable; … }` |
| `class SockInfo`：虚析构（289）、纯虚 `get_local_ip`（293）、带默认实现的 `getIdentifier`（305） | `ZLToolKit/src/Network/Socket.h:286`；`ZLToolKit/src/Network/Socket.h:293`；`ZLToolKit/src/Network/Socket.h:305` | 三·1～4 | 根多态类：`SockInfo` 结构体带 `vptr_SockInfo`；`ISockInfo` 列出 `Get_local_ip()`、`GetIdentifier()`、`Close()`、`AsSockInfo()` 等；`GetIdentifier` 的默认实现写在 `*SockInfo` 上，纯虚的不写，所以 `*SockInfo` 不满足 `ISockInfo` |
| `class Socket : public std::enable_shared_from_this<Socket>, public noncopyable, public SockInfo` | `ZLToolKit/src/Network/Socket.h:316` | 二·1、二·7 | `type Socket struct { _ util.Noncopyable; SockInfo; … }`；`Shared_from_this() ISocket`（`Socket` 是多态类） |
| `class SocketHelper : public SockSender, public SockInfo, public TaskExecutorInterface, public std::enable_shared_from_this<SocketHelper>` | `ZLToolKit/src/Network/Socket.h:905` | 二·1、二·2、二·3 | 依次嵌入 `SockSender`、`SockInfo`、`TaskExecutorInterface`；`InitSocketHelper` 按这个顺序调用三个基类的 `Init`，`Close` 按相反顺序 |
| `class Session : public SocketHelper`；`Session(const Socket::Ptr &sock);`（32）；`~Session() override = default;`（33） | `ZLToolKit/src/Network/Session.h:28`；`ZLToolKit/src/Network/Session.h:32`；`ZLToolKit/src/Network/Session.h:33` | 二·1、二·2、二·3 | `func NewSession(sock *Socket) *Session { s := &Session{}; s.InitSession(sock); return s }`；`Init` 先 `s.SocketHelper.InitSocketHelper(sock)`，再 `SetVptr_…(s)`；`Close` 先重置 vptr，再 `s.SocketHelper.Close()` |
| `virtual void attachServer(const Server &server) {}`（带默认实现的虚函数） | `ZLToolKit/src/Network/Session.h:43` | 三·4、三·6 | `func (s *Session) AttachServer(server *Server) {}` 是默认实现，同时列在 `ISession` 里；`Session` 内部调用写 `s.Vptr_Session().AttachServer(server)` |
| `std::string getIdentifier() const override;`（覆盖 `SockInfo::getIdentifier`） | `ZLToolKit/src/Network/Session.h:53` | 三·5 | 方法名沿用被覆盖者：`func (s *Session) GetIdentifier() string`；旁边写 `var _ ISockInfo = (*Session)(nil)` |
| `SockSender` 的 `send` 三个重载（875、899、900），`SocketHelper` 里的 `using SockSender::send;`（1022）和 `send(Buffer::Ptr) override`（1030） | `ZLToolKit/src/Network/Socket.h:875`；`ZLToolKit/src/Network/Socket.h:899`；`ZLToolKit/src/Network/Socket.h:900`；`ZLToolKit/src/Network/Socket.h:1022`；`ZLToolKit/src/Network/Socket.h:1030` | 四、三·5 | `Send`（纯虚）、`Send_2`、`Send_3`；`SocketHelper.Send` 沿用 `Send`；`using` 不用写：Go 按完整名字提升，`Send_2`、`Send_3` 不会被遮蔽 |
| `class TcpClient : public SocketHelper`；`TcpClient::shutdown` 里的 `SocketHelper::shutdown(ex);`（限定名调用） | `ZLToolKit/src/Network/TcpClient.h:22`；`ZLToolKit/src/Network/TcpClient.cpp:32`；`ZLToolKit/src/Network/TcpClient.cpp:34` | 三·6 | `c.SocketHelper.Shutdown(ex)`：沿嵌入字段点到基类的方法，不经 vptr |
| `RtmpPusher::~RtmpPusher() { teardown(); … }`（析构里调虚函数）；`PusherBase::teardown`（52）；`RtmpPusher::teardown() override`（RtmpPusher.h:28） | `ZLMediaKit/src/Rtmp/RtmpPusher.cpp:28`；`ZLMediaKit/src/Rtmp/RtmpPusher.cpp:29`；`ZLMediaKit/src/Pusher/PusherBase.h:52`；`ZLMediaKit/src/Rtmp/RtmpPusher.h:28` | 三·6、三·7 | `RtmpPusher.Close` 第一步 `p.SetVptr_PusherBase(p)`，之后 `p.Vptr_PusherBase().Teardown()` 落在 `RtmpPusher.Teardown`，不会落到更晚的派生类上 |
| `class RtmpPusher : public RtmpProtocol, public toolkit::TcpClient, public PusherBase` | `ZLMediaKit/src/Rtmp/RtmpPusher.h:21` | 二·1、二·2、二·3 | 结构体依次嵌入 `RtmpProtocol`、`TcpClient`、`PusherBase`；`InitRtmpPusher` 按此顺序初始化，`Close` 按 `PusherBase`、`TcpClient`、`RtmpProtocol` 的顺序 |
| `template<typename Parent, typename Delegate> class PusherImp : public Parent`；`teardown() override { … Parent::teardown(); }`（104-105）；`using RtmpPusherImp = PusherImp<RtmpPusher, PusherBase>;` | `ZLMediaKit/src/Pusher/PusherBase.h:79`；`ZLMediaKit/src/Pusher/PusherBase.h:104`；`ZLMediaKit/src/Rtmp/RtmpPusher.h:81` | 二·8、三·6 | 具体类型 `RtmpPusherImp struct { RtmpPusher; delegate *PusherBase }`；`Parent::teardown()` 写成 `p.RtmpPusher.Teardown()`；模板体里的共用逻辑放包级泛型函数 |
| `class RtspMediaSource : public MediaSource, public toolkit::RingDelegate<RtpPacket::Ptr>, private PacketCache<RtpPacket>`（私有继承） | `ZLMediaKit/src/Rtsp/RtspMediaSource.h:38` | 二·4 | `packetCache PacketCache[RtpPacket]`（非导出具名字段，不嵌入），调用写 `r.packetCache.Flush()` |
| `template <typename SessionType> class SessionWithSSL : public SessionType`；`TcpClientWithSSL`（140）及其转发构造函数（145） | `ZLToolKit/src/Network/Session.h:64`；`ZLToolKit/src/Network/TcpClient.h:140`；`ZLToolKit/src/Network/TcpClient.h:145` | 二·8 | `SessionWithSSL<RtspSession>` → 具体类型 `SessionWithSSL_RtspSession`；转发构造函数按调用点实际用到的 `RtspSession` 构造函数各写一个 `NewSessionWithSSL_RtspSession[_n]` |
| `class MediaSourceEvent` 里的 `class NotImplemented : public std::runtime_error`（51）和 `virtual int totalReaderCount(…) { throw NotImplemented(demangle(typeid(*this).name()) + …); }`（83） | `ZLMediaKit/src/Common/MediaSource.h:51`；`ZLMediaKit/src/Common/MediaSource.h:83` | 三·9、ADR-015 二·2 | `MediaSourceEvent_NotImplemented struct { util.Std_runtime_error }`；`typeid(*this).name()` → `m.Vptr_MediaSourceEvent().Typeid_name()`，各具体类返回自己的上游全限定名 |
| `class Server : public std::enable_shared_from_this<Server>, public mINI`（基类里有继承 `std::map` 的 `mINI`） | `ZLToolKit/src/Network/Server.h:80` | 二·1、二·7 | 嵌入 `mINI`；`Server` 有虚析构（`Server.h:85`），是多态类：`Shared_from_this() IServer`；`protected` 的 `_poller` 在派生类（`TcpServer`、`UdpServer`，同在 `toolkit/network` 包）里用到，包内私有即可 |
| `class RtmpSession : public toolkit::Session, public RtmpProtocol, public MediaSourceEvent`（三个多态基类） | `ZLMediaKit/src/Rtmp/RtmpSession.h:25` | 二·2、三·2 | `RtmpSession` 里同时有 `vptr_Session`、`vptr_MediaSourceEvent` 等多个 vptr，`InitRtmpSession` 一次性全部指向自己；两个基类若有同名方法，`RtmpSession` 必须自己写一个同名方法才能满足接口 |

### 对各卡的约束

- 实现任何有继承关系的类之前，先在卡片评论里列出：基类列表、每个基类是否多态、本类新引入和覆盖的虚函数、是否有私有或保护继承，审查者按本 ADR 逐项核对。
- 每个多态类必须有 `var _ I类名 = (*类名)(nil)`，以及对每个多态基类的 `var _ I基类 = (*类名)(nil)`。
- `Init`、`Close` 的步骤顺序要在测试里覆盖：至少有一个用例在构造期间和析构期间调用虚函数，断言落到的是当前类的版本（可用 `tools/probes` 在官方版上录金样）。
- 继承 `noncopyable` 的类，`go vet` 的 copylocks 检查必须保持通过。
- 实例展开的模板类（二·8）要在 `doc.go` 里列出「模板 → 实例 → Go 类型名」。
- 不得在包级变量里保存「当前对象的 vptr」之类的状态（ADR-006）。

---

## ADR-014 标准容器的固定对应写法

### 决定

#### 一、容器的 Go 类型

上游用量（`rg -c` 命中行数，`ZLMediaKit` 含 `src`、`server`、`webrtc`、`ext-codec`，含永久不做的 `Onvif`；`ZLToolKit` 为 `src`）：

| 容器 | ZLMediaKit | ZLToolKit | 容器 | ZLMediaKit | ZLToolKit |
|------|-----------|-----------|------|-----------|-----------|
| `std::unordered_map` | 60 | 12 | `std::set` | 13 | 1 |
| `std::map` | 58 | 10 | `std::unordered_set` | 5 | 1 |
| `std::list` | 20 | 11 | `std::multimap` | 6 | 1 |
| `std::deque` | 9 | 3 | `std::pair` | 25 | 22 |
| `std::tuple` | 5 | 1 | `std::optional` | 0 | 0 |

1. **命名、位置、编号**：`std::X` 写成 `toolkit/util` 包里的 `Std_X`（见 ADR-015 二·1），文件名 `std_x.go`。成员函数名按 ADR-001 只改首字母大小写（`emplace` → `Emplace`，`operator[]` → `Operator_index`）。重载编号按 **C++11 标准文本里该类概要的声明顺序**（官方构建是 C++11，`CMAKE_CXX_STANDARD 11`）；只实现上游调用点用到的成员，没实现的也占号（同 ADR-012 一·7）。`std::vector<T>` 仍是 `[]T`（ADR-012 三）。
2. **有序容器、序列容器**：
   - `std::map`、`std::set`、`std::multimap`、`std::multiset` → `Std_map[K, V]`、`Std_set[K]`、`Std_multimap[K, V]`、`Std_multiset[K]`。构造函数接收「比较函数」`less func(a, b K) bool`，对应模板参数里的比较器（`StrCaseCompare`、`less_nocase` 等）；上游不写比较器时用 `std::less<K>`：整数、浮点按数值，`std::string` 按**无符号字节**逐字节比较（与 Go 的字符串 `<` 一致）。比较函数必须和上游的比较器行为逐字一致：`StrCaseCompare` 用 C 库 `strcasecmp`（`Parser.h:32`），遇到 `\0` 就停，只折叠 ASCII 大小写，由 `toolkit/util` 里一个与它同行为的函数提供。
   - 遍历顺序 = 比较函数给出的顺序；`multimap`、`multiset` 里键相等的元素保持插入先后。
   - 实现要求：平衡树或同等复杂度的结构，增删查 O(log n)；不能用「排序切片」（插入 O(n)，容器可能超过 1000 个元素时不可接受）。
   - `std::list<T>` → `Std_list[T]`（双向链表，增删不使其他元素的迭代器失效）；`std::deque<T>` → `Std_deque[T]`（两端增删 O(1)，随机访问 O(1)，在两端增删时指向其他元素的引用保持有效）。
3. **无序容器：什么时候必须复现官方版的遍历顺序**：`std::unordered_map`、`std::unordered_set`、`std::unordered_multimap`、`std::unordered_multiset` → `Std_unordered_map[K, V]`、`Std_unordered_set[K]`、`Std_unordered_multimap[K, V]`、`Std_unordered_multiset[K]`，构造函数接收哈希函数和相等函数（对应模板参数 `Hash`、`KeyEqual`，如 `HashOfPtr`、`PeerIdHash`）。逐个声明按下面三条判断用哪种：
   - **必须用 `Std_unordered_*`**：遍历的结果会以某种顺序出现在进程外——HTTP 响应、Hook 请求、保存的文件、对客户端的发送顺序，或者回调的执行先后会影响外部可见行为（日志除外）。典型：`MediaSource.cpp:35` 的四层嵌套表，流列表接口的输出顺序由它决定。
   - **允许用 Go 原生 `map`**：键是指针或地址（官方版的遍历顺序取决于堆地址，本来就不可复现，如 `TcpServer.h:127`）；或者遍历只做求和、计数、存在性判断，每个元素的处理互不依赖先后（如 `EventPoller.h:350`）；或者根本不遍历，只按键查找（如 `NoticeCenter.h:183`）。声明处必须写一行注释 `// 遍历顺序不可观察：<原因>`，审查者核对。
   - **拿不准时用 `Std_unordered_*`**。
   `Std_unordered_*` 的遍历顺序要和官方版 libstdc++ 的 `_Hashtable` 一致：哈希函数按 libstdc++ 的 `std::hash`（`std::string` 用 `_Hash_bytes`，种子 `0xc70f6907`；整数、枚举、指针直接转成 `size_t`），桶数按 libstdc++ 的素数表增长，`max_load_factor` 为 1.0，新节点和重哈希后节点在全局单链表里的位置按 libstdc++ 的规则，相同键的元素（`multi*`）相邻。这些细节**以探针金样为准**：实现卡必须用 `tools/probes` 在官方版 libstdc++ 上，对「插入、删除、重哈希、`clear`、拷贝、`swap`」序列录遍历顺序金样（字符串键和整数键各至少 6 组），Go 版逐条一致；做不到的差异登记 `docs/deviations.md`。GCC 版本由探针镜像决定，记在 `doc.go` 里。
4. **继承标准容器的类**（`AnyStorage`、`mINI_basic<variant>`、`StrCaseMap`、`HttpArgs`、`List<T>`，以及 `EventPoller` 经 `AnyStorage` 间接继承）：在结构体里**嵌入**对应的 `Std_X`，容器的方法随之提升（ADR-013 二·1）。需要把对象当 `std::map&` 传给别处时，传 `&x.Std_map`。派生类自己声明的同名方法遮蔽被嵌入容器的方法（上游 `StrCaseMap::operator[]`、`emplace` 就是这样），调用被遮蔽的原方法 `Super::emplace(…)` 写 `m.Std_multimap.Emplace(…)`。嵌入泛型容器的实例是允许的：`type mINI_basic[V any] struct { Std_map[string, V]; … }`。
5. **迭代器、遍历、删除**：
   - `begin()`、`end()` → `Begin()`、`End()`，返回迭代器值；迭代器类型 `Std_X_iterator`，方法 `Operator_deref() *Std_pair[K, V]`（`map` 类）或 `*T`（`set`、`list`、`deque` 类）、`Operator_inc()`（前缀）、`Operator_inc_2()`（后缀，返回旧值）、`Operator_eq`、`Operator_ne`（ADR-012 一·8）。键视为只读，Go 不强制，改键属于未定义行为，与 C++ 一样。
   - 边遍历边删：`it = m.erase(it)` → `it = m.Erase(it)`，返回被删元素的下一个迭代器；删除只使被删元素的迭代器失效，其他迭代器保持有效（`unordered_*` 在重哈希之后，所有迭代器失效，与 libstdc++ 一致）。
   - 基于范围的 `for (auto &kv : m)`：照上游写成 `for it := m.Begin(); !it.Operator_eq(m.End()); it.Operator_inc()`。**循环体内不增删元素**时，允许用便利方法 `for k, v := range m.All()`（`All()` 不是 `std` 的成员，不占编号，按同一遍历顺序产出键和值指针）。
   - `operator[]` 缺键时插入一个值初始化的元素，并返回指向它的指针：`Operator_index(key) *V`；`at()` 缺键 `panic(*Std_out_of_range)`；`find()` 返回迭代器，没找到等于 `End()`；`count()`、`emplace()`、`insert()`、`erase(key)` 按标准语义。
6. **`std::pair<A, B>`** → `Std_pair[A, B]`，字段 `First`、`Second`（ADR-001：公开数据成员只改首字母）；`std::make_pair(a, b)` → `Std_make_pair(a, b)`。`map` 的元素类型是 `Std_pair[K, V]`（键的 `const` 不强制）。
7. **`std::tuple<…>`**：Go 没有可变个数的类型参数，按个数写成 `Std_tuple2[A, B]`、`Std_tuple3[A, B, C]`、`Std_tuple4[A, B, C, D]`……（个数用数字紧贴名字，不带下划线，避免与 ADR-012 的重载编号 `_2` 混淆），字段 `Item0`、`Item1`……；`std::get<0>(t)` 写成 `t.Item0`；`std::make_tuple` → `Std_make_tuple2`、`Std_make_tuple3`……。用到更多个数的卡自己补，不用新增 ADR。
8. **`std::optional`**：参考副本里没有任何使用（上表），本 ADR 不规定写法；以后出现再新增 ADR。

#### 二、元素与拷贝

1. **元素按值还是按指针**：和上游的元素类型一致。`std::map<K, T>` 里的 `T` 是值类型就在节点里按值存放，`std::map<K, std::shared_ptr<T>>` 里存 `*T`（多态类存 `IT`，ADR-013 三·1）。
2. **引用稳定性**：容器是节点式的。`Operator_index`、`Find`、`Emplace` 拿到的元素指针，在这个元素被删除之前一直有效，插入、重哈希、增长都不会让它挪位置（`vector` 例外，仍是切片，`&v[i]` 在 `append` 之后可能失效，与 C++ 一致）。
3. **拷贝**：Go 的结构体赋值会让两个容器共用节点，所以容器类型不允许直接赋值复制（带 `_ Noncopyable` 空白字段，`go vet` 能拦住）。C++ 的拷贝构造和拷贝赋值写成 `NewStd_X_n(that)`、`Operator_assign`，元素逐个拷贝；移动构造和移动赋值后，来源容器为空。
4. **并发**：与 C++ 一样，容器本身不加锁；上游用 `mutex` 保护的地方，Go 同样用 `sync.Mutex`。`-race` 测试照常跑。

#### 三、不在本 ADR 内

- 容器的具体实现细节（树的种类、桶的布局）：由实现这些容器的功能卡决定，只要满足上面的行为约束并通过探针金样。
- `std::function`、智能指针、`std::atomic`：见 ADR-012、ADR-004。

### 理由

- 这些容器的行为会渗到对外输出里：`unordered_map` 的遍历顺序决定流列表接口输出的先后，`std::multimap` 的键序决定延时任务的执行先后，`std::map` 的键序决定 `mINI` 保存 `config.ini` 时各个键的顺序。Go 原生 `map` 的遍历顺序是随机的，不能直接顶替。
- 全部放在 `toolkit/util` 并加 `Std_` 前缀，是为了不新增顶层包（ADR-001），也和 ZLM-69 已落地的 `Std_exception` 家族一致。
- 允许在「顺序不可观察」时使用 Go 原生 `map`，是因为完整复现 libstdc++ 的哈希表要付出很大的实现和测试代价，而上游大多数 `unordered_map` 只用来按键查找；每个例外要在声明处写明原因，审查者逐个核对，不是默认放宽。
- 比较函数必须逐字对应上游的比较器：`StrCaseMap` 决定 HTTP 请求头的大小写合并和顺序，差一个字符就是行为差异。

### 验算表

下表「规则」列用 **一·n**、**二·n** 指本节「决定」里的对应条目。

| 上游声明（摘要） | 文件:行号 | 规则 | Go 写法 |
|------------------|-----------|------|---------|
| `class AnyStorage : public std::unordered_map<std::string, Any>` | `ZLToolKit/src/Util/util.h:548` | 一·1、一·4 | `type AnyStorage struct { Std_unordered_map[string, Any] }`；`storage[key]` 写 `storage.Operator_index(key)` |
| `class EventPoller : public TaskExecutor, public AnyStorage, public std::enable_shared_from_this<EventPoller>` | `ZLToolKit/src/Poller/EventPoller.h:49` | 一·4、ADR-013 二·2 | `EventPoller` 嵌入 `TaskExecutor`、`AnyStorage`；`AnyStorage` 的方法被提升到 `EventPoller` |
| `template<typename variant> class mINI_basic : public std::map<std::string, variant>` | `ZLToolKit/src/Util/mini.h:34` | 一·2、一·4 | `type mINI_basic[V any] struct { Std_map[string, V]; … }`（嵌入泛型实例是允许的） |
| `struct StrCaseCompare`（`strcasecmp(…) < 0`，31-33）；`class StrCaseMap : public std::multimap<std::string, std::string, StrCaseCompare>`（35）；`operator[]` 缺键时插入空串（39） | `ZLMediaKit/src/Common/Parser.h:31`；`ZLMediaKit/src/Common/Parser.h:35`；`ZLMediaKit/src/Common/Parser.h:39` | 一·2、一·4 | `StrCaseCompare` 写成 `func(a, b string) bool`（用 `util` 里与 C 库 `strcasecmp` 同行为的函数）；`StrCaseMap` 嵌入 `Std_multimap[string, string]`；自己的 `Operator_index`、`Emplace` 遮蔽被嵌入类型同名方法，`Super::emplace` 写 `m.Std_multimap.Emplace` |
| `class HttpArgs : public std::map<std::string, toolkit::variant, StrCaseCompare>` | `ZLMediaKit/src/Http/HttpClient.h:30` | 一·2、一·4 | 嵌入 `Std_map[string, variant]`，构造时传入 `StrCaseCompare` 比较函数 |
| `using SchemaVhostAppStreamMap = unordered_map<string, VhostAppStreamMap>;`（35）；`for (auto &pr : map)` 遍历所有流（318-323） | `ZLMediaKit/src/Common/MediaSource.cpp:35`；`ZLMediaKit/src/Common/MediaSource.cpp:36`；`ZLMediaKit/src/Common/MediaSource.cpp:320` | 一·3 | 遍历顺序会出现在流列表接口的输出里 → 必须用 `Std_unordered_map`（四层嵌套每一层都是） |
| `std::unordered_map<std::string, std::weak_ptr<Session>> _map_session;`；遍历时 `it = _map_session.erase(it);` | `ZLToolKit/src/Network/Server.h:51`；`ZLToolKit/src/Network/Server.cpp:79` | 一·5 | 边遍历边删：`it = m.Erase(it)` 返回下一个迭代器；回调执行顺序可能被外部观察，用 `Std_unordered_map` |
| `std::unordered_map<std::string, EventDispatcher::Ptr> _mapListener;`；`delListener` 里的遍历删除 | `ZLToolKit/src/Util/NoticeCenter.h:183`；`ZLToolKit/src/Util/NoticeCenter.h:131` | 一·3 | 只按事件名查找，遍历时逐个处理且结果与顺序无关 → 允许用 Go `map[string]*EventDispatcher`，声明处注释写明 |
| `std::unordered_map<SessionHelper *, SessionHelper::Ptr> _session_map;`（指针做键） | `ZLToolKit/src/Network/TcpServer.h:127` | 一·3 | 指针做键，官方版遍历顺序由堆地址决定、本来就不可复现 → 允许 Go `map[*SessionHelper]…` |
| `std::unordered_set<int> _event_cache_expired;` | `ZLToolKit/src/Poller/EventPoller.h:350` | 一·3 | 只做存在性判断 → 允许 `map[int32]struct{}` |
| `std::multimap<uint64_t, DelayTask::Ptr> _delay_task_map;`；`for (auto it = task_copy.begin(); …; it = task_copy.erase(it))` | `ZLToolKit/src/Poller/EventPoller.h:354`；`ZLToolKit/src/Poller/EventPoller.cpp:617` | 一·2、一·5 | `Std_multimap[uint64, *DelayTask]`，按键升序，相同键保持插入先后；任务执行顺序因此与官方版一致 |
| `std::map<uint32_t, uint32_t> _rtt;` | `ZLMediaKit/src/Rtcp/RtcpContext.h:181` | 一·2 | `Std_map[uint32, uint32]`，默认用整数的自然顺序 |
| `std::set<uint64_t> _pts_sorter;` | `ZLMediaKit/src/Common/Stamp.h:179` | 一·2 | `Std_set[uint64]` |
| `std::deque<HlsSegmentInfo> _seg_dur_list;` | `ZLMediaKit/src/Record/HlsMaker.h:292` | 一·2 | `Std_deque[HlsSegmentInfo]`，元素按值存放 |
| `template<typename T> class List : public std::list<T>` | `ZLToolKit/src/Util/List.h:185` | 一·2、一·4 | `List[T]` 嵌入 `Std_list[T]`，自己只写 `Append`、`For_each`、`For_each_2` |
| `std::unordered_map<int, std::pair<Track::Ptr, FrameMergerImp>> _tracks;`；`std::pair<RtmpPacket::Ptr, RtmpPacket::Ptr>`（RtmpProtocol.h:108） | `ZLMediaKit/src/Rtp/Decoder.h:74`；`ZLMediaKit/src/Rtmp/RtmpProtocol.h:108` | 一·3、一·6 | `Std_pair[*Track, FrameMergerImp]`；`it->second.first` 写 `it.Operator_deref().Second.First` |
| `static unordered_map<string, std::tuple<char *, int64_t, weak_ptr<char>>> s_shared_mmap;`；`std::get<0>(it->second)`（81） | `ZLMediaKit/src/Http/HttpBody.cpp:58`；`ZLMediaKit/src/Http/HttpBody.cpp:81` | 一·7 | `Std_tuple3[…]`，`std::get<0>(t)` 写 `t.Item0` |
| `std::unordered_multimap<std::string, std::tuple<RingType::RingReader::Ptr, std::weak_ptr<RtpSender>>> _rtp_sender;`；`std::get<1>(pr.second).lock()`（.cpp:228） | `ZLMediaKit/src/Common/MultiMediaSourceMuxer.h:250`；`ZLMediaKit/src/Common/MultiMediaSourceMuxer.cpp:228` | 一·3、一·7 | `Std_unordered_multimap[string, Std_tuple2[…]]`，相同键的元素在遍历里相邻 |
| `std::unordered_map<std::string, std::map<std::string, std::map<std::string, HttpCookie::Ptr>>> _all_cookie;`（无序里套有序） | `ZLMediaKit/src/Http/HttpCookie.h:68` | 一·2、一·3 | 外层 `Std_unordered_map`，里面两层 `Std_map` |

### 对各卡的约束

- 声明一个标准容器成员或变量时，在卡片评论里列出：上游声明（文件:行号）、选用的 Go 类型、若用 Go 原生 `map` 则说明「遍历顺序不可观察」的理由。
- 实现 `Std_unordered_*` 的卡，遍历顺序金样不通过不得合入；金样里要包含字符串键、整数键、删除后再插入、重哈希边界。
- 边遍历边删的循环，必须有测试覆盖「删除当前元素后继续遍历」。
- 继承标准容器的类，在 `doc.go` 的重载编号表里要标出「遮蔽了哪个被嵌入容器的方法」。

---

## ADR-015 成员函数模板、`std::` 类型名与 `nullptr_t` 形参

### 决定

#### 一、成员函数模板

1. **Go 的方法不能有类型参数**，所以成员函数模板写成**包级泛型函数**：`类名_方法名[T](接收者, 参数…)`，接收者是第一个参数（形参名用类名首字母小写）。例：`Any::get<T>(bool safe)` → `Any_Get[T](a *Any, safe bool) *T`，调用写 `Any_Get[int](a, true)`。成员函数模板与同名的非模板成员函数**共用同一个编号序列**（按声明顺序），形态可以不同：`Any::get` 的三个声明（`util.h:487、497、500`）依次是泛型函数 `Any_Get`、方法 `(*Any).Get_2`、泛型函数 `Any_Get_3`。构造函数模板同理写成泛型函数 `NewX_n[T](…)`（例：`NewAny_4[T]`）。
2. **按模板参数的用途选写法**：
   - (a) **只表示「任意可调用对象」**（`template<typename FUNC> … (FUNC &&f)`）：ADR-012 三，写成具体的 `func(…) …`，不用泛型。
   - (b) **只用来标识或存取类型**（`Any::get<T>`、`set<T>`、`is<T>`）：Go 泛型类型参数 `[T any]`，调用时显式实例化。
   - (c) **用来 `new T(…)` 创建对象**（`TcpServer::start<SessionType>`，`TcpServer.h:59-71`）：Go 泛型不能调用构造函数，把「怎么创建」作为一个普通参数传入（`create func(sock *Socket) T`）；`typeid(T).name()` 的结果用于日志或登记名字时，由调用点传入上游类名的字符串常量。参数个数超过 5 个时，在函数注释里写明与上游一一对应（AGENTS.md 第 8 节允许为了 1:1 超出）。
   - (d) **可变参数模板和转发引用**（`template<typename ...ArgsType>`、`T &&`）：只用于流式输出格式化的，按 ADR-012 三写成 `...any` 或 `any`，输出格式与 `ostream` 一致；只用于把参数转发给另一个构造函数的，按 ADR-013 二·8 逐个实例写。
   - (e) **按 `enable_if`、类型特征选择的一组重载**（`TaskExecutor.h:134-147` 的 `defaultValue<T>()`）：Go 里不做类型特征判断，这类重载在每个分支返回的都是「零值」时，合并成一个泛型函数 `TaskCancelableImp_defaultValue[T any]() T { var zero T; return zero }`，编号表里登记「三个声明合并，原因：各分支都返回零值」。这是 ADR-012 一·7「重载一律分开」的**唯一例外**，只适用于分支行为完全相同的情形；其他按 trait 选择的重载仍然分开写。

#### 二、`std::` 类型在 Go 里的名字

1. **命名规则**：`std::X` → `toolkit/util` 包里的 `Std_X`（`X` 保持上游的写法，包括下划线），文件名 `std_x.go`。成员函数名、重载编号见 ADR-014 一·1。理由见「理由」。
2. **异常家族**（与 ZLM-69 已落地的 `toolkit/util/std_exception.go` 一致，不需要改名）：
   - `std::exception` 是接口 `Std_exception`（方法 `What() string` 和 `Error() string`），对应 `catch (std::exception &ex)`。
   - 具体类型已有 `Std_runtime_error`、`Std_out_of_range`、`Std_invalid_argument`、`Std_length_error`，各有 `NewStd_X(what string)`。上游只 `throw`、`catch` 这四种和 `std::exception` 本身（`rg -o 'catch \('` 统计：`std::exception` 含 `using namespace std` 后省略前缀的写法共 111 处，`std::length_error` 3 处，其余是上游自己定义的异常类，另有 2 处 `py::error_already_set` 属于不做的 Python 插件）。`std::logic_error` 及其他标准异常上游没有使用，不定义；以后用到的卡再补，命名同上。
   - 上游自己的异常类：直接继承 `std::exception`（`SockException`，`Socket.h:73`）→ 自己实现 `What()` 和 `Error()`，满足 `Std_exception`，不嵌入基类；继承 `std::runtime_error` 等（`ApiRetException`、`MediaSourceEvent::NotImplemented`、`AssertFailedException`）→ 嵌入导出的 `util.Std_runtime_error`。
   - `throw X(…)` → `panic(NewX(…))`（指针）；`try { … } catch (X &ex) { … }` → 在 `defer` 里 `recover()`，用 `switch r := r.(type)` 按上游 `catch` 子句的顺序逐个列出：`catch (X &ex)` → `case *X:`，`catch (std::exception &ex)` → `case util.Std_exception:`，`catch (...)` → `default:`。**不是 C++ 异常的 panic（如 Go 运行时错误）不能被 `catch (std::exception&)` 吞掉**：没有匹配的 `case` 时重新 `panic(r)`；只有上游写了 `catch (...)` 才用 `default:` 兜住。捕获边界仍按 ADR-005。
3. **不做的**：`std::bad_alloc` 只出现在 `config.cpp:681、697` 的全局 `operator new` 替换里，Go 没有对应的机制，也没有人 `catch` 它，不定义。

#### 三、形参里的 `std::nullptr_t`

确认现有做法：**不写这个形参**，函数仍然占上游声明顺序里的那个编号，调用点不传参数。例：`Any &operator=(std::nullptr_t)` → `(*Any).Operator_assign_3()`；`onceToken(std::nullptr_t, task onDestructed = nullptr)` → `NewOnceToken_2(onDestructed func())`（只省略 `nullptr_t` 那一个形参，其余照写）；`AMFEncoder & operator <<(std::nullptr_t)` → `(*AMFEncoder).Operator_lshift_3()`（它在 `amf.h` 里是第 3 个 `operator<<`）。因为编号区分了名字，省略形参后不会与别的重载重名。

### 理由

- 成员函数模板按用途分类，是因为 Go 泛型只能做「类型标识和存取」，不能做「构造对象」「按类型特征选重载」，硬套泛型会写出看似通用、实际不对应上游行为的代码。
- `Std_` 前缀写在 `toolkit/util` 里：不新增顶层包（ADR-001），不需要改 `docs/source-map.md`，也与 ZLM-69 已落地的 `Std_exception` 家族一致，所以不需要改任何已提交的名字。
- 异常只定义上游真用到的几种：多定义的类型没有测试能约束，反而会在审查时引出「是不是该和官方版一致」的疑问。
- `nullptr_t` 形参没有 Go 对应的类型，也没有信息量（只有一种取值），省略它并保留编号，既不丢重载的对应关系，也让调用点更干净。

### 验算表

下表「规则」列用 **一·n、二·n、三** 指本节「决定」里的对应条目。

| 上游声明（摘要） | 文件:行号 | 规则 | Go 写法 |
|------------------|-----------|------|---------|
| `template <typename SessionType> void start(uint16_t port, const std::string &host = "::", uint32_t backlog = 1024, const std::function<void(std::shared_ptr<SessionType> &)> &cb = nullptr)` | `ZLToolKit/src/Network/TcpServer.h:59`；`ZLToolKit/src/Network/TcpServer.h:60` | 一·1、一·2(c) | `TcpServer_Start[T ISession](s *TcpServer, port uint16, host string, backlog uint32, create func(sock *Socket) T, cb func(T), cls_name string)`：`new SessionType(sock)` 由 `create` 完成，`typeid(SessionType).name()` 由 `cls_name` 传入；参数超过 5 个在函数注释里说明与上游一一对应 |
| `template<typename T, typename... ArgsType> void set(ArgsType &&...args)`（470）；`template<typename T> T &get(bool safe = true)`（486） | `ZLToolKit/src/Util/util.h:471`；`ZLToolKit/src/Util/util.h:487` | 一·1、一·2(b) | `Any_Set[T](a *Any, value T)`、`Any_Get[T](a *Any, safe bool) *T`（ZLM-69 已按此实现） |
| `SockSender` 的四个 `operator<<`：`const char *`（881）、`std::string`（884）、`Buffer::Ptr`（887）、模板 `T &&`（892） | `ZLToolKit/src/Network/Socket.h:881`；`ZLToolKit/src/Network/Socket.h:884`；`ZLToolKit/src/Network/Socket.h:887`；`ZLToolKit/src/Network/Socket.h:892` | 一·2(d)、ADR-012 一·8 | `Operator_lshift`、`_2`、`_3`；模板那个是 `Operator_lshift_4(buf any)`，按 `ostream` 的格式规则输出后调用 `Send_2` |
| `TaskCancelableImp` 里三个按 trait 选择的 `defaultValue<T>()`（`void`、指针、整数） | `ZLToolKit/src/Thread/TaskExecutor.h:134`；`ZLToolKit/src/Thread/TaskExecutor.h:138`；`ZLToolKit/src/Thread/TaskExecutor.h:144` | 一·2(e) | 合并成一个 `TaskCancelableImp_defaultValue[T any]() T { var zero T; return zero }`，编号表登记三个声明都对应它 |
| `AMFEncoder & operator <<(std::nullptr_t);`（第 3 个 `operator<<`） | `ZLMediaKit/src/Rtmp/amf.h:139` | 三 | `(*AMFEncoder).Operator_lshift_3()`：不写 `nullptr_t` 形参，仍占第 3 号 |
| `void operator=(std::nullptr_t)`（`TaskCancelableImp`） | `ZLToolKit/src/Thread/TaskExecutor.h:122` | 三 | `(*TaskCancelableImp[…]).Operator_assign()` |
| `Any &operator=(std::nullptr_t)` | `ZLToolKit/src/Util/util.h:529` | 三 | `(*Any).Operator_assign_3()`（ZLM-69 已按此实现） |
| `onceToken(std::nullptr_t, task onDestructed = nullptr)` | `ZLToolKit/src/Util/onceToken.h:29` | 三 | `NewOnceToken_2(onDestructed func())`：只省略 `nullptr_t` 那一个形参 |
| `class SockException : public std::exception`；`const char *what() const noexcept override`（91） | `ZLToolKit/src/Network/Socket.h:73`；`ZLToolKit/src/Network/Socket.h:91` | 二·2 | `SockException` 自己实现 `What()` 和 `Error()`，满足接口 `util.Std_exception`，不嵌入任何基类 |
| `class ApiRetException : public std::runtime_error` | `ZLMediaKit/server/WebApi.h:61` | 二·2 | `type ApiRetException struct { util.Std_runtime_error; code int32; … }`；`throw ApiRetException(…)` → `panic(NewApiRetException(…))` |
| `class AssertFailedException : public std::runtime_error`；`AssertFailedException(T && ...args) : std::runtime_error(std::forward<T>(args)...)`（221） | `ZLToolKit/src/Util/util.h:218`；`ZLToolKit/src/Util/util.h:221` | 二·2 | 嵌入 `util.Std_runtime_error`（ZLM-69 已实现） |
| `throw std::length_error(…)`（RtpCodec.cpp:20）与 `catch (const std::length_error &ex)`（RtspMuxer.cpp:157） | `ZLMediaKit/src/Rtsp/RtpCodec.cpp:20`；`ZLMediaKit/src/Rtsp/RtspMuxer.cpp:157` | 二·2 | `panic(util.NewStd_length_error(msg))`；`recover` 后 `case *util.Std_length_error:` |
| `catch (std::exception &ex) { WarnL << ex.what(); }` | `ZLMediaKit/src/Rtsp/RtspMediaSource.h:63` | 二·2 | `case util.Std_exception:` 里调 `ex.What()`；没有匹配到的 panic 要重新 `panic(r)` |
| `throw std::bad_alloc();`（全局 `operator new` 替换） | `ZLMediaKit/src/Common/config.cpp:681` | 二·3 | 不做：Go 没有替换全局 `operator new` 的机制，也没有 `catch` 它的地方 |

### 对各卡的约束

- 声明成员函数模板时，在卡片评论里写明它属于一·2 的哪一类（a～e），审查者核对。
- 新增异常类时，先在 `rg 'catch \('` 里确认上游真的有人 `catch` 或 `throw` 它，再按二·2 写；`catch` 子句改写成 `switch` 时必须保持上游的子句顺序。
- 凡出现 `std::` 类型的函数签名，注释里同时写上游签名和 `Std_` 名字。

### 改名清单（本 ADR 对 ZLM-69 已落地写法的核对结果）

核对依据：ZLM-69 分支 `slate/zlm-69-util-basics` 的 `0f017ce`。

- **一致，不需要改**：`Any_Set`、`Any_Set_2`、`Any_Get`、`Any_Get_3`、`Any_Get_shared`、`Any_Is`、`(*Any).Get_2`、`NewAny_4[T]`；`Std_exception`（接口）、`Std_runtime_error`、`Std_out_of_range`、`Std_invalid_argument`、`Std_length_error`；`(*Any).Operator_assign_3()`、`NewOnceToken_2`。
- **需要改**：`toolkit/util/list.go` 里 `List[T]` 把全部 `std::list` 成员实现在自己身上。按 ADR-014 一·2、一·4，应拆成两个类型：
  - `Std_list[T]`（新文件 `toolkit/util/std_list.go`）：`Emplace_back`、`Emplace_front`、`Push_back`、`Push_front`、`Pop_front`、`Pop_back`、`Front`、`Back`、`Size`、`Empty`、`Clear`、`Swap`、`Begin`、`End`、`Rbegin`、`Rend`、`Erase`，以及迭代器 `List_iterator` → `Std_list_iterator`、`List_reverse_iterator` → `Std_list_reverse_iterator`（含它们的 `Operator_deref`、`Operator_inc`、`Operator_dec`）；构造函数按 `std::list` 的构造函数写成 `NewStd_list`、`NewStd_list_2`……；
  - `List[T]`（保留在 `toolkit/util/list.go`）：嵌入 `Std_list[T]`，只写 `Append`、`For_each`、`For_each_2` 和现有的 `NewList`、`NewList_2`……（它们创建 `List`）。
  - 涉及文件：`toolkit/util/list.go`、`list_test.go`、`util_infra_list_golden_test.go`、`doc.go`（重载编号表里 `List.h:187` 那几行）。
  - 这是机械改名，不改行为，由 ZLM-69 的后续卡或单独一张卡执行；本卡不碰实现代码。
- **尚未实现，由新卡负责**：`noncopyable`（`util.Noncopyable`）、`AnyStorage`（嵌入 `Std_unordered_map[string, Any]`）。
