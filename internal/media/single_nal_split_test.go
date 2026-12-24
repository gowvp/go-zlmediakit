package media

import (
	"bytes"
	"encoding/binary"
	"testing"
)

// TestLengthNALBypassesMaterializationWhenSingle 对照正常及畸形内部首码的旧轨道输出，确保只省掉已知单NAL的重复复制。
func TestLengthNALBypassesMaterializationWhenSingle(t *testing.T) {
	for _, nal := range [][]byte{{0x65, 0x80, 3, 4}, {0x67, 2, 3, 4}, {0x65, 0x80, 0, 0, 1, 3, 4}} {
		input := binary.BigEndian.AppendUint32(nil, uint32(len(nal)))
		input = append(input, nal...)
		f := NewLengthPrefixedNAL(CodecH264, 12, 13, input)
		old := NewH264Track(nil, nil, nil)
		new := NewH264Track(nil, nil, nil)
		a, err := old.Input(f.withAnnexB())
		if err != nil {
			t.Fatal(err)
		}
		b, err := new.Input(f)
		if err != nil || len(a) != len(b) {
			t.Fatalf("different track output: %v", err)
		}
		for i, x := range a {
			if !bytes.Equal(x.AnnexBData(), b[i].AnnexBData()) || x.IsConfig() != b[i].IsConfig() || x.IsKey() != b[i].IsKey() {
				t.Fatal("bytes/types changed")
			}
		}
		if indexStartCode(f.Data, 4) < 0 && len(b) > 0 && !b[0].lengthPrefixed {
			t.Fatal("single NAL was unnecessarily materialized")
		}
	}
}
