# Go-ZLM 扩展：通道流量累计查询

通过已有 API secret 或登录 Cookie 请求 `POST /index/api/getTrafficStats`。这是 Go-ZLM 自身扩展，官方 C++ 的兼容接口列表保持不变。

```json
{
  "code": 0,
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

- 以 `vhost/app/stream` 归集，统计真实推/拉连接，不统计内部转封装的重复副本。多个观看者分别累加。每连接独立原子计数；查询和关闭时归并，包处理不争用全局表锁。
- `inboundBytes` 是发布端/代理拉流方向的累计接收，`outboundBytes` 是观看方向的累计成功写出（WebRTC 为明文 RTP 经成功写入拦截器的字节）。单位字节；不是网卡/IP 层账单。RTMP、RTSP 在流鉴权成功后包含该方向控制和封装头；HTTP 直播与 HLS 统计响应体，WS 统计实际写入帧，GB RTP 统计输入 RTP 包（不含 TCP 长度头）；代理 TCP/UDP 统计实际读到的协议字节，HTTP 代理统计响应体。TLS 开销因计数点位置而异，不应据此计算运营商计费。
- 进程 epoch 改变后不能跟旧计数相减。相同流统计在活跃期及最后连接结束后保留 24 小时；最多保留 65,536 个已无连接的流，超过上限先淘汰最老的离线条目。淘汰后再出现使用新 generation，evictions 累加；活跃条目不被淘汰。采样不会重置计数。进程重启、停机期间、超期/超量淘汰可能存在覆盖缺口。
- 统计是按所列协议路径覆盖，不承诺所有协议、所有网卡数据完整；主动发送 RTP、组播播放、WebRTC 代理及对讲/房间、流名重写等未纳入。HLS 以实际文件/索引响应请求为连接，非 Cookie 观看者人数；activeSessions 不等于独立观看者数。
- 上层每 30 秒查询，按 epoch+generation 相同的累计差统计；首次消费以当前快照为基线，以防上层重启重复计量。跨小时把相邻累计差按时间区间分配，所以总量是累计计数差，但分桶是近似分布。
