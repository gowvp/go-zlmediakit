package rtp

import (
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// concurrentWorkers 是同时重放金样的 goroutine 个数。
const concurrentWorkers = 8

// TestConcurrentReplay 让多个 goroutine 各自用自己的解包器、打包器重放同一批金样，
// 配合 -race 证明不同对象之间没有共享的可变状态（同一对象本身只允许单 goroutine 使用）。
func TestConcurrentReplay(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(depGoldenDir, "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("没有找到金样: %v", err)
	}
	var wg sync.WaitGroup
	errs := make(chan string, concurrentWorkers*len(files))
	for range concurrentWorkers {
		wg.Go(func() {
			for _, f := range files {
				name := strings.TrimSuffix(filepath.Base(f), ".json")
				if _, skip := depDeferred[name]; skip {
					continue
				}
				if msg := replayOne(t, name); msg != "" {
					errs <- msg
				}
			}
		})
	}
	wg.Wait()
	close(errs)
	for msg := range errs {
		t.Error(msg)
	}
}

// replayOne 重放一个金样，返回不一致的说明；一致或官方版回 404（没有标签可比）返回空串。
func replayOne(t *testing.T, name string) string {
	g := loadDepGolden(t, name)
	if g.Status != 200 {
		return ""
	}
	clock := uint32(90000)
	if strings.HasPrefix(name, "aac") || strings.HasPrefix(name, "g711") {
		clock = 8000
	}
	pkts := g.inputPackets(t, clock)
	var got, want [][]byte
	if strings.HasPrefix(name, "h26") {
		got, want = videoTags(name, pkts), g.wantTags(flvTypeVideo)
	} else {
		got, want = audioTags(name, pkts), g.wantTags(flvTypeAudio)
	}
	if len(got) != len(want) {
		return name + ": 标签数不同"
	}
	return ""
}
