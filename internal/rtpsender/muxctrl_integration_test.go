package rtpsender

import (
	"context"
	"errors"
	"io"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// controllerTimeout 限制本地建连和回调等待，避免连接没有释放时测试挂住。
const controllerTimeout = 3 * time.Second

// startLocalSender 通过真实 TCP 监听启动发送器，必须在成功回调时已能查询和停止。
func startLocalSender(t *testing.T, c *MuxController, id string, multi bool) net.Conn {
	t.Helper()
	args := Args{ConType: ConTCPPassive, SSRC: id, SSRCMultiSend: multi, ListenIP: "127.0.0.1"}
	port := make(chan uint16, 1)
	c.StartSendRtp(t.Context(), args, nil, func(p uint16, err error) {
		if err != nil {
			t.Error(err)
		}
		port <- p
	})
	select {
	case p := <-port:
		conn, err := net.DialTimeout("tcp", net.JoinHostPort(args.ListenIP, strconv.Itoa(int(p))), controllerTimeout)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() }) // 尽力清理：异常中止也要释放客户端
		return conn
	case <-time.After(controllerTimeout):
		t.Fatal("启动超时")
		return nil
	}
}

// assertSenderClosed 从客户端验证资源已释放，避免只清列表却留下连接。
func assertSenderClosed(t *testing.T, conn net.Conn) {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(controllerTimeout)); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Read(make([]byte, 1)); !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
		var timeout net.Error
		if err == nil || !errors.As(err, &timeout) || timeout.Timeout() {
			t.Fatalf("发送器未关闭，读取错误 %v", err)
		}
	}
}

// TestMuxControllerListStopHook 验证替换连接、清空列表和关源时不会通知异常停止。
func TestMuxControllerListStopHook(t *testing.T) {
	stopped := make(chan string, 3)
	m := media.NewMuxer(media.MediaTuple{Vhost: media.DefaultVhost, App: "live", Stream: "out"}, media.ProtocolOption{MaxTrack: 2}, nil, media.MuxerConfig{}, media.MuxerEvents{
		OnSendRtpStopped: func(_ media.MediaTuple, ssrc, _ string, _ int) { stopped <- ssrc },
	})
	t.Cleanup(m.Close)
	c := ForMuxer(m, "30000-35000")
	first := startLocalSender(t, c, "9001", false)
	second := startLocalSender(t, c, "9001", false)
	assertSenderClosed(t, first)
	other := startLocalSender(t, c, "9002", false)
	if list := c.List(); len(list) != 2 || list[0].SSRC != "9002" || list[1].SSRC != "9001" {
		t.Fatalf("列表=%v", list)
	}
	if !c.StopSendRtp("9001") || c.StopSendRtp("9001") {
		t.Fatal("首次停止应成功，第二次应失败")
	}
	assertSenderClosed(t, second)
	m.Close()
	assertSenderClosed(t, other)
	if len(c.List()) != 0 {
		t.Fatal("关源后还保留发送器")
	}
	select {
	case id := <-stopped:
		t.Fatalf("主动停止误发 Hook，SSRC=%s", id)
	case <-time.After(50 * time.Millisecond):
	}
}

// TestMuxControllerStopAll 同一 SSRC 发往多个目标时，全部停止应该释放每条连接。
func TestMuxControllerStopAll(t *testing.T) {
	m := media.NewMuxer(media.MediaTuple{App: "live", Stream: "out"}, media.ProtocolOption{MaxTrack: 2}, nil, media.MuxerConfig{}, media.MuxerEvents{})
	t.Cleanup(m.Close)
	c := ForMuxer(m, "")
	a := startLocalSender(t, c, "1", true)
	b := startLocalSender(t, c, "1", true)
	if len(c.List()) != 2 || !c.StopSendRtp("") || len(c.List()) != 0 {
		t.Fatal("重复 SSRC 没有完整登记或清空")
	}
	assertSenderClosed(t, a)
	assertSenderClosed(t, b)
}

// TestForMuxerSingleton 每个媒体源只允许一个控制器，取消请求和关源后都不能再登记发送器。
func TestForMuxerSingleton(t *testing.T) {
	m := media.NewMuxer(media.MediaTuple{App: "live", Stream: "x"}, media.ProtocolOption{MaxTrack: 2}, nil, media.MuxerConfig{}, media.MuxerEvents{})
	t.Cleanup(m.Close)
	c := ForMuxer(m, "")
	if c != ForMuxer(m, "") {
		t.Fatal("控制器没有复用")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	check := func(ctx context.Context, id string, want error) {
		t.Helper()
		done := make(chan error, 1)
		c.StartSendRtp(ctx, Args{ConType: ConTCPPassive, SSRC: id}, nil, func(_ uint16, err error) { done <- err })
		select {
		case err := <-done:
			if !errors.Is(err, want) || len(c.List()) != 0 {
				t.Fatalf("err=%v 列表=%v", err, c.List())
			}
		case <-time.After(controllerTimeout):
			t.Fatal("未收到启动结果")
		}
	}
	check(t.Context(), "无效", ErrSSRC)
	check(ctx, "1", ErrClosed)
	m.Close()
	check(t.Context(), "2", ErrClosed)
}

// TestCancelledTalkReleasesTarget 已取消的启动也可能先取得目标引用，返回失败前必须归还。
func TestCancelledTalkReleasesTarget(t *testing.T) {
	m := media.NewMuxer(media.MediaTuple{App: "rtp", Stream: "voice"}, media.ProtocolOption{MaxTrack: 2}, nil, media.MuxerConfig{}, media.MuxerEvents{})
	t.Cleanup(m.Close)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	talk := &stubTalk{alive: true, udp: true}
	done := make(chan error, 1)
	c := ForMuxer(m, "")
	c.StartSendRtp(ctx, Args{SSRC: "1", ConType: ConVoiceTalk}, talk, func(_ uint16, err error) { done <- err })
	select {
	case err := <-done:
		if !errors.Is(err, ErrClosed) || len(c.List()) != 0 {
			t.Fatalf("取消后仍然启动成功 %v", err)
		}
	case <-time.After(controllerTimeout):
		t.Fatal("没有收到取消结果")
	}
	talk.mu.Lock()
	defer talk.mu.Unlock()
	if talk.refs != 0 {
		t.Fatalf("目标引用数 %d", talk.refs)
	}
}
