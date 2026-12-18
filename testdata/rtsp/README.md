# RTSP 对照测试样本

## SDP 样本（`sdp/*.sdp`）

一个文件一个样本，文件名就是用例名。`conformance/rtsp_sdp_test.go` 把每个样本用 ANNOUNCE 推给服务端，
SETUP、RECORD、发一个探测 RTP 包后，用 `getMediaInfo` 读出服务端解析出的轨道，官方版的观察结果存在
`testdata/golden/rtsp/sdp/<名字>.json`；`internal/rtsp` 的单元测试用同一批样本和金样检查 Go 版的 SDP 解析。

| 前缀 | 来源 |
|------|------|
| `ffmpeg_*` | 用本机 ffmpeg 生成：`ffmpeg -f lavfi -i testsrc=size=320x240:rate=15 -t 0.2 -c:v <编码> -pix_fmt yuv420p -f rtp rtp://127.0.0.1:59999 -sdp_file x.sdp`（音频用 `sine`）；`_gh` 结尾的加了 `-flags +global_header`，这时 SDP 才带 `sprop-parameter-sets`、`config` 等参数集（ffmpeg 的 RTSP 推流走的是这种形态）。行尾统一成 CRLF。 |
| `zlm_*` | 官方版自己输出的 SDP：ffmpeg 推 RTMP 给官方版，再对它的 RTSP 地址发 DESCRIBE 取回的正文。 |
| `vendor_*` | **按厂商形态手工构造**（海康、大华、Axis、宇视）。没有真实设备可取，行的写法、顺序、属性（`a=x-dimensions`、`a=Media_header`、`vnd.onvif.metadata` 的 `m=application` 等）照这些设备常见的输出写，参数集用 ffmpeg 生成的真实 SPS/PPS、VPS。 |
| `struct_*`、`static_*`、`codec_*` | 手工构造，覆盖轨道排列、静态负载类型（没有 rtpmap）、各种编码名的 SDP 写法。 |
| `bad_*` | 手工构造的畸形输入：缺行、非法数字、超长、乱码、被截断等。 |

被排除的样本：`bad_aac_config_not_hex`（`config=zzzz`）。官方版对它的结果每次运行不同（十六进制解析失败后用了没初始化的值，
5 次里 1 次 ANNOUNCE 成功、4 次连接被断开），没有可复现的金样，所以不放进来。

## 分帧用例（`framing/*.json`）

一个文件一个用例，文件名就是用例名。格式：`setup`（是否先 ANNOUNCE、SETUP 到能收 `$` 交织帧）、`chunks`（依次写入的数据块，每块是若干段 `{"s": 文本, "n": 重复次数}`，文本里每个字符按 Latin-1 转成一个字节）、`note`。
`conformance/rtsp_framing_test.go` 把它们写给官方版，记录响应序列和连接是否被关，存成 `testdata/golden/rtsp/framing/<名字>.json`；`internal/rtsp` 的单元测试用同一批用例检查 Go 版分帧器。
用例按主题分组：粘包与半包（`coalesced_*`、`split_*`、`second_request_split`）、结尾与行尾写法（`lf_*`、`leading_*`、`only_terminator`）、请求行与头格式（`no_version`、`header_*`、`cseq_*`、`url_*`）、正文（`body_*`、`content_length_*`）、大小与缓存上限（`header_value_*`、`many_headers_300`、`unterminated_*`）、交织帧（`dollar_*`）、握手前后对垃圾数据的处理（`junk_*`、`unknown_method_*`）。

## 注意

- 官方版默认会给只有视频的流补一路静音 AAC 音轨，那是复用器的行为，不是 SDP 解析的结果，所以对照时把 `protocol.add_mute_audio` 设为 0。
- 流登记要等第一个 RTP 包到达，所以测试发了一个只有 RTP 头加 1 字节的探测包；包里的数据解不出帧，只用于触发登记。
