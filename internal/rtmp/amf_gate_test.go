package rtmp

import (
	"errors"
	"testing"

	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
)

// 本文件把上游门禁用例 tests/test_amf.cpp 的全部检查改写成 Go 测试：输入字节和期望结果与上游一致，
// 断言的是解码器对外的结果（能不能解出来、拒绝时是哪一类原因），不要求内部结构相同。
// 同样的字节形状也在黑盒用例 conformance/scenarios/rtmp_amf.go 里（AM/depth_*、AM/data_leading_numbers_*、AM/amf3_*）
// 对官方版和 Go 版的 RTMP 服务各跑一遍。

// gateContainers 是门禁用例检查的三种容器，名字就是 NestedX 的 kind 参数。
var gateContainers = []string{"object", "ecma", "strict"}

// TestGateAMFNestingLimit 对应 accepts_nesting_limit 和 rejects_excessive_nesting：
// 三种容器嵌套 64 层能解出对应类型的值，65 层被拒绝，拒绝的原因是嵌套超限。
func TestGateAMFNestingLimit(t *testing.T) {
	wantType := map[string]any{"object": Object{}, "ecma": ECMAArray{}, "strict": StrictArray{}}
	for _, kind := range gateContainers {
		t.Run(kind, func(t *testing.T) {
			v, err := newAMFDecoder(w.NestedX(kind, 64), 0).loadValue()
			if err != nil {
				t.Fatalf("64 层应该能解出来: %v", err)
			}
			if gotType, want := typeName(v), typeName(wantType[kind]); gotType != want {
				t.Errorf("解出的类型 = %s，期望 %s", gotType, want)
			}
			if _, err := newAMFDecoder(w.NestedX(kind, 65), 0).loadValue(); !errors.Is(err, errAMFDepth) {
				t.Errorf("65 层应该因嵌套超限被拒绝，实际 %v", err)
			}
		})
	}
}

// typeName 返回值的类型名，用来比较解出的容器种类。
func typeName(v any) string {
	switch v.(type) {
	case Object:
		return "object"
	case ECMAArray:
		return "ecma"
	case StrictArray:
		return "strict"
	}
	return "other"
}

// leadingMetaData 是门禁用例里跟在前导值后面的 AMF0 字符串 "onMetaData"。
var leadingMetaData = []byte("\x02\x00\x0AonMetaData")

// TestGateAMFLeadingNumbers 对应 accepts_leading_numbers：onMetaData 前面有 0、1、2 个数字时都能读到这个字符串。
func TestGateAMFLeadingNumbers(t *testing.T) {
	for count := range 3 {
		data := w.Cat(leadingMetaData)
		for range count {
			data = w.Cat(make([]byte, 9), data)
		}
		got, err := newAMFDecoder(data, 0).loadLeadingString()
		if err != nil || got != "onMetaData" {
			t.Errorf("前导数字 %d 个: 得到 %q, %v", count, got, err)
		}
	}
}

// TestGateAMFRejectsLeadingValues 对应 rejects_leading_value：复杂的前导值（严格数组）和超过两个的前导数字（27 个零字节是三个数字）都被拒绝，
// 原因是“期望字符串”，不会为了找后面的字符串去解析复杂值或跳过任意多个标量。
func TestGateAMFRejectsLeadingValues(t *testing.T) {
	for name, prefix := range map[string][]byte{
		"复杂前导值":  []byte("\x0A\x00\x00\x00\x01\x05"),
		"三个前导数字": make([]byte, 27),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := newAMFDecoder(w.Cat(prefix, leadingMetaData), 0).loadLeadingString()
			if !errors.Is(err, errAMFType) {
				t.Errorf("应该因“期望字符串”被拒绝，实际 %v", err)
			}
		})
	}
}

// TestGateAMF3String 对应 accepts_amf3_string：标准的 AMF3 字符串 "onMetaData"，
// 无论解码器一开始就是 AMF3 模式，还是读到 0x11 从 AMF0 切换过去，都能解出来。
func TestGateAMF3String(t *testing.T) {
	amf3 := []byte("\x06\x15onMetaData")
	direct := newAMFDecoder(amf3, 0)
	direct.version = 3
	if got, err := direct.loadLeadingString(); err != nil || got != "onMetaData" {
		t.Errorf("直接 AMF3: 得到 %q, %v", got, err)
	}
	if got, err := newAMFDecoder(w.Cat([]byte{0x11}, amf3), 0).loadLeadingString(); err != nil || got != "onMetaData" {
		t.Errorf("从 AMF0 切换: 得到 %q, %v", got, err)
	}
}
