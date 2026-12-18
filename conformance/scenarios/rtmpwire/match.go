package rtmpwire

// IsCmd 返回一个判断函数：消息是名为 name 的 AMF0 命令（命令名是负载里第一个字符串）。
func IsCmd(name string) func(Message) bool {
	return func(m Message) bool {
		if m.Type != TypeCmd {
			return false
		}
		v := Decode(m.Payload)
		return len(v) > 0 && v[0] == name
	}
}

// IsStatus 返回一个判断函数：消息是 onStatus 命令，并且状态对象里的 code 等于 code。
func IsStatus(code string) func(Message) bool {
	return func(m Message) bool { return statusCode(m) == code }
}

// IsAnyStatus 判断消息是不是 onStatus 命令（不看状态码）。
func IsAnyStatus(m Message) bool { return IsCmd("onStatus")(m) }

// statusCode 取 onStatus 消息里状态对象的 code；不是 onStatus 或没有 code 时返回空串。
func statusCode(m Message) string {
	if m.Type != TypeCmd {
		return ""
	}
	v := Decode(m.Payload)
	if len(v) < 4 || v[0] != "onStatus" {
		return ""
	}
	obj, ok := v[3].(map[string]any)
	if !ok {
		return ""
	}
	code, _ := obj["code"].(string)
	return code
}

// Saw 返回会话是否收到过状态码为 code 的 onStatus。
func (s *Session) Saw(code string) bool { return s.statuses[code] }

// Closed 返回服务端是否已经断开了这条连接（Drain 里观察到的）。
func (s *Session) Closed() bool { return s.closed }
