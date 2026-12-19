package proxy

import (
	"context"
	"testing"
)

// mockSink 用于测试 MediaSink 接口。
type mockSink struct {
	meta   any
	data   [][]byte
	closed bool
}

// SetMetaData 保存元数据。
func (m *mockSink) SetMetaData(meta any) error {
	m.meta = meta
	return nil
}

// WritePacket 记录数据包。
func (m *mockSink) WritePacket(typ uint8, timestamp uint32, payload []byte) error {
	m.data = append(m.data, payload)
	return nil
}

// Close 标记关闭。
func (m *mockSink) Close() error {
	m.closed = true
	return nil
}

// mockSource 用于测试 MediaSource 接口。
type mockSource struct {
	meta any
	pkts [][]byte
}

// MetaData 获取元数据。
func (m *mockSource) MetaData() (any, bool) {
	return m.meta, m.meta != nil
}

// ReadPacket 读取模拟数据包。
func (m *mockSource) ReadPacket(ctx context.Context) (uint8, uint32, []byte, error) {
	if len(m.pkts) == 0 {
		return 0, 0, nil, context.Canceled
	}
	p := m.pkts[0]
	m.pkts = m.pkts[1:]
	return 9, 0, p, nil
}

// TestProxyInterfaces 测试统一接口适配正常。
func TestProxyInterfaces(t *testing.T) {
	sink := &mockSink{}
	if err := sink.SetMetaData("test"); err != nil {
		t.Fatalf("SetMetaData 失败: %v", err)
	}
	if err := sink.WritePacket(8, 0, []byte{0x01}); err != nil {
		t.Fatal(err)
	}
	if len(sink.data) != 1 {
		t.Fatalf("期望收到 1 个包，实际收到 %d", len(sink.data))
	}
	if err := sink.Close(); err != nil {
		t.Fatalf("Close 失败: %v", err)
	}

	src := &mockSource{meta: "src_meta", pkts: [][]byte{{0x02}}}
	meta, ok := src.MetaData()
	if !ok || meta != "src_meta" {
		t.Fatalf("MetaData 不符: %v", meta)
	}
	typ, _, data, err := src.ReadPacket(context.Background())
	if err != nil || typ != 9 || len(data) != 1 {
		t.Fatalf("ReadPacket 不符: %v, %v, %v", typ, data, err)
	}
}
