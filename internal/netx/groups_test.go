package netx

import (
	"net"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/loadgroup"
)

// fdTotal 返回分组池里全部分组的 fd_count 之和。
func fdTotal(p *loadgroup.Pool) uint64 {
	var sum uint64
	for _, s := range p.Snapshot() {
		sum += s.FdCount
	}
	return sum
}

// TestServer_groupsTrackListenerAndConns 覆盖：监听端口在每个分组各算 1，连接建立后总数增加、关闭后回落，连接均匀分到各分组。
func TestServer_groupsTrackListenerAndConns(t *testing.T) {
	pool := loadgroup.NewPool(4, loadgroup.EventPollerPrefix)
	base := fdTotal(pool) // 每个分组自带 1 个
	_, _, addr := startTCP(t, TCPOptions{Groups: pool}, echo)
	waitFor(t, "监听端口登记到每个分组", func() bool { return fdTotal(pool) == base+4 })

	var conns []net.Conn
	for range 8 {
		conns = append(conns, dial(t, addr))
	}
	waitFor(t, "8 条连接登记", func() bool { return fdTotal(pool) == base+4+8 })
	for _, s := range pool.Snapshot() {
		if s.FdCount != 1+1+2 { // 唤醒管道 + 监听 + 平均每组 2 条连接
			t.Fatalf("%s 的 fd_count = %d，8 条连接应当均匀分到 4 个分组（每组 4）", s.Name, s.FdCount)
		}
	}
	for _, c := range conns {
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, "连接关闭后回落", func() bool { return fdTotal(pool) == base+4 })
}

// TestServer_groupsReleasedOnClose 覆盖：服务关闭后监听登记被撤销，连接也被撤销。
func TestServer_groupsReleasedOnClose(t *testing.T) {
	pool := loadgroup.NewPool(2, loadgroup.EventPollerPrefix)
	base := fdTotal(pool)
	srv, _, addr := startTCP(t, TCPOptions{Groups: pool}, echo)
	dial(t, addr)
	waitFor(t, "监听与连接登记", func() bool { return fdTotal(pool) == base+2+1 })
	if err := srv.Close(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "关闭后全部撤销", func() bool { return fdTotal(pool) == base })
}

// TestServer_noGroups 覆盖：不配分组时照常工作（已有用例大量覆盖，这里只确认选项为空不会 panic）。
func TestServer_noGroups(t *testing.T) {
	_, _, addr := startTCP(t, TCPOptions{}, echo)
	dial(t, addr)
}
