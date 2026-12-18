package scenarios

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"sort"
	"sync"

	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
)

// 并发用例的连接数：足够把服务端的多线程路径跑起来，又不会拖慢录制。
const (
	// concurrentClients 是同时发起的连接数。
	concurrentClients = 24
)

// parallel 让 n 个协程各自用 fn 跑一遍，把结果按内容归并：同样的结果合成一项并计数，
// 这样金样里不会随连接数线性膨胀，也不受哪个连接先完成的影响。
func parallel(e *w.Env, n int, fn func(e *w.Env, i int) (any, error)) (any, error) {
	type outcome struct {
		doc any
		err error
	}
	results := make([]outcome, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			doc, err := fn(e, i)
			results[i] = outcome{doc, err}
		})
	}
	wg.Wait()
	groups := map[string]map[string]any{}
	for i, r := range results {
		if r.err != nil {
			return nil, fmt.Errorf("第 %d 个连接: %w", i, r.err)
		}
		text, err := json.Marshal(r.doc)
		if err != nil {
			return nil, err
		}
		key := fmt.Sprintf("%x", sha256.Sum256(text))
		if g, ok := groups[key]; ok {
			g["count"] = g["count"].(int) + 1
			continue
		}
		groups[key] = map[string]any{"count": 1, "result": r.doc}
	}
	list := make([]map[string]any, 0, len(groups))
	for _, g := range groups {
		list = append(list, g)
	}
	sort.Slice(list, func(i, j int) bool { return list[i]["count"].(int) > list[j]["count"].(int) })
	return map[string]any{"clients": n, "groups": list}, nil
}

// dialSession 在 Env 里新开一条连接。Env.Dial 里改了共享切片，并发调用需要串行化，这里用互斥保护。
var dialMu sync.Mutex

// lockedDial 是并发安全的拨号。
func lockedDial(e *w.Env) (*w.Session, error) {
	dialMu.Lock()
	defer dialMu.Unlock()
	return e.Dial()
}

// concurrentCases 是并发用例：很多连接同时握手、同时推不同的流、同时播放同一路流。
// 允许超长：这是用例清单，每一项是一个独立的用例，没有共用逻辑，拆开只会让同类用例分散。
func concurrentCases() []rtmpCase {
	return []rtmpCase{
		{name: "CN/parallel_handshake_connect_createstream", run: func(e *w.Env) (any, error) {
			return parallel(e, concurrentClients, func(e *w.Env, _ int) (any, error) {
				s, err := lockedDial(e)
				if err != nil {
					return nil, err
				}
				readyPublish(s)
				probe(s, 9)
				return s.Result(), s.Err()
			})
		}},
		{name: "CN/parallel_publishers_distinct_streams", run: func(e *w.Env) (any, error) {
			return parallel(e, concurrentClients, func(e *w.Env, i int) (any, error) {
				s, err := lockedDial(e)
				if err != nil {
					return nil, err
				}
				readyPublish(s)
				publishAs(s, w.StreamName("cn_pub", i))
				return s.Result(), s.Err()
			})
		}},
		{name: "CN/parallel_players_same_stream", run: func(e *w.Env) (any, error) {
			a, err := startPublisher(e, "cn_shared")
			if err != nil {
				return nil, err
			}
			pushMedia(a, "media")
			if _, err := playUntilFound(e, "cn_shared"); err != nil {
				return nil, err
			}
			return parallel(e, concurrentClients, func(e *w.Env, _ int) (any, error) {
				s, err := lockedDial(e)
				if err != nil {
					return nil, err
				}
				readyPublish(s)
				playOn(s, "cn_shared")
				return s.Result(), s.Err()
			})
		}},
		{name: "CN/parallel_same_stream_publishers_before_media", run: func(e *w.Env) (any, error) {
			return parallel(e, concurrentClients, func(e *w.Env, _ int) (any, error) {
				s, err := lockedDial(e)
				if err != nil {
					return nil, err
				}
				readyPublish(s)
				publishAs(s, "cn_same")
				return s.Result(), s.Err()
			})
		}},
	}
}
