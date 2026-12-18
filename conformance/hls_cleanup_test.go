package conformance

import (
	"context"
	"errors"
	"os"
	"path"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// hlsCleanupServer 用虚拟时钟分别控制索引和目录的删除时间，复现两个操作之间仍有切片的窗口。
type hlsCleanupServer struct {
	harness.Server
	indexGone time.Time
	dirGone   time.Time
	empty     bool
	copyErr   error
}

// CopyFrom 只模拟 hlsc 的索引和目录，其他路径直接报错，避免轮询错了位置也能通过测试。
func (s hlsCleanupServer) CopyFrom(_ context.Context, remote, local string) error {
	switch remote {
	case hlsIndexPath("hlsc"):
		if !time.Now().Before(s.indexGone) {
			return harness.ErrRemoteNotExist
		}
		return os.WriteFile(local, []byte("#EXT-X-ENDLIST"), 0600)
	case path.Dir(hlsIndexPath("hlsc")):
		if s.copyErr != nil {
			return s.copyErr
		}
		if !s.dirGone.IsZero() && !time.Now().Before(s.dirGone) {
			return harness.ErrRemoteNotExist
		}
		if err := os.Mkdir(local, 0700); err != nil || s.empty {
			return err
		}
		return os.WriteFile(filepath.Join(local, "0.ts"), []byte("ts"), 0600)
	default:
		return errors.New("不应读取 " + remote)
	}
}

// TestHLSCleanupWindow 验证索引消失后仍能读到一片切片，防止测试样本把两个删除步骤合成一步。
func TestHLSCleanupWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		srv := hlsCleanupServer{dirGone: time.Now().Add(hlsPollInterval)}
		if _, exists := hlsRemoteText(t, srv, hlsIndexPath("hlsc")); exists {
			t.Fatal("索引应已消失")
		}
		doc, err := hlsDiskTree(t, srv, path.Dir(hlsIndexPath("hlsc")))
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("索引消失后立即读取目录得到 %v", doc)
		tree := doc.(map[string]any)
		if tree["exists"] != true || len(tree["files"].([]map[string]any)) != 1 {
			t.Fatal("索引先消失的窗口内应保留一片切片")
		}
	})
}

// TestHLSCleanup 用虚拟时间验证两个删除步骤共用同一份预算，空目录和残留切片都不能算清理完成。
func TestHLSCleanup(t *testing.T) {
	for _, tc := range []struct {
		name string
		srv  hlsCleanupServer
		want error
	}{
		{"indexFirst", hlsCleanupServer{}, nil},
		{"residual", hlsCleanupServer{}, context.DeadlineExceeded},
		{"empty", hlsCleanupServer{empty: true}, context.DeadlineExceeded},
		{"copyError", hlsCleanupServer{copyErr: os.ErrPermission}, os.ErrPermission},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				if tc.want == nil {
					tc.srv.dirGone = start.Add(hlsPollInterval)
				} else if tc.want == context.DeadlineExceeded {
					tc.srv.indexGone = start.Add(hlsPollTimeout - hlsPollInterval)
				}
				err := hlsWaitGone(t, tc.srv, hlsIndexPath("hlsc"))
				if !errors.Is(err, tc.want) {
					t.Fatalf("等待清理得到 %v，期望 %v", err, tc.want)
				}
				if tc.want == context.DeadlineExceeded && time.Since(start) != hlsPollTimeout {
					t.Fatalf("索引和目录一共等了 %v，期望 %v", time.Since(start), hlsPollTimeout)
				}
				if err == nil && time.Now().Before(tc.srv.dirGone) {
					t.Fatal("目录还未清理完")
				}
			})
		})
	}
}
