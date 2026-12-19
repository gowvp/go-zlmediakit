package harness

import "testing"

// RelaunchAfterExit 模拟前台服务的进程管理器，只拉起本用例已退出的实例。
// 测试要观察 getServerConfig 从不可达到恢复的过程，因此这里不代替调用方等待 HTTP 就绪。
func (c *Case) RelaunchAfterExit(t *testing.T) {
	t.Helper()
	switch srv := c.needServer().(type) {
	case *oracleServer:
		running, code, err := dockerState(srv.cid)
		if err != nil || running || code != 0 {
			t.Fatalf("容器没有正常退出，运行状态 %v，退出码 %d，错误 %v", running, code, err)
		}
		if err := dockerStart(t.Context(), srv.cid); err != nil {
			t.Fatal(err)
		}
	case *goServer:
		select {
		case <-srv.exited:
			if srv.waitErr != nil {
				t.Fatal(srv.waitErr)
			}
		default:
			t.Fatal("测试进程尚未退出")
		}
		next, err := startGoServer(t, ModuleRoot(t), srv.ports, srv.cfgPath, ConformanceThreadCount)
		if err != nil {
			t.Fatal(err)
		}
		registerServerCleanup(t, next)
		c.env.srv = next
	default:
		t.Fatal("只允许重新启动测试台自建的实例")
	}
}
