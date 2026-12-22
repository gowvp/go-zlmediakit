# 配置键矩阵

本文件由 `go generate ./internal/config` 生成，键名与默认值来自官方版的真实导出（`testdata/golden/config/defaults.ini`），请勿手改前三列。
后两列由各功能卡在交付时补写；ZLM-5 收口时逐行核对，空行补卡。

| 键名 | 章节 | 默认值 | 负责这个键效果的卡 | 证明它生效的用例 |
| --- | --- | --- | --- | --- |
| `api.apiDebug` | api | 1 | ZLM-57 |  |
| `api.defaultSnap` | api | ./www/logo.png | ZLM-21 | `internal/webapi/snap_api_test.go:TestGetSnap_defaultFallback` |
| `api.downloadRoot` | api | ./www | ZLM-57 | `internal/webapi/webapi_test.go:TestDownloadFile` |
| `api.secret` | api | 035c73f7-bb6b-4889-a715-d9eb2d1925cc | ZLM-57 |  |
| `api.snapRoot` | api | ./www/snap/ | ZLM-21 | `conformance/snap_config_test.go:TestAPI_getSnap_customConfig` |
| `cluster.origin_url` | cluster |  | ZLM-7 | `internal/hook/media_test.go:TestClusterDisablesHooks` |
| `cluster.retry_count` | cluster | 3 | ZLM-7 | `internal/cluster/cluster_test.go:TestConcurrentMiss` |
| `cluster.timeout_sec` | cluster | 15 | ZLM-7 | `internal/cluster/cluster_test.go:TestConcurrentMiss` |
| `ffmpeg.bin` | ffmpeg | /usr/bin/ffmpeg | ZLM-21 | `conformance/snap_config_test.go:TestAPI_getSnap_missingBinary` |
| `ffmpeg.cmd` | ffmpeg | %s -re -i %s -c:a aac -strict -2 -ar 44100 -ab 48k -c:v libx264 -f flv %s | ZLM-10 |  |
| `ffmpeg.log` | ffmpeg | ./ffmpeg/ffmpeg.log | ZLM-21 | `conformance/snap_config_test.go:TestAPI_getSnap_logDisabled` |
| `ffmpeg.restart_sec` | ffmpeg | 0 | ZLM-10 |  |
| `ffmpeg.snap` | ffmpeg | %s -i %s -y -f mjpeg -frames:v 1 -an %s | ZLM-21 | `conformance/snap_config_test.go:TestAPI_getSnap_customConfig` |
| `general.broadcast_player_count_changed` | general | 0 | ZLM-50 |  |
| `general.check_nvidia_dev` | general | 1 | ZLM-21 |  |
| `general.enableVhost` | general | 0 | ZLM-51 | `internal/hls/recorder_test.go:TestRecorder_IndexPath` |
| `general.enable_ffmpeg_log` | general | 0 | ZLM-21 |  |
| `general.flowThreshold` | general | 1024 | ZLM-49 | `internal/hook/media_test.go:TestFlowThreshold` |
| `general.listen_ip` | general | :: | ZLM-63 | `internal/netx/layout_test.go:TestLayout_FromLoadedConfig` |
| `general.maxStreamWaitMS` | general | 15000 | ZLM-51 |  |
| `general.mediaServerId` | general | 启动时随机生成 16 位 | ZLM-67 |  |
| `general.mergeWriteMS` | general | 0 | ZLM-63、ZLM-152 | `conformance/rtmp_merge_write_test.go:TestRTMPMergeWrite`（RTMP 播放）、`conformance/rtsp_merge_write_test.go:TestRTSPMergeWrite`（RTSP 播放）、`conformance/rtsp_merge_udp_test.go:TestRTSPMergeUDP`、`TestRTSPMergeDemand`、`conformance/rtsp_merge_sources_test.go:TestRTSPMergeSources`、`conformance/rtsp_merge_rtcp_test.go:TestRTSPMergeRTCP`、`conformance/rtsp_merge_stall_test.go:TestRTSPMergeStall`、`conformance/rtsp_merge_replay_test.go:TestRTSPMergeReplay`、`conformance/rtsp_merge_clients_test.go:TestRTSPMergeClients` |
| `general.resetWhenRePlay` | general | 1 | ZLM-52 |  |
| `general.streamNoneReaderDelayMS` | general | 20000 | ZLM-50 | `internal/rtpserver/process_test.go:TestProcessNoneReaderClose` |
| `general.unready_frame_cache` | general | 100 | ZLM-52 |  |
| `general.wait_add_track_ms` | general | 3000 | ZLM-52 |  |
| `general.wait_audio_track_data_ms` | general | 1000 | ZLM-52 |  |
| `general.wait_track_ready_ms` | general | 10000 | ZLM-52 |  |
| `hls.broadcastRecordTs` | hls | 0 | ZLM-26 | `internal/hls/recorder_test.go:TestRecorder_RecordTs` |
| `hls.deleteDelaySec` | hls | 10 | ZLM-26 | `conformance/hls_test.go:TestHLS_streamClose` |
| `hls.fastRegister` | hls | 0 | ZLM-26 | `conformance/hls_test.go:TestHLS_segParams` |
| `hls.fileBufSize` | hls | 65536 | ZLM-26 |  |
| `hls.fmp4SegExt` | hls | .mp4 | ZLM-24 |  |
| `hls.programDateTime` | hls | 0 | ZLM-26 | `conformance/hls_test.go:TestHLS_programDateTime` |
| `hls.segDelay` | hls | 0 | ZLM-26 | `internal/hls/recorder_test.go:TestRecorder_SegDelayWritesBothIndexes` |
| `hls.segDur` | hls | 2 | ZLM-26 | `conformance/hls_test.go:TestHLS_segParams` |
| `hls.segKeep` | hls | 0 | ZLM-26 | `internal/hls/recorder_test.go:TestRecorder_SegKeep` |
| `hls.segNum` | hls | 3 | ZLM-26 | `internal/hls/recorder_test.go:TestRecorder_VODKeepsFiles` |
| `hls.segRetain` | hls | 5 | ZLM-26 | `conformance/hls_test.go:TestHLS_segParams` |
| `hook.alive_interval` | hook | 30.000000 | ZLM-56 | `internal/hook/hook_test.go:TestKeepalive` |
| `hook.enable` | hook | 0 | ZLM-56 | `internal/hook/hook_test.go:TestServerStarted` |
| `hook.on_flow_report` | hook |  | ZLM-49 |  |
| `hook.on_http_access` | hook |  | ZLM-59 | `internal/webapi/webapi_test.go:TestDownloadFileHook` |
| `hook.on_play` | hook |  | ZLM-49 |  |
| `hook.on_publish` | hook |  | ZLM-49 | `internal/hook/media_test.go:TestPublishRejectAndFailures` |
| `hook.on_record_mp4` | hook |  | ZLM-23 | `internal/hook/record_test.go:TestRecordMp4Body` |
| `hook.on_record_ts` | hook |  | ZLM-26 | `internal/hook/record_test.go:TestRecordTsBody` |
| `hook.on_rtp_server_timeout` | hook |  | ZLM-37 | `internal/hook/media_test.go:TestRtpServerTimeout` |
| `hook.on_rtsp_auth` | hook |  | ZLM-30 | `internal/hook/media_test.go:TestRtspRealmAndAuth` |
| `hook.on_rtsp_realm` | hook |  | ZLM-30 | `internal/hook/media_test.go:TestRtspRealmAndAuth` |
| `hook.on_send_rtp_stopped` | hook |  | ZLM-36 | `internal/hook/send_rtp_test.go:TestSendRtpStopped` |
| `hook.on_server_exited` | hook |  | ZLM-56 | `internal/hook/hook_test.go:TestServerExited` |
| `hook.on_server_keepalive` | hook |  | ZLM-56 | `internal/hook/hook_test.go:TestKeepalive` |
| `hook.on_server_started` | hook |  | ZLM-56 | `internal/hook/hook_test.go:TestServerStarted` |
| `hook.on_shell_login` | hook |  | ZLM-8 | `internal/hook/shell_test.go:TestShellLoginEnabled` |
| `hook.on_stream_changed` | hook |  | ZLM-49 |  |
| `hook.on_stream_none_reader` | hook |  | ZLM-49 |  |
| `hook.on_stream_not_found` | hook |  | ZLM-49 |  |
| `hook.retry` | hook | 1 | ZLM-56 | `internal/hook/hook_test.go:TestRetryRules` |
| `hook.retry_delay` | hook | 3.000000 | ZLM-56 |  |
| `hook.stream_changed_schemas` | hook | rtsp/rtmp/fmp4/ts/hls/hls.fmp4 | ZLM-49 | `internal/hook/media_test.go:TestStreamChangedBody` |
| `hook.timeoutSec` | hook | 10 | ZLM-56 | `internal/hook/media_test.go:TestPublishTimeout` |
| `http.allow_ip_range` | http | ::1,127.0.0.1,172.16.0.0-172.31.255.255,192.168.0.0-192.168.255.255,10.0.0.0-10.255.255.255 | ZLM-59 | `internal/httpfile/httpfile_test.go:TestConfigReload` |
| `http.allow_origins` | http | * | ZLM-59 | `internal/httpfile/httpfile_test.go:TestConfigReload` |
| `http.charSet` | http | utf-8 | ZLM-60 |  |
| `http.dirMenu` | http | 1 | ZLM-59 | `internal/httpfile/httpfile_test.go:TestFolderMenu` |
| `http.forbidCacheSuffix` | http |  | ZLM-59 |  |
| `http.forwarded_ip_header` | http |  | ZLM-59 | `internal/httpx/ip_test.go:TestPeerIPForwarded` |
| `http.keepAliveSecond` | http | 15 | ZLM-60 | `internal/httpx/server_test.go:TestConfigReloadAppliesToNewRequests` |
| `http.maxReqSize` | http | 40960 | ZLM-60 |  |
| `http.maxUploadSize` | http | 1073741824 | ZLM-60 |  |
| `http.notFound` | http | <html><head><title>404 Not Found</title></head><body bgcolor="white"><center><h1>您访问的资源不存在！</h1></center><hr><center>ZLMediaKit(git hash:874c96f/2026-12-16T11:25:49+08:00,branch:master,build time:2026-12-16T12:43:58)</center></body></html> | ZLM-60 |  |
| `http.port` | http | 80 | ZLM-60 | `internal/netx/layout_test.go:TestLayout_ZeroAndInvalidPorts` |
| `http.rootPath` | http | ./www | ZLM-59 | `internal/httpfile/httpfile_test.go:TestConfigReload` |
| `http.sendBufSize` | http | 65536 | ZLM-60 |  |
| `http.sslport` | http | 443 | ZLM-60 |  |
| `http.virtualPath` | http |  | ZLM-59 | `internal/httpfile/httpfile_test.go:TestVirtualPath` |
| `multicast.addrMax` | multicast | 239.255.255.255 | ZLM-7 | `conformance/multicast_test.go:TestMulticastSetup` |
| `multicast.addrMin` | multicast | 239.0.0.0 | ZLM-7 | `conformance/multicast_test.go:TestMulticastSetup` |
| `multicast.udpTTL` | multicast | 64 | ZLM-7 | `conformance/multicast_test.go:TestMulticastSetup` |
| `onvif.port` | onvif | 3702 | ZLM-67（只保留配置，功能不在范围内） |  |
| `protocol.add_mute_audio` | protocol | 1 | ZLM-50 |  |
| `protocol.auto_close` | protocol | 0 | ZLM-50 |  |
| `protocol.continue_push_ms` | protocol | 15000 | ZLM-50 |  |
| `protocol.enable_audio` | protocol | 1 | ZLM-50 |  |
| `protocol.enable_fmp4` | protocol | 1 | ZLM-50 |  |
| `protocol.enable_hls` | protocol | 1 | ZLM-50 | `conformance/hls_test.go:TestHLS_disabled` |
| `protocol.enable_hls_fmp4` | protocol | 0 | ZLM-50 |  |
| `protocol.enable_mp4` | protocol | 0 | ZLM-50 |  |
| `protocol.enable_rtmp` | protocol | 1 | ZLM-50 |  |
| `protocol.enable_rtsp` | protocol | 1 | ZLM-50 |  |
| `protocol.enable_ts` | protocol | 1 | ZLM-50 |  |
| `protocol.fmp4_demand` | protocol | 0 | ZLM-50 |  |
| `protocol.hls_demand` | protocol | 0 | ZLM-50 |  |
| `protocol.hls_save_path` | protocol | ./hls_root | ZLM-26 |  |
| `protocol.modify_stamp` | protocol | 2 | ZLM-50 |  |
| `protocol.mp4_as_player` | protocol | 0 | ZLM-50 |  |
| `protocol.mp4_max_second` | protocol | 3600 | ZLM-23 |  |
| `protocol.mp4_save_path` | protocol | ./mp4_root | ZLM-23 |  |
| `protocol.paced_sender_ms` | protocol | 0 | ZLM-50 |  |
| `protocol.rtmp_demand` | protocol | 0 | ZLM-50 |  |
| `protocol.rtsp_demand` | protocol | 0 | ZLM-50 |  |
| `protocol.ts_demand` | protocol | 0 | ZLM-50 |  |
| `python.plugin` | python |  | ZLM-67（只保留配置，功能不在范围内） |  |
| `record.appName` | record | record | ZLM-22 |  |
| `record.enableFmp4` | record | 0 | ZLM-25 |  |
| `record.fastStart` | record | 0 | ZLM-25 |  |
| `record.fileBufSize` | record | 65536 | ZLM-25 |  |
| `record.fileRepeat` | record | 0 | ZLM-22 |  |
| `record.sampleMS` | record | 500 | ZLM-22 |  |
| `rtc.bfilter` | rtc | 0 | ZLM-19 | `conformance/webrtc_bfilter_test.go:TestWebRTCBFilter` |
| `rtc.datachannel_echo` | rtc | 1 | ZLM-15 | `conformance/webrtc_room_test.go:TestRTCDataChannel` |
| `rtc.enableTurn` | rtc | 1 | ZLM-14 |  |
| `rtc.externIP` | rtc |  | ZLM-19 |  |
| `rtc.icePort` | rtc | 0 | ZLM-14 | `internal/netx/layout_test.go:TestLayout_FromLoadedConfig` |
| `rtc.icePwd` | rtc | ZLMediaKit | ZLM-14 | `conformance/webrtc_turn_test.go:TestWebRTCTURN` |
| `rtc.iceSessionTimeoutSec` | rtc | 60 | ZLM-14 |  |
| `rtc.iceTcpPort` | rtc | 0 | ZLM-14 |  |
| `rtc.iceTransportPolicy` | rtc | 0 | ZLM-14 |  |
| `rtc.iceUfrag` | rtc | ZLMediaKit | ZLM-14 | `conformance/webrtc_turn_test.go:TestWebRTCTURN` |
| `rtc.interfaces` | rtc |  | ZLM-19 |  |
| `rtc.jitterAudioMaxCache` | rtc | 10 | ZLM-16 |  |
| `rtc.jitterAudioMaxJump` | rtc | 5 | ZLM-16 |  |
| `rtc.jitterAudioMaxMS` | rtc | 300 | ZLM-16 |  |
| `rtc.maxRtpCacheMS` | rtc | 5000 | ZLM-16 |  |
| `rtc.maxRtpCacheSize` | rtc | 2048 | ZLM-16 |  |
| `rtc.max_bitrate` | rtc | 0 | ZLM-16 |  |
| `rtc.max_stun_retry` | rtc | 7 | ZLM-14 |  |
| `rtc.min_bitrate` | rtc | 0 | ZLM-16 |  |
| `rtc.nackAudioRtpSize` | rtc | 4 | ZLM-16 |  |
| `rtc.nackIntervalRatio` | rtc | 1.000000 | ZLM-16 |  |
| `rtc.nackMaxCount` | rtc | 15 | ZLM-16 |  |
| `rtc.nackMaxMS` | rtc | 3000 | ZLM-16 |  |
| `rtc.nackMaxSize` | rtc | 2048 | ZLM-16 |  |
| `rtc.nackRtpSize` | rtc | 8 | ZLM-16 |  |
| `rtc.port` | rtc | 8000 | ZLM-18 |  |
| `rtc.port_range` | rtc | 49152-65535 | ZLM-19 |  |
| `rtc.preferredCodecA` | rtc | PCMA,PCMU,opus,mpeg4-generic | ZLM-19 |  |
| `rtc.preferredCodecV` | rtc | H264,H265,AV1,VP9,VP8 | ZLM-19 |  |
| `rtc.preferred_tcp` | rtc | 0 | ZLM-14 |  |
| `rtc.rembBitRate` | rtc | 0 | ZLM-16 |  |
| `rtc.signalingPort` | rtc | 0 | ZLM-15 | `internal/netx/layout_test.go:TestLayout_FromLoadedConfig` |
| `rtc.signalingSslPort` | rtc | 0 | ZLM-15 |  |
| `rtc.start_bitrate` | rtc | 0 | ZLM-16 |  |
| `rtc.tcpPort` | rtc | 8000 | ZLM-14 |  |
| `rtc.timeoutSec` | rtc | 15 | ZLM-18 | `conformance/webrtc_media_test.go:TestWebRTCTimeout` |
| `rtmp.directProxy` | rtmp | 1 | ZLM-45 |  |
| `rtmp.enhanced` | rtmp | 1 | ZLM-46 |  |
| `rtmp.handshakeSecond` | rtmp | 15 | ZLM-45 |  |
| `rtmp.keepAliveSecond` | rtmp | 15 | ZLM-45 |  |
| `rtmp.port` | rtmp | 1935 | ZLM-45 |  |
| `rtmp.sslport` | rtmp | 19350 | ZLM-45 |  |
| `rtp.audioMtuSize` | rtp | 600 | ZLM-33 |  |
| `rtp.h264_stap_a` | rtp | 1 | ZLM-33 |  |
| `rtp.lowLatency` | rtp | 0 | ZLM-33 |  |
| `rtp.rtpMaxSize` | rtp | 10 | ZLM-34 |  |
| `rtp.videoMtuSize` | rtp | 1400 | ZLM-33 |  |
| `rtp_proxy.dumpDir` | rtp_proxy |  | ZLM-37 | `internal/rtpserver/process_test.go:TestProcessDumpFiles` |
| `rtp_proxy.gop_cache` | rtp_proxy | 1 | ZLM-37 |  |
| `rtp_proxy.h264_pt` | rtp_proxy | 98 | ZLM-37 |  |
| `rtp_proxy.h265_pt` | rtp_proxy | 99 | ZLM-37 |  |
| `rtp_proxy.merge_frame` | rtp_proxy | 1 | ZLM-37 |  |
| `rtp_proxy.opus_pt` | rtp_proxy | 100 | ZLM-37 |  |
| `rtp_proxy.port` | rtp_proxy | 10000 | ZLM-37 |  |
| `rtp_proxy.port_range` | rtp_proxy | 30000-35000 | ZLM-37 |  |
| `rtp_proxy.ps_pt` | rtp_proxy | 96 | ZLM-37 |  |
| `rtp_proxy.rtp_g711_dur_ms` | rtp_proxy | 100 | ZLM-36 |  |
| `rtp_proxy.timeoutSec` | rtp_proxy | 15 | ZLM-37 | `conformance/rtp_server_test.go:TestRTP_timeoutHook` |
| `rtp_proxy.udp_recv_socket_buffer` | rtp_proxy | 4194304 | ZLM-37 |  |
| `rtsp.authBasic` | rtsp | 0 | ZLM-30 |  |
| `rtsp.directProxy` | rtsp | 1 | ZLM-139 | `conformance/rtsp_proxy_direct_real_test.go:TestRTSPProxyDirectSource` |
| `rtsp.handshakeSecond` | rtsp | 15 | ZLM-31 |  |
| `rtsp.keepAliveSecond` | rtsp | 15 | ZLM-31 |  |
| `rtsp.lowLatency` | rtsp | 0 | ZLM-31、ZLM-152 | `conformance/rtsp_merge_write_test.go:TestRTSPMergeWrite/lowLatency` |
| `rtsp.port` | rtsp | 554 | ZLM-31 |  |
| `rtsp.rtpTransportType` | rtsp | -1 | ZLM-31 |  |
| `rtsp.sslport` | rtsp | 332 | ZLM-31 | `internal/netx/layout_test.go:TestLayout_FromLoadedConfig` |
| `shell.maxReqSize` | shell | 1024 | ZLM-8 | `conformance/shell_test.go:TestShell_requestLimitReload` |
| `shell.port` | shell | 9000 | ZLM-8 |  |
| `srt.latencyMul` | srt | 4 | ZLM-67（只保留配置，功能不在范围内） |  |
| `srt.passPhrase` | srt |  | ZLM-67（只保留配置，功能不在范围内） |  |
| `srt.pktBufSize` | srt | 8192 | ZLM-67（只保留配置，功能不在范围内） |  |
| `srt.port` | srt | 9000 | ZLM-67（只保留配置，功能不在范围内） |  |
| `srt.timeoutSec` | srt | 5 | ZLM-67（只保留配置，功能不在范围内） |  |
