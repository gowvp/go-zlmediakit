package webapi

import "maps"

// getTrafficStats 暴露扩展统计快照；关闭时仍鉴权并返回 enabled=false 的空数据。
func (c *call) getTrafficStats() error {
	if err := c.checkSecret(); err != nil {
		return err
	}
	maps.Copy(c.val, c.api.opts.Media.Traffic.Snapshot().Payload())
	return nil
}
