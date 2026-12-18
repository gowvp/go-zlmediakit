package config

import "log/slog"

// Update 按 setServerConfig 接口的规则批量修改配置，返回真正改动的键个数：
//   - 配置里没有的键直接忽略（接口不能新增配置）；
//   - skip 返回 true 的键忽略（比如不允许经接口修改的 api.downloadRoot）；
//   - 新值和旧值相同的键忽略；
//   - 有任何改动才发布新快照、通知 OnReload 订阅者，并把配置写回 path；写文件失败返回错误，但改动已经生效。
//
// 整个过程持有 loadMu，和 Load、EnsureSecret 串行，避免并发修改互相覆盖。
// skip 可以为 nil，表示没有需要忽略的键。
func (c *Config) Update(updates map[string]string, skip func(key string) bool, path string) (changed int, err error) {
	c.loadMu.Lock()
	defer c.loadMu.Unlock()
	for key, value := range updates {
		old, ok := c.ref.values[key]
		if !ok || old == value {
			continue
		}
		if skip != nil && skip(key) {
			slog.Warn("该配置项不允许通过接口修改", "key", key)
			continue
		}
		c.ref.values[key] = value
		changed++
	}
	if changed == 0 {
		return 0, nil
	}
	old := c.publish()
	c.reload.Emit(reloadEvent{old: old, cur: c.snap.Load()})
	return changed, c.dumpLocked(path)
}
