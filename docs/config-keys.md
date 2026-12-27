# 配置键矩阵

本文件由 `go generate ./internal/config` 生成，键名与默认值来自官方版的真实导出（`testdata/golden/config/defaults.ini`），请勿手改前三列。
后两列由各功能卡在交付时补写。测试引用包含早期的配置读取和布局检查，请结合[逐键复验记录](config-effects.md)判断实际生效范围。

| 键名 | 章节 | 默认值 | 负责这个键效果的卡 | 证明它生效的用例 |
| --- | --- | --- | --- | --- |
| `api.apiDebug` | api | 1 | ZLM-57 |  |
| `api.defaultSnap` | api | ./www/logo.png | ZLM-21 | `internal/webapi/snap_api_test.go:TestGetSnap_defaultFallback` |
| `api.downloadRoot` | api | ./www | ZLM-57 | `internal/webapi/webapi_test.go:TestDownloadFile` |
| `api.secret` | api | 035c73f7-bb6b-4889-a715-d9eb2d1925cc | ZLM-57 | `conformance/config_effects_test.go:TestConfigEffectsHTTP` |
| `api.snapRoot` | api | ./www/snap/ | ZLM-21 | `conformance/snap_config_test.go:TestAPI_getSnap_customConfig` |
| `cluster.origin_url` | cluster |  | ZLM-7 | `conformance/rtmp_traffic_test.go:TestRTMPClusterNone` |
| `cluster.retry_count` | cluster | 3 | ZLM-7 | `internal/app/config_origin_test.go:TestConfigOriginRetries` |
| `cluster.timeout_sec` | cluster | 15 | ZLM-7 | `internal/app/config_origin_test.go:TestConfigOriginTimeout` |
| `ffmpeg.bin` | ffmpeg | /usr/bin/ffmpeg | ZLM-21 | `conformance/snap_config_test.go:TestAPI_getSnap_missingBinary` |
| `ffmpeg.cmd` | ffmpeg | %s -re -i %s -c:a aac -strict -2 -ar 44100 -ab 48k -c:v libx264 -f flv %s | ZLM-10 | `internal/ffmpeg/concurrent_test.go:TestSourceRestart` |
| `ffmpeg.log` | ffmpeg | ./ffmpeg/ffmpeg.log | ZLM-21 | `conformance/snap_config_test.go:TestAPI_getSnap_logDisabled` |
| `ffmpeg.restart_sec` | ffmpeg | 0 | ZLM-10 | `internal/ffmpeg/concurrent_test.go:TestSourceRestart` |
| `ffmpeg.snap` | ffmpeg | %s -i %s -y -f mjpeg -frames:v 1 -an %s | ZLM-21 | `conformance/snap_config_test.go:TestAPI_getSnap_customConfig` |
| `general.broadcast_player_count_changed` | general | 0 | ZLM-50 | `internal/rtpserver/config_lifecycle_test.go:TestConfigReaderEvent` |
| `general.check_nvidia_dev` | general | 1 | ZLM-21 |  |
| `general.enableVhost` | general | 0 | ZLM-51 | `conformance/static_test.go:TestStatic_enableVhost` |
| `general.enable_ffmpeg_log` | general | 0 | ZLM-21 |  |
| `general.flowThreshold` | general | 1024 | ZLM-49 | `conformance/rtmp_runtime_test.go:TestRTMP_hotFlow` |
| `general.listen_ip` | general | :: | ZLM-63 | `internal/app/config_ports_test.go:TestConfigListenIP` |
| `general.maxStreamWaitMS` | general | 15000 | ZLM-51 | `conformance/config_hook_effects_test.go:TestConfigEffectsHooks` |
| `general.mediaServerId` | general | 启动时随机生成 16 位 | ZLM-67 | `conformance/config_hook_effects_test.go:TestConfigEffectsHooks` |
| `general.mergeWriteMS` | general | 0 | ZLM-63、ZLM-152 | `conformance/rtmp_merge_write_test.go:TestRTMPMergeWrite` |
| `general.resetWhenRePlay` | general | 1 | ZLM-52 |  |
| `general.streamNoneReaderDelayMS` | general | 20000 | ZLM-50 | `internal/rtpserver/process_test.go:TestProcessNoneReaderClose` |
| `general.unready_frame_cache` | general | 100 | ZLM-52 | `internal/rtpserver/config_lifecycle_test.go:TestConfigUnreadyFrames` |
| `general.wait_add_track_ms` | general | 3000 | ZLM-52 | `internal/rtpserver/config_lifecycle_test.go:TestConfigTrackWait` |
| `general.wait_audio_track_data_ms` | general | 1000 | ZLM-52 | `internal/rtpserver/config_lifecycle_test.go:TestConfigTrackWait` |
| `general.wait_track_ready_ms` | general | 10000 | ZLM-52 | `internal/rtpserver/config_lifecycle_test.go:TestConfigTrackWait` |
| `hls.broadcastRecordTs` | hls | 0 | ZLM-26 | `internal/hls/recorder_test.go:TestRecorder_RecordTs` |
| `hls.deleteDelaySec` | hls | 10 | ZLM-26 | `conformance/hls_test.go:TestHLS_streamClose` |
| `hls.fastRegister` | hls | 0 | ZLM-26 | `conformance/hls_test.go:TestHLS_segParams` |
| `hls.fileBufSize` | hls | 65536 | ZLM-26 | `internal/hls/config_effects_test.go:TestConfigSegmentBuffer` |
| `hls.fmp4SegExt` | hls | .mp4 | ZLM-24 | `internal/hls/dash_test.go:TestDASHExt` |
| `hls.programDateTime` | hls | 0 | ZLM-26 | `conformance/hls_test.go:TestHLS_programDateTime` |
| `hls.segDelay` | hls | 0 | ZLM-26 | `internal/hls/recorder_test.go:TestRecorder_SegDelayWritesBothIndexes` |
| `hls.segDur` | hls | 2 | ZLM-26 | `conformance/hls_test.go:TestHLS_segParams` |
| `hls.segKeep` | hls | 0 | ZLM-26 | `internal/hls/recorder_test.go:TestRecorder_SegKeep` |
| `hls.segNum` | hls | 3 | ZLM-26 | `conformance/hls_test.go:TestHLS_segParams` |
| `hls.segRetain` | hls | 5 | ZLM-26 | `conformance/hls_test.go:TestHLS_segParams` |
| `hook.alive_interval` | hook | 30.000000 | ZLM-56 | `internal/hook/hook_test.go:TestKeepalive` |
| `hook.enable` | hook | 0 | ZLM-56 | `conformance/config_hook_effects_test.go:TestConfigEffectsHooks` |
| `hook.on_flow_report` | hook |  | ZLM-49 | `conformance/rtmp_runtime_test.go:TestRTMP_flowRetry` |
| `hook.on_http_access` | hook |  | ZLM-59 | `internal/webapi/webapi_test.go:TestDownloadFileHook` |
| `hook.on_play` | hook |  | ZLM-49 | `conformance/config_hook_effects_test.go:TestConfigEffectsHooks` |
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
| `hook.on_stream_changed` | hook |  | ZLM-49 | `conformance/rtmp_muxer_test.go:TestRTMP_muxerChanged` |
| `hook.on_stream_none_reader` | hook |  | ZLM-49 |  |
| `hook.on_stream_not_found` | hook |  | ZLM-49 | `conformance/config_hook_effects_test.go:TestConfigEffectsHooks` |
| `hook.retry` | hook | 1 | ZLM-56 | `conformance/rtmp_runtime_test.go:TestRTMP_flowRetry` |
| `hook.retry_delay` | hook | 3.000000 | ZLM-56 | `conformance/rtmp_runtime_test.go:TestRTMP_flowRetry` |
| `hook.stream_changed_schemas` | hook | rtsp/rtmp/fmp4/ts/hls/hls.fmp4 | ZLM-49 | `conformance/rtmp_muxer_test.go:TestRTMP_muxerChanged` |
| `hook.timeoutSec` | hook | 10 | ZLM-56 | `internal/hook/media_test.go:TestPublishTimeout` |
| `http.allow_ip_range` | http | ::1,127.0.0.1,172.16.0.0-172.31.255.255,192.168.0.0-192.168.255.255,10.0.0.0-10.255.255.255 | ZLM-59 | `internal/httpfile/httpfile_test.go:TestConfigReload` |
| `http.allow_origins` | http | * | ZLM-59 | `conformance/config_effects_test.go:TestConfigEffectsHTTP` |
| `http.charSet` | http | utf-8 | ZLM-60 | `conformance/config_effects_test.go:TestConfigEffectsHTTP` |
| `http.dirMenu` | http | 1 | ZLM-59 | `internal/httpfile/httpfile_test.go:TestFolderMenu` |
| `http.forbidCacheSuffix` | http |  | ZLM-59 |  |
| `http.forwarded_ip_header` | http |  | ZLM-59 | `internal/httpx/ip_test.go:TestPeerIPForwarded` |
| `http.keepAliveSecond` | http | 15 | ZLM-60 | `internal/httpx/server_test.go:TestConfigReloadAppliesToNewRequests` |
| `http.maxReqSize` | http | 40960 | ZLM-60 |  |
| `http.maxUploadSize` | http | 1073741824 | ZLM-60 |  |
| `http.notFound` | http | <html><head><title>404 Not Found</title></head><body bgcolor="white"><center><h1>您访问的资源不存在！</h1></center><hr><center>ZLMediaKit(git hash:874c96f/2026-12-16T11:25:49+08:00,branch:master,build time:2026-12-16T12:43:58)</center></body></html> | ZLM-60 | `conformance/config_effects_test.go:TestConfigEffectsHTTP` |
| `http.port` | http | 80 | ZLM-60 | `internal/app/config_ports_test.go:TestConfigPortsRestart` |
| `http.rootPath` | http | ./www | ZLM-59 | `internal/httpfile/httpfile_test.go:TestConfigReload` |
| `http.sendBufSize` | http | 65536 | ZLM-60 |  |
| `http.sslport` | http | 443 | ZLM-60 | `internal/app/config_ports_test.go:TestConfigPortsRestart` |
| `http.virtualPath` | http |  | ZLM-59 | `internal/httpfile/httpfile_test.go:TestVirtualPath` |
| `multicast.addrMax` | multicast | 239.255.255.255 | ZLM-7 | `conformance/multicast_test.go:TestMulticastSetup` |
| `multicast.addrMin` | multicast | 239.0.0.0 | ZLM-7 | `conformance/multicast_test.go:TestMulticastSetup` |
| `multicast.udpTTL` | multicast | 64 | ZLM-7 | `conformance/multicast_test.go:TestMulticastSetup` |
| `onvif.port` | onvif | 3702 | ZLM-67（只保留配置，功能不在范围内） |  |
| `protocol.add_mute_audio` | protocol | 1 | ZLM-50 | `conformance/record_mute_test.go:TestRecordMuteAudio` |
| `protocol.auto_close` | protocol | 0 | ZLM-50 |  |
| `protocol.continue_push_ms` | protocol | 15000 | ZLM-50 | `conformance/rtmp_delivery_test.go:TestRTMPResume` |
| `protocol.enable_audio` | protocol | 1 | ZLM-50 | `conformance/rtmp_audio_policy_test.go:TestRTMPAudioPolicy` |
| `protocol.enable_fmp4` | protocol | 1 | ZLM-50 | `conformance/config_outputs_test.go:TestConfigEffectsOutputs` |
| `protocol.enable_hls` | protocol | 1 | ZLM-50 | `conformance/hls_test.go:TestHLS_disabled` |
| `protocol.enable_hls_fmp4` | protocol | 0 | ZLM-50 | `internal/rtpserver/config_effects_test.go:TestConfigRTPOutputs` |
| `protocol.enable_mp4` | protocol | 0 | ZLM-50 | `conformance/record_fmp4_test.go:TestRecord_fmp4` |
| `protocol.enable_rtmp` | protocol | 1 | ZLM-50 | `internal/rtpserver/config_effects_test.go:TestConfigRTPOutputs` |
| `protocol.enable_rtsp` | protocol | 1 | ZLM-50 | `conformance/config_outputs_test.go:TestConfigEffectsOutputs` |
| `protocol.enable_ts` | protocol | 1 | ZLM-50 | `conformance/config_outputs_test.go:TestConfigEffectsOutputs` |
| `protocol.fmp4_demand` | protocol | 0 | ZLM-50 |  |
| `protocol.hls_demand` | protocol | 0 | ZLM-50 | `internal/hls/config_effects_test.go:TestConfigHLSStorage` |
| `protocol.hls_save_path` | protocol | ./hls_root | ZLM-26 | `internal/hls/config_effects_test.go:TestConfigHLSStorage` |
| `protocol.modify_stamp` | protocol | 2 | ZLM-50 | `internal/media/muxer_test.go:TestMuxerModifyStamp` |
| `protocol.mp4_as_player` | protocol | 0 | ZLM-50 | `internal/media/muxer_test.go:TestMuxerSetupRecordMP4AsPlayer` |
| `protocol.mp4_max_second` | protocol | 3600 | ZLM-23 | `conformance/record_fmp4_test.go:TestRecord_fmp4` |
| `protocol.mp4_save_path` | protocol | ./mp4_root | ZLM-23 | `conformance/mp4_demand_test.go:TestMP4VODDemand` |
| `protocol.paced_sender_ms` | protocol | 0 | ZLM-50 | `internal/media/muxer_test.go:TestMuxerPacedSender` |
| `protocol.rtmp_demand` | protocol | 0 | ZLM-50 | `internal/rtmpmedia/rtc_output_test.go:TestRTCOutputDemand` |
| `protocol.rtsp_demand` | protocol | 0 | ZLM-50 |  |
| `protocol.ts_demand` | protocol | 0 | ZLM-50 |  |
| `python.plugin` | python |  | ZLM-67（只保留配置，功能不在范围内） |  |
| `record.appName` | record | record | ZLM-22 | `conformance/rtp_sender_vod_test.go:TestRTPSenderVOD` |
| `record.enableFmp4` | record | 0 | ZLM-25 | `conformance/record_fmp4_test.go:TestRecord_fmp4` |
| `record.fastStart` | record | 0 | ZLM-25 | `conformance/record_fmp4_test.go:TestRecord_fmp4` |
| `record.fileBufSize` | record | 65536 | ZLM-25 |  |
| `record.fileRepeat` | record | 0 | ZLM-22 | `internal/vod/player_test.go:TestConfigRepeat` |
| `record.sampleMS` | record | 500 | ZLM-22 | `conformance/mp4_sequence_test.go:TestMP4SamplePeriod` |
| `rtc.bfilter` | rtc | 0 | ZLM-19 | `conformance/webrtc_bfilter_test.go:TestWebRTCBFilter` |
| `rtc.datachannel_echo` | rtc | 1 | ZLM-15 | `conformance/webrtc_room_test.go:TestRTCDataChannel` |
| `rtc.enableTurn` | rtc | 1 | ZLM-14 | `internal/webrtc/turn_test.go:TestTURNAuth` |
| `rtc.externIP` | rtc |  | ZLM-19 | `conformance/webrtc_play_test.go:TestWebRTCCandidates` |
| `rtc.icePort` | rtc | 0 | ZLM-14 | `internal/app/config_ports_test.go:TestConfigPortsRestart` |
| `rtc.icePwd` | rtc | ZLMediaKit | ZLM-14 | `conformance/webrtc_turn_test.go:TestWebRTCTURN` |
| `rtc.iceSessionTimeoutSec` | rtc | 60 | ZLM-14 | `internal/webrtc/config_ice_timeout_test.go:TestConfigICETimeout` |
| `rtc.iceTcpPort` | rtc | 0 | ZLM-14 | `internal/app/config_ports_test.go:TestConfigPortsRestart` |
| `rtc.iceTransportPolicy` | rtc | 0 | ZLM-14 | `conformance/webrtc_p2p_policy_test.go:TestRTCP2PPolicy` |
| `rtc.iceUfrag` | rtc | ZLMediaKit | ZLM-14 | `conformance/webrtc_turn_test.go:TestWebRTCTURN` |
| `rtc.interfaces` | rtc |  | ZLM-19 | `internal/webrtc/config_effects_test.go:TestConfigICEInterface` |
| `rtc.jitterAudioMaxCache` | rtc | 10 | ZLM-16 |  |
| `rtc.jitterAudioMaxJump` | rtc | 5 | ZLM-16 |  |
| `rtc.jitterAudioMaxMS` | rtc | 300 | ZLM-16 |  |
| `rtc.maxRtpCacheMS` | rtc | 5000 | ZLM-16 | `internal/webrtc/cc_test.go:TestRetransmitWindow` |
| `rtc.maxRtpCacheSize` | rtc | 2048 | ZLM-16 | `internal/webrtc/cc_test.go:TestRetransmitWindow` |
| `rtc.max_bitrate` | rtc | 0 | ZLM-16 | `internal/webrtc/config_effects_test.go:TestConfigAnswerParams` |
| `rtc.max_stun_retry` | rtc | 7 | ZLM-14 |  |
| `rtc.min_bitrate` | rtc | 0 | ZLM-16 | `internal/webrtc/config_effects_test.go:TestConfigAnswerParams` |
| `rtc.nackAudioRtpSize` | rtc | 4 | ZLM-16 |  |
| `rtc.nackIntervalRatio` | rtc | 1.000000 | ZLM-16 |  |
| `rtc.nackMaxCount` | rtc | 15 | ZLM-16 | `internal/webrtc/cc_test.go:TestReceiveNACK` |
| `rtc.nackMaxMS` | rtc | 3000 | ZLM-16 |  |
| `rtc.nackMaxSize` | rtc | 2048 | ZLM-16 | `internal/webrtc/cc_test.go:TestReceiveNACK` |
| `rtc.nackRtpSize` | rtc | 8 | ZLM-16 |  |
| `rtc.port` | rtc | 8000 | ZLM-18 | `internal/app/config_ports_test.go:TestConfigPortsRestart` |
| `rtc.port_range` | rtc | 49152-65535 | ZLM-19 | `internal/webrtc/turn_test.go:TestTURNAuth` |
| `rtc.preferredCodecA` | rtc | PCMA,PCMU,opus,mpeg4-generic | ZLM-19 | `internal/webrtc/config_effects_test.go:TestConfigAnswerParams` |
| `rtc.preferredCodecV` | rtc | H264,H265,AV1,VP9,VP8 | ZLM-19 | `internal/webrtc/config_effects_test.go:TestConfigAnswerParams` |
| `rtc.preferred_tcp` | rtc | 0 | ZLM-14 |  |
| `rtc.rembBitRate` | rtc | 0 | ZLM-16 |  |
| `rtc.signalingPort` | rtc | 0 | ZLM-15 | `internal/app/config_ports_test.go:TestConfigPortsRestart` |
| `rtc.signalingSslPort` | rtc | 0 | ZLM-15 | `internal/app/config_ports_test.go:TestConfigPortsRestart` |
| `rtc.start_bitrate` | rtc | 0 | ZLM-16 | `internal/webrtc/config_effects_test.go:TestConfigAnswerParams` |
| `rtc.tcpPort` | rtc | 8000 | ZLM-14 | `internal/app/config_ports_test.go:TestConfigPortsRestart` |
| `rtc.timeoutSec` | rtc | 15 | ZLM-18 | `conformance/webrtc_media_test.go:TestWebRTCTimeout` |
| `rtmp.directProxy` | rtmp | 1 | ZLM-45 | `conformance/rtmp_audio_policy_test.go:TestRTMPAudioPolicy` |
| `rtmp.enhanced` | rtmp | 1 | ZLM-46 | `internal/rtmpmedia/config_effects_test.go:TestConfigEnhanced` |
| `rtmp.handshakeSecond` | rtmp | 15 | ZLM-45 | `conformance/rtmp_runtime_test.go:TestRTMP_hotTimeout` |
| `rtmp.keepAliveSecond` | rtmp | 15 | ZLM-45 | `conformance/rtmp_runtime_test.go:TestRTMP_hotTimeout` |
| `rtmp.port` | rtmp | 1935 | ZLM-45 | `internal/app/config_ports_test.go:TestConfigPortsRestart` |
| `rtmp.sslport` | rtmp | 19350 | ZLM-45 | `internal/app/config_ports_test.go:TestConfigPortsRestart` |
| `rtp.audioMtuSize` | rtp | 600 | ZLM-33 | `internal/rtpserver/config_effects_test.go:TestConfigPacketLimits` |
| `rtp.h264_stap_a` | rtp | 1 | ZLM-33 | `internal/rtpserver/config_effects_test.go:TestConfigPacketLimits` |
| `rtp.lowLatency` | rtp | 0 | ZLM-33 | `internal/rtpserver/config_effects_test.go:TestConfigPacketLimits` |
| `rtp.rtpMaxSize` | rtp | 10 | ZLM-34 | `internal/rtpserver/config_effects_test.go:TestConfigTCPPacketLimit` |
| `rtp.videoMtuSize` | rtp | 1400 | ZLM-33 | `conformance/rtp_ext_decode_test.go:TestRTPExtPlayback` |
| `rtp_proxy.dumpDir` | rtp_proxy |  | ZLM-37 | `internal/rtpserver/process_test.go:TestProcessDumpFiles` |
| `rtp_proxy.gop_cache` | rtp_proxy | 1 | ZLM-37 | `internal/rtpserver/config_lifecycle_test.go:TestConfigFrameHistory` |
| `rtp_proxy.h264_pt` | rtp_proxy | 98 | ZLM-37 |  |
| `rtp_proxy.h265_pt` | rtp_proxy | 99 | ZLM-37 |  |
| `rtp_proxy.merge_frame` | rtp_proxy | 1 | ZLM-37 | `internal/rtpserver/config_lifecycle_test.go:TestConfigPSMerge` |
| `rtp_proxy.opus_pt` | rtp_proxy | 100 | ZLM-37 |  |
| `rtp_proxy.port` | rtp_proxy | 10000 | ZLM-37 | `internal/app/config_ports_test.go:TestConfigPortsRestart` |
| `rtp_proxy.port_range` | rtp_proxy | 30000-35000 | ZLM-37 | `internal/rtpserver/config_lifecycle_test.go:TestConfigPortPool` |
| `rtp_proxy.ps_pt` | rtp_proxy | 96 | ZLM-37 |  |
| `rtp_proxy.rtp_g711_dur_ms` | rtp_proxy | 100 | ZLM-36 | `internal/webapi/config_g711_test.go:TestConfigG711Duration` |
| `rtp_proxy.timeoutSec` | rtp_proxy | 15 | ZLM-37 | `conformance/rtp_server_test.go:TestRTP_timeoutHook` |
| `rtp_proxy.udp_recv_socket_buffer` | rtp_proxy | 4194304 | ZLM-37 | `internal/rtpserver/config_buffer_test.go:TestConfigUDPBuffer` |
| `rtsp.authBasic` | rtsp | 0 | ZLM-30 | `conformance/rtsp_tunnel_test.go:TestRTSPTunnelLive` |
| `rtsp.directProxy` | rtsp | 1 | ZLM-139 | `conformance/rtsp_proxy_direct_test.go:TestRTSPProxyDirect` |
| `rtsp.handshakeSecond` | rtsp | 15 | ZLM-31 | `conformance/rtsp_tunnel_test.go:TestRTSPTunnelIdle` |
| `rtsp.keepAliveSecond` | rtsp | 15 | ZLM-31 | `conformance/rtsp_tunnel_test.go:TestRTSPTunnelLive` |
| `rtsp.lowLatency` | rtsp | 0 | ZLM-31、ZLM-152 | `conformance/rtsp_merge_write_test.go:TestRTSPMergeWrite` |
| `rtsp.port` | rtsp | 554 | ZLM-31 | `internal/app/config_ports_test.go:TestConfigPortsRestart` |
| `rtsp.rtpTransportType` | rtsp | -1 | ZLM-31 | `conformance/rtsp_client_transport_test.go:TestRTSPProxyTransport` |
| `rtsp.sslport` | rtsp | 332 | ZLM-31 | `internal/app/config_ports_test.go:TestConfigPortsRestart` |
| `shell.maxReqSize` | shell | 1024 | ZLM-8 | `conformance/shell_test.go:TestShell_requestLimitReload` |
| `shell.port` | shell | 9000 | ZLM-8 | `internal/app/config_ports_test.go:TestConfigPortsRestart` |
| `srt.latencyMul` | srt | 4 | ZLM-67（只保留配置，功能不在范围内） |  |
| `srt.passPhrase` | srt |  | ZLM-67（只保留配置，功能不在范围内） |  |
| `srt.pktBufSize` | srt | 8192 | ZLM-67（只保留配置，功能不在范围内） |  |
| `srt.port` | srt | 9000 | ZLM-67（只保留配置，功能不在范围内） |  |
| `srt.timeoutSec` | srt | 5 | ZLM-67（只保留配置，功能不在范围内） |  |
