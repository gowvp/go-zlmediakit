package shellwire

import (
	"fmt"
	"strconv"
	"time"
)

// Step 是脚本里的一步：先调用 Before（可选），再写出 Send（可以为空，表示只观察），再按下面三项里设置的那一项观察；
// 三项都没设置就只写不读。同时设置多项时按 Until、Close、Quiet 的顺序取第一个。
type Step struct {
	// Before 非空时，在写出 Send 之前先调用一次：用来在两步之间切换外部状态，
	// 比如换一份 Hook 接收器的应答脚本，让同一条连接上前后两次登录得到不同结果。
	Before func()
	// Send 是要写出的原始字节。
	Send string
	// Until 非空时，一直读到收到的内容以它结尾；用来等提示符，事件到了就往下走，不靠固定等待。
	Until string
	// Close 为真时，一直读到服务端关闭连接。
	Close bool
	// Quiet 为真时，写完后观察一个 Timing.Quiet 长的窗口：用来确认「服务端不该有回应」，窗口里收到的内容照样记录。
	Quiet bool
}

// Result 是一步的观察结果：写出了什么、收到了什么、连接是否被服务端关闭。它会原样写进金样。
type Result struct {
	// Send 是写出的字节，用 ASCII 转义写法，方便阅读和比对不可见字节。
	Send string `json:"send"`
	// Recv 是这一步观察到的全部内容。
	Recv string `json:"recv"`
	// Closed 表示这一步观察期间服务端关闭了连接。
	Closed bool `json:"closed"`
}

// Timing 是观察用的两个时间长度。
type Timing struct {
	// Wait 是等提示符或等连接关闭的最长时间，超过就算失败；它只是兜底，事件到了立刻往下走。
	Wait time.Duration
	// Quiet 是「不该有回应」的观察窗口：窗口内一直没有数据才算通过，不能太短，否则会把还没来得及回的数据误判成不回。
	Quiet time.Duration
}

// Run 连接 addr，按顺序执行 steps，返回每一步的结果。任何一步观察失败（等不到提示符、连接没有关闭）
// 都立即返回错误，错误里带着已经收到的内容。脚本结束时关闭连接。
func Run(addr string, steps []Step, tm Timing) (results []Result, err error) {
	s, err := Dial(addr)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = s.Close() // 尽力清理：脚本结束，连接可能已被服务端关闭
	}()
	for i, st := range steps {
		res, err := runStep(s, st, tm)
		results = append(results, res)
		if err != nil {
			return results, fmt.Errorf("第 %d 步（发送 %s）: %w", i+1, res.Send, err)
		}
	}
	return results, nil
}

// runStep 执行一步：写出、再按步骤的要求观察。
func runStep(s *Session, st Step, tm Timing) (Result, error) {
	res := Result{Send: strconv.QuoteToASCII(st.Send)}
	if st.Before != nil {
		st.Before()
	}
	if st.Send != "" {
		// 服务端可能在写的过程中就把连接关了（比如缓冲超限），这时写出错不算失败：
		// 后面的观察会读到关闭，记录下来就是要的结果。
		if err := s.Write([]byte(st.Send)); err != nil && !isClosedErr(err) {
			return res, err
		}
	}
	var err error
	switch {
	case st.Until != "":
		res.Recv, err = s.ReadUntil(st.Until, tm.Wait)
	case st.Close:
		res.Recv, err = s.ReadToClose(tm.Wait)
		res.Closed = err == nil
	case st.Quiet:
		res.Recv, res.Closed, err = s.ReadWindow(tm.Quiet)
	}
	return res, err
}
