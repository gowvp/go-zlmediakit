package webrtc

import (
	"encoding/binary"
	"errors"

	"github.com/pion/stun/v3"
)

// Packet 表示成功解析的 STUN 报文的关键字段，语义对齐官方 StunPacket 的门禁用例观测面。
type Packet struct {
	Username            string
	Priority            uint32
	HasXORMappedAddress bool
	TransactionID       [12]byte
	Method              stun.Method
	Class               stun.MessageClass
}

var (
	// ErrNotSTUN 表示数据不符合 STUN 魔术字或长度约束。
	ErrNotSTUN = errors.New("not a stun message")
	// ErrAttributeBounds 表示属性长度或填充越界（与官方 StunPacket::loadAttrMessage 拒绝条件一致）。
	ErrAttributeBounds = errors.New("stun attribute out of bounds")
)

const stunHeaderSize = 20

var stunMagicCookie = [4]byte{0x21, 0x12, 0xA4, 0x42}

// IsSTUN 判断缓冲区是否可能是 STUN（规则与官方 StunPacket::isStun 相同）。
func IsSTUN(data []byte) bool {
	return len(data) >= stunHeaderSize &&
		(data[0]&0xC0) == 0 &&
		data[4] == stunMagicCookie[0] &&
		data[5] == stunMagicCookie[1] &&
		data[6] == stunMagicCookie[2] &&
		data[7] == stunMagicCookie[3]
}

// validateAttributeBounds 在调用 pion 解码前做官方同款边界校验，防止 16 位长度对齐回绕导致越界读。
func validateAttributeBounds(data []byte) error {
	if len(data) < stunHeaderSize {
		return ErrAttributeBounds
	}
	msgLen := int(data[2])<<8 | int(data[3])
	if msgLen != len(data)-stunHeaderSize || msgLen&3 != 0 {
		return ErrAttributeBounds
	}
	ptr := stunHeaderSize
	end := len(data)
	for ptr < end {
		if end-ptr < 4 {
			return ErrAttributeBounds
		}
		attrLen := int(data[ptr+2])<<8 | int(data[ptr+3])
		aligned := int(PadTo4Bytes(uint16(attrLen)))
		if aligned > end-ptr-4 {
			return ErrAttributeBounds
		}
		attrType := uint16(data[ptr])<<8 | uint16(data[ptr+1])
		value := data[ptr+4 : ptr+4+attrLen]
		if err := validateAttributeSemantics(attrType, value); err != nil {
			return err
		}
		ptr += 4 + aligned
	}
	return nil
}

// validateAttributeSemantics 对齐官方各 StunAttr*::loadFromData 的最小长度校验。
func validateAttributeSemantics(attrType uint16, value []byte) error {
	switch attrType {
	case 0x0009: // ERROR-CODE
		if len(value) < 4 {
			return ErrAttributeBounds
		}
	case 0x0012: // XOR-PEER-ADDRESS
		if len(value) >= 2 {
			switch value[1] {
			case 0x01:
				if len(value) < 8 {
					return ErrAttributeBounds
				}
			case 0x02:
				if len(value) < 20 {
					return ErrAttributeBounds
				}
			}
		}
	case 0x8029, 0x802a: // ICE-CONTROLLED / ICE-CONTROLLING
		if len(value) < 8 {
			return ErrAttributeBounds
		}
	}
	return nil
}

// ParsePacket 解析 STUN 报文；畸形包返回错误且不会 panic（门禁用例 test_stun_attribute_bounds）。
func ParsePacket(data []byte) (*Packet, error) {
	if !IsSTUN(data) {
		return nil, ErrNotSTUN
	}
	if err := validateAttributeBounds(data); err != nil {
		return nil, err
	}
	var msg stun.Message
	if err := msg.UnmarshalBinary(data); err != nil {
		return nil, err
	}
	pkt := &Packet{
		Method: msg.Type.Method,
		Class:  msg.Type.Class,
	}
	pkt.TransactionID = msg.TransactionID

	var username stun.Username
	if err := username.GetFrom(&msg); err == nil {
		pkt.Username = string(username)
	}
	if raw, err := msg.Get(stun.AttrPriority); err == nil && len(raw) >= 4 {
		pkt.Priority = binary.BigEndian.Uint32(raw)
	}
	var xaddr stun.XORMappedAddress
	if err := xaddr.GetFrom(&msg); err == nil {
		pkt.HasXORMappedAddress = true
	}
	return pkt, nil
}
