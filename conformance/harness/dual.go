package harness

import "fmt"

// newDualEnv 组装双地址模式的用例环境：oracle 是主（官方版），goSide 是对端（Go 版）。
// 两边各有一张变量表，{{secret}}、{{host}}、{{http.port}} 等按各自的服务展开；不读也不写金样。
func newDualEnv(oracle, goSide Server) caseEnv {
	env := caseEnv{target: TargetDual, srv: oracle, peer: goSide, vars: newVarTable(), peerVars: newVarTable(), runCLI: unsupportedCLI}
	env.vars.fillFromServer(oracle, TargetDual, 0)
	env.peerVars.fillFromServer(goSide, TargetDual, 0)
	return env
}

// sideLabel 在双地址模式下返回写进报错的“（官方版 地址）”或“（Go 版 地址）”，其他模式返回空串，
// 这样非双地址模式的报错文字保持不变。
func (c *Case) sideLabel(peer bool) string {
	if c.env.peer == nil {
		return ""
	}
	if peer {
		return fmt.Sprintf("（Go 版 %s）", serverHostPort(c.env.peer))
	}
	return fmt.Sprintf("（官方版 %s）", serverHostPort(c.env.srv))
}

// peerHTTP 在双地址模式下把同一个请求发给 Go 版一侧，并按它自己的变量表规范化后记下观测；其他模式什么都不做。
func (c *Case) peerHTTP(req Request, rules []compiledRule) {
	c.t.Helper()
	if c.env.peer == nil {
		return
	}
	resp, err := doRawHTTP(c.env.peer, req, c.env.peerVars)
	if err != nil {
		c.fatalf("HTTP%s %s %s: %v", c.sideLabel(true), req.Method, req.Target, err)
	}
	c.addPeerObs(req, resp, rules, 0, 0)
}

// dialPeer 在双地址模式下给 Go 版一侧也打开一条长连接，挂在主连接的 peer 上；其他模式什么都不做。
func (c *Case) dialPeer(conn *HTTPConn) {
	c.t.Helper()
	if c.env.peer == nil {
		return
	}
	hostPort := serverHostPort(c.env.peer)
	peerConn, err := dialHTTPConn(hostPort, 0)
	if err != nil {
		c.fatalf("连接 MediaServer%s %s: %v", c.sideLabel(true), hostPort, err)
	}
	conn.peer = peerConn
}

// peerHTTPOn 在双地址模式下，把同一个请求发到主连接对应的 Go 版一侧连接上，观测里的连接编号和序号与主连接一致。
func (c *Case) peerHTTPOn(conn *HTTPConn, req Request, rules []compiledRule) {
	c.t.Helper()
	if conn.peer == nil {
		return
	}
	wire, err := prepareWireRequest(req, c.env.peerVars, conn.peer.host)
	if err != nil {
		c.fatalf("HTTPOn 准备请求%s: %v", c.sideLabel(true), err)
	}
	resp, err := conn.peer.RoundTrip(wire)
	if err != nil {
		c.fatalf("HTTP%s（连接 %d 第 %d 个请求）%s %s: %v", c.sideLabel(true), conn.id, conn.peer.Seq(), req.Method, req.Target, err)
	}
	c.addPeerObs(req, resp, rules, conn.id, conn.peer.Seq())
}

// addPeerObs 把对端的一次 HTTP 往返用对端的变量表规范化，追加到 peerObs。
func (c *Case) addPeerObs(req Request, resp Response, rules []compiledRule, conn, seq int) {
	c.t.Helper()
	o, err := encodeHTTPObs(req, resp, rules, c.env.peerVars, c.note)
	if err != nil {
		c.fatalf("规范化 HTTP 观测%s %s %s: %v", c.sideLabel(true), req.Method, req.Target, err)
	}
	o.conn, o.connSeq = conn, seq
	c.peerObs = append(c.peerObs, o)
}

// compareSides 把官方版一侧和 Go 版一侧的观测逐条比对，差异一次性报出；
// 沿用金样比对的差异文字，“期望”是官方版，“实际”是 Go 版。
func (c *Case) compareSides() {
	c.t.Helper()
	groups := diffObservations(c.obs, c.peerObs, c.diffOptions())
	if len(groups) == 0 {
		return
	}
	c.t.Errorf("官方版 %s 与 Go 版 %s 不一致（共 %d 处；下文“期望”是官方版，“实际”是 Go 版）:\n%s",
		serverHostPort(c.env.srv), serverHostPort(c.env.peer), diffCount(groups), formatDiff(groups))
}
