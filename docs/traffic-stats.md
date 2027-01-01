# Go-ZLM 扩展：通道流量累计查询

## 启用与关闭

扩展默认关闭；默认 config.ini 和已有接口不增加任何必填项，也不修改原有 on_flow_report。仅在 Hook 总开关开启、下列回调地址有效时启动统计。配置可直接写入 ini：

```ini
[hook]
enable=1
on_traffic_stats=http://127.0.0.1:8080/index/hook/on_traffic_stats
traffic_interval=30
```

也可使用原接口 `setServerConfig` 提交 `hook.on_traffic_stats` 和可选 `hook.traffic_interval`，未显式配置时不出现在官方默认配置键集合。关闭 Hook 或清空地址立即关闭统计；启动、地址变化、关闭后再开启均使用新的 epoch。周期改动保留原 epoch。周期默认 30 秒，限制 1～3600 秒。只统计开启后建立的媒体会话，既有连接不会向前补算，断开重连后纳入统计。

关闭时不创建 Tracker、连接计数器和回调 goroutine，也不会定时扫描流表。启用时只在连接注册、销毁和低频查询/上报时使用表锁；字节增加使用当前连接计数，旧 HTTP/WS 等未启用时不绑定额外写入回调。

## 查询

通过已有 API secret 或登录 Cookie 请求 `POST /index/api/getTrafficStats`。这是 Go-ZLM 自身扩展，官方 C++ 的兼容接口列表保持不变。

```json
{
  "code": 0,
  "enabled": true,
  "epoch": "process-unique-identifier",
  "sampledAt": 1798797600000,
  "retentionSeconds": 86400,
  "coverage": {
    "protocols": ["rtmp", "rtsp-unicast", "gb-rtp", "http-live", "webrtc", "hls", "rtsp-proxy-tcp", "rtsp-proxy-udp", "rtmp-proxy", "http-proxy"],
    "unsupported": ["webrtc-proxy", "rtsp-proxy-multicast", "rtp-sender", "multicast", "webrtc-talk-room", "stream-remap"],
    "evictions": 0
  },
  "data": [
    {
      "vhost": "__defaultVhost__",
      "app": "rtp",
      "stream": "camera1",
      "generation": "1",
      "createdAt": 1798797500000,
      "updatedAt": 1798797600000,
      "inboundBytes": 120000,
      "outboundBytes": 240000,
      "activeSessions": 3
    }
  ]
}
```

- 以 `vhost/app/stream` 归集，统计真实媒体推/拉连接，不统计 SIP 国标信令、内部转封装的重复副本。多个观看者分别累加。每连接独立原子计数；查询和关闭时归并，包处理不争用全局表锁。
- `inboundBytes` 是发布端/代理拉流方向的累计接收，`outboundBytes` 是观看方向的累计成功写出（WebRTC 为明文 RTP 经成功写入拦截器的字节）。单位字节；不是网卡/IP 层账单。RTMP、RTSP 在流鉴权成功后包含该方向控制和封装头；HTTP 直播与 HLS 统计响应体，WS 统计实际写入帧，GB RTP 统计输入 RTP 包（不含 TCP 长度头）；代理 TCP/UDP 统计实际读到的协议字节，HTTP 代理统计响应体。TLS 开销因计数点位置而异，不应据此计算运营商计费。
- 统计周期 epoch 改变后不能跟旧计数相减。最后一个连接结束时，保留待发送的最终累计值；成功回调后只清除仍闲置且未变化的同代记录。再次连接产生新 generation，仍在使用的流不被清除。未确认闲置流最多保留 24 小时及 65,536 个条目，超过上限先淘汰最老的离线条目，evictions 累加；成功确认的清理不增加 evictions。采样与 GET 不重置或删除累计计数。进程重启、停机期间、超期/超量淘汰可能存在覆盖缺口。
- 统计是按所列协议路径覆盖，不承诺所有协议、所有网卡数据完整；主动发送 RTP、组播播放、WebRTC 代理及对讲/房间、流名重写等未纳入。HLS 以实际文件/索引响应请求为连接，非 Cookie 观看者人数；activeSessions 不等于独立观看者数。
- 查询用于观察当前待统计流；它不是回执，实时采集以新回调为准。按 epoch+generation 相同的累计差统计，首次收到已知新 epoch 或新 generation 的累计值从零计算，以免遗漏在首次回调前就结束的短流。消费者中途启动并接入未知既有周期时，以查询建立基线；仅使用内存水位无法保证消费者进程重启期间严格不重计/漏计。跨小时把相邻累计差按时间区间分配，所以总量是累计统计，分桶是近似分布。

关闭时，新查询仍鉴权，返回 `code:0, enabled:false, epoch:"", sampledAt:0, data:[]`，绝不是全通道零流量。上层不要将关闭状态当成一次有效的零值采样。

## 批量回调

启用后由单个低频后台协程 POST 与查询相同的累计快照（另带 `mediaServerId`、独立递增的 `hook_index`、`freshEpoch`，不含响应的 `code`）。只在统计累计字节、生命周期或活跃会话发生变化时上报；空闲无变化跳过。接收端回复 HTTP 200 和 `{"code":0}`。网络错误按既有 Hook 的超时及重试配置执行，同一回调重试保持 epoch、sampledAt、generation 及累计数据，hook_index 每次发送不同；不要用 hook_index 作为计费幂等键。新 epoch 第一次真实数据未获成功回执时，`freshEpoch:true` 保持不变；确认后返回 false。同 epoch 重复收到 true 不应清空已经处理的水位。间隔变更不会产生新 epoch。回调最终失败后下一个周期仍从未确认的累计值向前推进，不因失败丢弃累计数据，也不并发积压回调；失败日志限频每分钟一次。最后一个连接结束后，待最终累计被成功确认并确认该流仍无连接、generation 与内部生命周期未发生变化时回收其条目。统计关闭/进程退出后未确认数据不能保证投递，客户端应处理 epoch 切换与有界保留窗口。

建议接收端以 mediaServerId、epoch、vhost/app/stream、generation 为累积键，对已知新 generation 从零开始，随后按单调增加的累计值求差；重复回调及迟到的旧 generation 不能重复入账。generation 是同一 epoch 内单调递增的十进制字符串。热切换回调地址会重置统计周期，避免把旧地址的会话数据转发给另一个目标。旧版 `getMediaList`、`getAllSession`、`on_flow_report` 等接口不改变，`getApiList` 依照官方固定列表，新增扩展路径不加入官方接口集合。

已有老 Hook 的总字节和阈值报告口径保留；它多为会话收发混合、读入/计划发送字节或断开时才读取，不能直接当做实时按通道实际写出量。本扩展复用它的网络收发位置，但只在开启时维护额外方向累计。
