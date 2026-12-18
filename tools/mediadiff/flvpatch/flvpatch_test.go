package flvpatch

import (
	"bytes"
	"errors"
	"testing"
)

// buildFLV 手工拼一个小 FLV：文件头、一个视频标签、一个 AAC 序列头标签、一个 AAC 数据标签。
func buildFLV(cfg []byte) []byte {
	out := []byte{'F', 'L', 'V', 1, 5, 0, 0, 0, 9, 0, 0, 0, 0}
	out = append(out, tag(9, []byte{0x17, 0, 0, 0, 0, 1, 2, 3})...)
	out = append(out, tag(8, append([]byte{0xAF, 0}, cfg...))...)
	out = append(out, tag(8, []byte{0xAF, 1, 9, 9, 9})...)
	return out
}

// tag 拼一个 FLV 标签（时间戳 0）和它后面的 PreviousTagSize。
func tag(typ byte, body []byte) []byte {
	out := []byte{typ, byte(len(body) >> 16), byte(len(body) >> 8), byte(len(body)), 0, 0, 0, 0, 0, 0, 0}
	out = append(out, body...)
	total := 11 + len(body)
	return append(out, byte(total>>24), byte(total>>16), byte(total>>8), byte(total))
}

// TestReadAACConfig 能读出序列头里的配置字节，改动返回值不影响原数据。
func TestReadAACConfig(t *testing.T) {
	flv := buildFLV([]byte{0x12, 0x08, 0x56, 0xE5, 0x00})
	got, err := ReadAACConfig(flv)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, []byte{0x12, 0x08, 0x56, 0xE5, 0x00}) {
		t.Fatalf("配置 = %x", got)
	}
	got[0] = 0xFF
	again, err := ReadAACConfig(flv)
	if err != nil {
		t.Fatal(err)
	}
	if again[0] != 0x12 {
		t.Fatal("返回值应当是副本")
	}
}

// TestReplaceAACConfig 换成各种长度的配置后，重新读出来一致；其他标签不变；整个文件仍能逐标签走完。
func TestReplaceAACConfig(t *testing.T) {
	for _, cfg := range [][]byte{{0x12, 0x08}, {0x12, 0x08, 0x56}, {0x2B, 0x92, 0x08, 0x00}, bytes.Repeat([]byte{0xAB}, 40), {}} {
		flv := buildFLV([]byte{0x12, 0x08, 0x56, 0xE5, 0x00})
		out, err := ReplaceAACConfig(flv, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if want := buildFLV(cfg); !bytes.Equal(out, want) {
			t.Fatalf("cfg=%x:\n got %x\nwant %x", cfg, out, want)
		}
	}
}

// TestReplaceAACConfig_errors 不是 FLV、没有序列头、标签越界、配置过长都要报错，且不修改输入。
func TestReplaceAACConfig_errors(t *testing.T) {
	if _, err := ReplaceAACConfig([]byte("not flv at all.."), nil); err == nil {
		t.Error("不是 FLV 应当报错")
	}
	noAudio := []byte{'F', 'L', 'V', 1, 5, 0, 0, 0, 9, 0, 0, 0, 0}
	noAudio = append(noAudio, tag(9, []byte{0x17, 0, 0, 0, 0, 1})...)
	if _, err := ReplaceAACConfig(noAudio, []byte{1, 2}); !errors.Is(err, ErrNoAACConfig) {
		t.Errorf("没有序列头: err = %v", err)
	}
	flv := buildFLV([]byte{0x12, 0x08})
	if _, err := ReadAACConfig(flv[:len(flv)-26]); err == nil {
		t.Error("标签被截断应当报错")
	}
	if _, err := ReplaceAACConfig(flv, make([]byte, 1<<24)); err == nil {
		t.Error("配置过长应当报错")
	}
	if !bytes.Equal(flv, buildFLV([]byte{0x12, 0x08})) {
		t.Error("输入被修改")
	}
}

// TestAACConfigVariants 变体名字不重复、配置不为空、返回的切片相互独立。
func TestAACConfigVariants(t *testing.T) {
	seen := map[string]bool{}
	for _, v := range AACConfigVariants() {
		if v.Name == "" || len(v.Config) < 2 || seen[v.Name] {
			t.Errorf("变体不合法: %+v", v)
		}
		seen[v.Name] = true
	}
	a := AACConfigVariants()
	a[0].Config[0] = 0xFF
	if AACConfigVariants()[0].Config[0] == 0xFF {
		t.Error("每次调用应当返回独立的副本")
	}
}

// seqHeaderLastFLV 拼一个 AAC 序列头标签是最后一个标签的 FLV，末尾只保留它后面 PreviousTagSize 的前 tail 个字节（0 到 4）。
func seqHeaderLastFLV(tail int) []byte {
	out := []byte{'F', 'L', 'V', 1, 5, 0, 0, 0, 9, 0, 0, 0, 0}
	out = append(out, tag(8, []byte{0xAF, 0, 0x12, 0x08})...)
	return out[:len(out)-4+tail]
}

// TestReplaceAACConfig_truncatedTail 序列头标签是最后一个标签时：PreviousTagSize 缺 4 字节或只有 2 字节要返回错误而不是 panic；
// 4 字节齐全时是合法文件，换配置后末尾的 PreviousTagSize 要跟着改对。
func TestReplaceAACConfig_truncatedTail(t *testing.T) {
	for _, tail := range []int{0, 2} {
		flv := seqHeaderLastFLV(tail)
		if _, err := ReplaceAACConfig(flv, []byte{0x12, 0x10}); err == nil {
			t.Errorf("尾部 %d 字节: 应当返回错误", tail)
		}
		if got, err := ReadAACConfig(flv); err != nil || !bytes.Equal(got, []byte{0x12, 0x08}) {
			t.Errorf("尾部 %d 字节: 读配置 = %x, %v（只读不需要 PreviousTagSize）", tail, got, err)
		}
	}
	out, err := ReplaceAACConfig(seqHeaderLastFLV(4), []byte{0x12, 0x10, 0x56})
	if err != nil {
		t.Fatal(err)
	}
	if want := seqHeaderLastFLV(4); len(out) != len(want)+1 {
		t.Fatalf("长度 = %d, want %d", len(out), len(want)+1)
	}
	if got, err := ReadAACConfig(out); err != nil || !bytes.Equal(got, []byte{0x12, 0x10, 0x56}) {
		t.Fatalf("读回 = %x, %v", got, err)
	}
	if total := int(out[len(out)-1]); total != 11+2+3 {
		t.Fatalf("PreviousTagSize = %d", total)
	}
}
