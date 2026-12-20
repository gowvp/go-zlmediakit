package media

import (
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/stat"
)

// TestStatisticRegistry 并发登记独立流，验证重复注册、冲突和重复关闭不会多算或少算。
func TestStatisticRegistry(t *testing.T) {
	const count = 8
	r := NewRegistry(nil)
	r.Stats = stat.NewRegistry()
	var ready, done sync.WaitGroup
	ready.Add(count)
	stop := make(chan struct{})
	for i := range count {
		done.Go(func() {
			src := newTestSource(SchemaRTMP, fmt.Sprint(i))
			mux := r.NewMuxer(src.Tuple(), ProtocolOption{}, nil, MuxerConfig{}, MuxerEvents{})
			for range 2 {
				if err := r.Register(src); err != nil {
					t.Error(err)
				}
			}
			other := newTestSource(SchemaRTMP, fmt.Sprint(i))
			if err := r.Register(other); !errors.Is(err, ErrSourceExists) || r.Unregister(other) {
				t.Error("重名冲突未隔离", err)
			}
			ready.Done()
			<-stop
			for range 2 {
				mux.Close()
				r.Unregister(src)
			}
		})
	}
	ready.Wait()
	live := r.Stats.Snapshot()
	close(stop)
	done.Wait()
	for _, key := range []string{stat.MediaSource, stat.MultiMediaSourceMuxer} {
		if live[key] != count || r.Stats.Snapshot()[key] != 0 {
			t.Error(key, live, r.Stats.Snapshot())
		}
	}
}
