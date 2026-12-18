# 配置键矩阵

本文件由 `go generate ./internal/config` 生成，键名与默认值来自官方版的真实导出（`testdata/golden/config/defaults.ini`），请勿手改前三列。
后两列由各功能卡在交付时补写；ZLM-5 收口时逐行核对，空行补卡。

| 键名 | 章节 | 默认值 | 负责这个键效果的卡 | 证明它生效的用例 |
| --- | --- | --- | --- | --- |
| `api.apiDebug` | api | 1 |  |  |
| `api.defaultSnap` | api | ./www/logo.png |  |  |
| `api.downloadRoot` | api | ./www |  |  |
| `api.secret` | api | 035c73f7-bb6b-4889-a715-d9eb2d1925cc |  |  |
| `api.snapRoot` | api | ./www/snap/ |  |  |
| `cluster.origin_url` | cluster |  |  |  |
| `cluster.retry_count` | cluster | 3 |  |  |
| `cluster.timeout_sec` | cluster | 15 |  |  |
| `ffmpeg.bin` | ffmpeg | /usr/bin/ffmpeg |  |  |
| `ffmpeg.cmd` | ffmpeg | %s -re -i %s -c:a aac -strict -2 -ar 44100 -ab 48k -c:v libx264 -f flv %s |  |  |
| `ffmpeg.log` | ffmpeg | ./ffmpeg/ffmpeg.log |  |  |
| `ffmpeg.restart_sec` | ffmpeg | 0 |  |  |
| `ffmpeg.snap` | ffmpeg | %s -i %s -y -f mjpeg -frames:v 1 -an %s |  |  |
| `general.broadcast_player_count_changed` | general | 0 |  |  |
| `general.check_nvidia_dev` | general | 1 |  |  |
| `general.enableVhost` | general | 0 |  |  |
| `general.enable_ffmpeg_log` | general | 0 |  |  |
| `general.flowThreshold` | general | 1024 |  |  |
| `general.listen_ip` | general | :: |  |  |
| `general.maxStreamWaitMS` | general | 15000 |  |  |
| `general.mediaServerId` | general | 启动时随机生成 16 位 |  |  |
| `general.mergeWriteMS` | general | 0 |  |  |
| `general.resetWhenRePlay` | general | 1 |  |  |
| `general.streamNoneReaderDelayMS` | general | 20000 |  |  |
| `general.unready_frame_cache` | general | 100 |  |  |
| `general.wait_add_track_ms` | general | 3000 |  |  |
| `general.wait_audio_track_data_ms` | general | 1000 |  |  |
| `general.wait_track_ready_ms` | general | 10000 |  |  |
| `hls.broadcastRecordTs` | hls | 0 |  |  |
| `hls.deleteDelaySec` | hls | 10 |  |  |
| `hls.fastRegister` | hls | 0 |  |  |
| `hls.fileBufSize` | hls | 65536 |  |  |
| `hls.fmp4SegExt` | hls | .mp4 |  |  |
| `hls.programDateTime` | hls | 0 |  |  |
| `hls.segDelay` | hls | 0 |  |  |
| `hls.segDur` | hls | 2 |  |  |
| `hls.segKeep` | hls | 0 |  |  |
| `hls.segNum` | hls | 3 |  |  |
| `hls.segRetain` | hls | 5 |  |  |
| `hook.alive_interval` | hook | 30.000000 |  |  |
| `hook.enable` | hook | 0 |  |  |
| `hook.on_flow_report` | hook |  |  |  |
| `hook.on_http_access` | hook |  |  |  |
| `hook.on_play` | hook |  |  |  |
| `hook.on_publish` | hook |  |  |  |
| `hook.on_record_mp4` | hook |  |  |  |
| `hook.on_record_ts` | hook |  |  |  |
| `hook.on_rtp_server_timeout` | hook |  |  |  |
| `hook.on_rtsp_auth` | hook |  |  |  |
| `hook.on_rtsp_realm` | hook |  |  |  |
| `hook.on_send_rtp_stopped` | hook |  |  |  |
| `hook.on_server_exited` | hook |  |  |  |
| `hook.on_server_keepalive` | hook |  |  |  |
| `hook.on_server_started` | hook |  |  |  |
| `hook.on_shell_login` | hook |  |  |  |
| `hook.on_stream_changed` | hook |  |  |  |
| `hook.on_stream_none_reader` | hook |  |  |  |
| `hook.on_stream_not_found` | hook |  |  |  |
| `hook.retry` | hook | 1 |  |  |
| `hook.retry_delay` | hook | 3.000000 |  |  |
| `hook.stream_changed_schemas` | hook | rtsp/rtmp/fmp4/ts/hls/hls.fmp4 |  |  |
| `hook.timeoutSec` | hook | 10 |  |  |
| `http.allow_ip_range` | http | ::1,127.0.0.1,172.16.0.0-172.31.255.255,192.168.0.0-192.168.255.255,10.0.0.0-10.255.255.255 |  |  |
| `http.allow_origins` | http | * |  |  |
| `http.charSet` | http | utf-8 |  |  |
| `http.dirMenu` | http | 1 |  |  |
| `http.forbidCacheSuffix` | http |  |  |  |
| `http.forwarded_ip_header` | http |  |  |  |
| `http.keepAliveSecond` | http | 15 |  |  |
| `http.maxReqSize` | http | 40960 |  |  |
| `http.maxUploadSize` | http | 1073741824 |  |  |
| `http.notFound` | http | <html><head><title>404 Not Found</title></head><body bgcolor="white"><center><h1>您访问的资源不存在！</h1></center><hr><center>ZLMediaKit(git hash:874c96f/2026-12-16T11:25:49+08:00,branch:master,build time:2026-12-16T12:43:58)</center></body></html> |  |  |
| `http.port` | http | 80 |  |  |
| `http.rootPath` | http | ./www |  |  |
| `http.sendBufSize` | http | 65536 |  |  |
| `http.sslport` | http | 443 |  |  |
| `http.virtualPath` | http |  |  |  |
| `multicast.addrMax` | multicast | 239.255.255.255 |  |  |
| `multicast.addrMin` | multicast | 239.0.0.0 |  |  |
| `multicast.udpTTL` | multicast | 64 |  |  |
| `onvif.port` | onvif | 3702 |  |  |
| `protocol.add_mute_audio` | protocol | 1 |  |  |
| `protocol.auto_close` | protocol | 0 |  |  |
| `protocol.continue_push_ms` | protocol | 15000 |  |  |
| `protocol.enable_audio` | protocol | 1 |  |  |
| `protocol.enable_fmp4` | protocol | 1 |  |  |
| `protocol.enable_hls` | protocol | 1 |  |  |
| `protocol.enable_hls_fmp4` | protocol | 0 |  |  |
| `protocol.enable_mp4` | protocol | 0 |  |  |
| `protocol.enable_rtmp` | protocol | 1 |  |  |
| `protocol.enable_rtsp` | protocol | 1 |  |  |
| `protocol.enable_ts` | protocol | 1 |  |  |
| `protocol.fmp4_demand` | protocol | 0 |  |  |
| `protocol.hls_demand` | protocol | 0 |  |  |
| `protocol.hls_save_path` | protocol | ./hls_root |  |  |
| `protocol.modify_stamp` | protocol | 2 |  |  |
| `protocol.mp4_as_player` | protocol | 0 |  |  |
| `protocol.mp4_max_second` | protocol | 3600 |  |  |
| `protocol.mp4_save_path` | protocol | ./mp4_root |  |  |
| `protocol.paced_sender_ms` | protocol | 0 |  |  |
| `protocol.rtmp_demand` | protocol | 0 |  |  |
| `protocol.rtsp_demand` | protocol | 0 |  |  |
| `protocol.ts_demand` | protocol | 0 |  |  |
| `python.plugin` | python |  |  |  |
| `record.appName` | record | record |  |  |
| `record.enableFmp4` | record | 0 |  |  |
| `record.fastStart` | record | 0 |  |  |
| `record.fileBufSize` | record | 65536 |  |  |
| `record.fileRepeat` | record | 0 |  |  |
| `record.sampleMS` | record | 500 |  |  |
| `rtc.bfilter` | rtc | 0 |  |  |
| `rtc.datachannel_echo` | rtc | 1 |  |  |
| `rtc.enableTurn` | rtc | 1 |  |  |
| `rtc.externIP` | rtc |  |  |  |
| `rtc.icePort` | rtc | 0 |  |  |
| `rtc.icePwd` | rtc | ZLMediaKit |  |  |
| `rtc.iceSessionTimeoutSec` | rtc | 60 |  |  |
| `rtc.iceTcpPort` | rtc | 0 |  |  |
| `rtc.iceTransportPolicy` | rtc | 0 |  |  |
| `rtc.iceUfrag` | rtc | ZLMediaKit |  |  |
| `rtc.interfaces` | rtc |  |  |  |
| `rtc.jitterAudioMaxCache` | rtc | 10 |  |  |
| `rtc.jitterAudioMaxJump` | rtc | 5 |  |  |
| `rtc.jitterAudioMaxMS` | rtc | 300 |  |  |
| `rtc.maxRtpCacheMS` | rtc | 5000 |  |  |
| `rtc.maxRtpCacheSize` | rtc | 2048 |  |  |
| `rtc.max_bitrate` | rtc | 0 |  |  |
| `rtc.max_stun_retry` | rtc | 7 |  |  |
| `rtc.min_bitrate` | rtc | 0 |  |  |
| `rtc.nackAudioRtpSize` | rtc | 4 |  |  |
| `rtc.nackIntervalRatio` | rtc | 1.000000 |  |  |
| `rtc.nackMaxCount` | rtc | 15 |  |  |
| `rtc.nackMaxMS` | rtc | 3000 |  |  |
| `rtc.nackMaxSize` | rtc | 2048 |  |  |
| `rtc.nackRtpSize` | rtc | 8 |  |  |
| `rtc.port` | rtc | 8000 |  |  |
| `rtc.port_range` | rtc | 49152-65535 |  |  |
| `rtc.preferredCodecA` | rtc | PCMA,PCMU,opus,mpeg4-generic |  |  |
| `rtc.preferredCodecV` | rtc | H264,H265,AV1,VP9,VP8 |  |  |
| `rtc.preferred_tcp` | rtc | 0 |  |  |
| `rtc.rembBitRate` | rtc | 0 |  |  |
| `rtc.signalingPort` | rtc | 0 |  |  |
| `rtc.signalingSslPort` | rtc | 0 |  |  |
| `rtc.start_bitrate` | rtc | 0 |  |  |
| `rtc.tcpPort` | rtc | 8000 |  |  |
| `rtc.timeoutSec` | rtc | 15 |  |  |
| `rtmp.directProxy` | rtmp | 1 |  |  |
| `rtmp.enhanced` | rtmp | 1 |  |  |
| `rtmp.handshakeSecond` | rtmp | 15 |  |  |
| `rtmp.keepAliveSecond` | rtmp | 15 |  |  |
| `rtmp.port` | rtmp | 1935 |  |  |
| `rtmp.sslport` | rtmp | 19350 |  |  |
| `rtp.audioMtuSize` | rtp | 600 |  |  |
| `rtp.h264_stap_a` | rtp | 1 |  |  |
| `rtp.lowLatency` | rtp | 0 |  |  |
| `rtp.rtpMaxSize` | rtp | 10 |  |  |
| `rtp.videoMtuSize` | rtp | 1400 |  |  |
| `rtp_proxy.dumpDir` | rtp_proxy |  |  |  |
| `rtp_proxy.gop_cache` | rtp_proxy | 1 |  |  |
| `rtp_proxy.h264_pt` | rtp_proxy | 98 |  |  |
| `rtp_proxy.h265_pt` | rtp_proxy | 99 |  |  |
| `rtp_proxy.merge_frame` | rtp_proxy | 1 |  |  |
| `rtp_proxy.opus_pt` | rtp_proxy | 100 |  |  |
| `rtp_proxy.port` | rtp_proxy | 10000 |  |  |
| `rtp_proxy.port_range` | rtp_proxy | 30000-35000 |  |  |
| `rtp_proxy.ps_pt` | rtp_proxy | 96 |  |  |
| `rtp_proxy.rtp_g711_dur_ms` | rtp_proxy | 100 |  |  |
| `rtp_proxy.timeoutSec` | rtp_proxy | 15 |  |  |
| `rtp_proxy.udp_recv_socket_buffer` | rtp_proxy | 4194304 |  |  |
| `rtsp.authBasic` | rtsp | 0 |  |  |
| `rtsp.directProxy` | rtsp | 1 |  |  |
| `rtsp.handshakeSecond` | rtsp | 15 |  |  |
| `rtsp.keepAliveSecond` | rtsp | 15 |  |  |
| `rtsp.lowLatency` | rtsp | 0 |  |  |
| `rtsp.port` | rtsp | 554 |  |  |
| `rtsp.rtpTransportType` | rtsp | -1 |  |  |
| `rtsp.sslport` | rtsp | 332 |  |  |
| `shell.maxReqSize` | shell | 1024 |  |  |
| `shell.port` | shell | 9000 |  |  |
| `srt.latencyMul` | srt | 4 |  |  |
| `srt.passPhrase` | srt |  |  |  |
| `srt.pktBufSize` | srt | 8192 |  |  |
| `srt.port` | srt | 9000 |  |  |
| `srt.timeoutSec` | srt | 5 |  |  |
