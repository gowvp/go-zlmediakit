# C++ 探针与金样

大多数功能用 `conformance/` 黑盒用例（见 `docs/testing.md`）就够了。只有「某个纯函数或解析器的真实结果黑盒看不到，又必须知道官方版怎么算」时，才写探针（见 `AGENTS.md` 第 5 节）。探针是一段小程序，链接固定提交的上游库，把结果打印到标准输出，再存进 `testdata/golden/`。

## 前置条件

- 本机已安装 Docker（Desktop 或引擎均可）。
- 参考副本默认在仓库上一级的 `go-zlmediakit-ref`，可用 `ZLM_REF_DIR` 覆盖。
- 首次使用先构建镜像并编译上游（耗时较长，见下文）。

## 构建 builder

```bash
tools/builder/build.sh image      # 构建 go-zlm-builder:1-amd64
tools/builder/build.sh compile    # sync + cmake + ninja，产物在命名 volume
```

- **平台固定为 `linux/amd64`**（`ZLM_BUILDER_PLATFORM` 可以改，默认值就是它）。官方版是 amd64 镜像，探针在同一种 CPU 架构上编译运行，录出来的金样才和官方版一致：`char` 在 arm64 上默认无符号、在 amd64 上有符号；把负的 `double` 转成 `uint64_t`，arm64 得到 0，amd64 得到接近 2 的 64 次方的数，上游 `SmoothTicker` 的读数就因此不同（实测过：同一批 28 组 util 探针里只有它在两种架构上结果不同；那批探针存档在 tag `archive/zlm-69-util-port`，不在 main 上）。Apple 芯片的机器上由 Docker 转译运行，比原生慢，但结果可靠；`ZLM_BUILDER_PLATFORM=linux/arm64` 只用于本机排查，录出来的金样不能提交。
- **命名 volume 与镜像标签** 带 CPU 后缀，例如 `go-zlm-builder-work-amd64`、`go-zlm-builder:1-amd64`，避免 arm64/amd64 混用。
- **并行度** 默认 `ZLM_BUILD_JOBS=4`（8GB Docker 建议 4；OOM 时改为 2）。
- **锁**：`sync`/`compile` 对 volume 内 `.builder.lock` 加**独占**锁；`tools/probes/run.sh` 加**共享**锁。有人正在 `compile` 时，探针会等待，不会读到半成品。

### ENABLE_SERVER 默认关闭

`compile` 默认 `-DENABLE_SERVER=OFF`，只为缩短全量编译；门禁用例与绝大多数探针不依赖 `MediaServer` 可执行文件。

若以后探针需要 `#include` 或链接 `server/` 下符号，请：

```bash
ZLM_BUILD_SERVER=1 tools/builder/build.sh compile
```

`ZLM_BUILD_SERVER` 取值变化（相对 volume 内已记录的 `.configured-options`）会触发 cmake 重新配置，随后 ninja 做增量编译；请在卡片评论里说明原因后再长期打开。

### libsrtp 版本说明

Builder 镜像使用 Ubuntu `libsrtp2-dev` **2.5.0**。官方 ZLMediaKit `dockerfile` 从源码构建 **v2.3.0**。若 WebRTC 相关门禁用例或探针与官方行为不一致，应先用与官方同版本的源码 libsrtp 对照一次，结果记入 `docs/upstream-ctest-baseline.md`，**不得**悄悄放宽 Go 测试断言。

## 运行探针

示例探针 C++ 源放在 `tools/probes/example/native/probe.cpp`（单独子目录），与同目录下的 Go 测试分开，这样 `go test ./...` 在不启用 cgo 时仍能通过。

```bash
tools/probes/run.sh tools/probes/example/native/probe.cpp
tools/probes/run.sh path/to/probe.cpp -- arg1 arg2
```

`--` 之后的参数会原样传给探针程序（含空格、引号、`$` 等特殊字符）。

标准输出原样回到终端；编译错误也会原样显示。探针输出应是稳定 JSON 或纯文本，不要打印时间戳、随机数、指针值。

## 生成并提交金样

1. 确保 `tools/builder/build.sh compile` 已成功。
2. 连续运行探针 **3 次**，输出必须完全一致：

```bash
tools/probes/run.sh tools/probes/example/native/probe.cpp | tee /tmp/out1
tools/probes/run.sh tools/probes/example/native/probe.cpp | tee /tmp/out2
cmp /tmp/out1 /tmp/out2
```

3. 写入仓库：

```bash
tools/probes/run.sh tools/probes/example/native/probe.cpp > testdata/golden/probes/example.json
```

4. 提交顺序：先 `test:` 金样与测试，再 `feat:` Go 实现（其他模块适用）。

### AV1 原始帧打包

推拉时解包器会先丢弃超长的 OBU 长度字段，无法借此观察打包器收到同一帧会怎样处理。`tools/probes/rtp/native/av1.cpp` 直接将 `testdata/media/ext-libaom-av1.ivf` 跳过 44 字节容器头的首帧交给官方 `AV1RtpEncoder`。八组输入包括原帧、长度值仍为 10 的 7 到 10 字节 LEB128、缺少长度、未终止和声明长度过大。

每组用独立编码器，固定 PT 96、SSRC 1234、MTU 200、时钟 90000 Hz，先发 40 ms 的测试帧，再发 80 ms 的正常帧。金样记录两帧输入与全部带头 RTP 报文，用于比较拒绝、恢复和连续序号。

```sh
tools/probes/record.sh rtp av1
go test -count=1 ./internal/rtp -run '^TestAV1LEB(Golden|Limits)$'
```

### JPEG 原图编码

网络推拉会丢失 JPEG 的霍夫曼表、标记前的填充字节，重建 JPEG 时也可能省略间隔为 0 的 DRI 段。探针 `tools/probes/rtp/native/jpeg.cpp` 直接调用官方 `JPEGRtpEncoder`，内嵌 `testdata/media/ext-jpeg.jpg` 和带真实重启标记的 `ext-jpeg-restart.jpg`。两张图的生成方法见 [CHANGELOG](../CHANGELOG.md#测试素材)。

34 组向量覆盖霍夫曼表分段、表号与内容、SOF0 缺失、段前填充、单个和多个 DRI、双量化表及 RST0 到 RST4。固定 PT 26、MTU 200、SSRC 1234、时钟 90000 Hz、时间戳 40 ms。金样保存输入图片和完整 RTP 包，拒绝时包数组为空。Go 比较每个包的全部字节，分别重组两端报文，检查帧数和可显示图片的像素。另用单元测试验证全 FF 结尾、短段、越界及恢复。

```sh
tools/probes/record.sh rtp jpeg
go test -count=1 ./internal/rtp -run '^TestJPEG(DHTGolden|MarkerBounds)$'
```

## Go 测试如何读金样

见 `tools/probes/example/example_test.go`：读取 `testdata/golden/probes/example.json`。金样被误删时测试必须**失败**并提示重新运行 `run.sh` 的命令，不能用 `Skip` 糊弄过去。

日常 `go test ./...` **不需要** Docker，只要金样已在仓库里。

推荐用包 `tools/probes/golden` 读取金样（`golden.Load`、`golden.Read`、`golden.Hex`），金样缺失或格式不符时会返回带 `golden.RegenCommand` 的报错，不要用 `t.Skip`。

### 金样格式约定

以下约定供后续所有模块探针与 Go 对照测试共用；与 ZLM-4 示例 `example.json` 的简单形状并存时，**新探针一律采用本节结构**。

#### 目录与命名

| 角色 | 路径或用法 |
|------|------------|
| 探针源码 | `tools/probes/<模块>/native/<组>.cpp`（单文件，输入向量写在源码里） |
| 金样文件 | `testdata/golden/probes/<模块>_<组>.json` |
| 连录命令 | `tools/probes/record.sh <模块> <组>`（连跑 3 次，一致才写入） |
| Go 读取 | `golden.Load("<模块>_<组>", &g)`，`golden.Path` / `golden.RegenCommand` 用于报错提示 |

`run.sh` 每次只挂载一个 `.cpp`，读不到仓库内其它输入文件，因此**输入与期望都写进金样 JSON**，Go 测试只读金样，用金样里的 `input` 调 Go 实现，再与 `expect` 比对。

#### 顶层 JSON 结构

探针 stdout 为**一个** JSON 对象，建议用 jsoncpp 的 `Json::Value` + `toStyledString()` 输出（键按字母序；制表符缩进；`"键" : 值` 冒号两侧各一个空格；值是对象或数组时冒号后面直接换行；**末尾必须有换行**）。禁止打印时间戳、随机数、指针、进程号等不稳定字段。

```json
{
	"cases" : 
	[
		{
			"expect" : 
			{
				"result_hex" : "616263"
			},
			"input" : 
			{
				"text_hex" : "616263"
			},
			"name" : "用例名"
		}
	],
	"probe" : "<模块>/<组>",
	"upstream" : "<上游源码相对参考副本的路径，如 ZLToolKit/src/Util/util.cpp>"
}
```

- `cases`：数组，每项一条用例；`name` 在**同一金样文件内唯一**且稳定（改语义时换名，不要就地改含义）。
- 每个用例先逻辑上准备 `input`，再记录 `expect`（JSON 里键仍按字母序：`expect` 在 `input` 前）。
- `probe`、`upstream` 便于审查定位源码；`upstream` 写参考副本内路径，不写本仓库路径。

#### 字节与二进制字段

任何可能含 `\0`、非 UTF-8 或控制字符的数据，**一律**用字段名以 `_hex` 结尾的小写十六进制表示（长度为偶数，字符仅 `0-9a-f`），表示精确字节序列。可额外附同名语义的纯文本字段给人阅读，**Go 测试只认 `_hex`**。解码用 `golden.Hex`。

#### 大整数

可能超过 \(2^{53}\) 的 64 位整数写成**十进制字符串**，字段名以 `_u64` 或 `_i64` 结尾；其它整数用 JSON number。

#### 大数据（≥ 64KB）

不要把超大输入原样塞进金样。输入侧用生成式：

```json
"payload" : { "count" : 40000, "repeat_hex" : "6162" }
```

表示把 `repeat_hex` 解码后的字节重复 `count` 次。期望输出只记摘要：`length`（字节数）与 `sha256_hex`（SHA-256 小写十六进制）。Go 测试按相同规则展开输入并算摘要后与 `expect` 比对。

#### 探针源码写法（固定习惯）

1. 单文件探针；文件内实现小写 `hex()`（与金样 `_hex` 规则一致）。
2. 用例表放在 `main` 前（名称、`input` 素材、调用的上游符号）。
3. 每条用例输出 `name`、`input`、`expect`；上游抛异常时 `expect` 为 `{"exception":"<what() 的字符串>"}`（与上游 `std::exception::what()` 一致，含中文则原样）。
4. stdout **仅**输出最终金样 JSON，日志打到 stderr。

#### 录制与提交顺序

```bash
tools/probes/record.sh <模块> <组>
```

模块名、组名只允许小写字母、数字、下划线，且必须以字母开头（与 `record.sh` 参数校验一致）。

审查用自测可覆盖输出路径（不写进仓库金样目录）：

```bash
ZLM_GOLDEN_OUT=tmp/my.json tools/probes/record.sh <模块> <组>
```

提交顺序：**先** `test:` 提交探针与金样，**再** `feat:` 提交 Go 实现（`AGENTS.md` 第 5 节）。

### 没有 Docker 时

克隆仓库后直接 `go test ./...` 即可；只有**重新生成**金样才需要 Docker builder。

## 上游门禁用例

```bash
tools/builder/build.sh ctest
ZLM_WRITE_BASELINE=1 tools/builder/build.sh ctest   # 刷新 docs/upstream-ctest-baseline.md
```

## 常见问题

| 现象 | 处理 |
|------|------|
| `compile` 很慢 | 首次冷构建实测：本机 CPU 与平台相同时约 3 分钟（arm64 原生、4 并行）；Apple 芯片上由 Docker 转译运行 amd64 约 15 分钟（期间机器还在跑别的任务）；再次 `compile` 是增量，约 1 秒。机器更慢或内存更小时会明显变长。 |
| OOM / 编译器被杀 | `ZLM_BUILD_JOBS=2 tools/builder/build.sh compile` |
| `run.sh` 卡住 | 可能在等别人 `compile` 释放独占锁，稍候。 |
| 想清空缓存 | **不要轻易清**；多卡共用 volume。确有需要：`ZLM_CLEAN_YES=1 tools/builder/build.sh clean` |

## 相关路径

- 镜像与脚本：`tools/builder/`
- 探针源码：`tools/probes/`
- 金样：`testdata/golden/`
- ctest 基线：`docs/upstream-ctest-baseline.md`