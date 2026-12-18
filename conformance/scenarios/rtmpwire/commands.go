package rtmpwire

import "strconv"

// 用例里常用的固定取值。
const (
	// DefaultApp 是用例里默认使用的应用名。
	DefaultApp = "live"

	// MediaStream 是 createStream 之后媒体所在的消息流 ID。
	MediaStream = 1
)

// Command 编码一条 AMF0 命令：命令名、事务 ID 加后续参数。
func Command(name string, txid float64, args ...[]byte) []byte {
	return Cat(Str(name), Num(txid), Cat(args...))
}

// ConnectObj 编码 connect 命令的参数对象：app 和 tcUrl 之外的键值对由 extra 追加。
func ConnectObj(app, tcURL string, extra ...Pair) []byte {
	pairs := []Pair{P("app", Str(app)), P("tcUrl", Str(tcURL))}
	return Obj(append(pairs, extra...)...)
}

// ConnectCmd 编码标准的 connect 命令（事务 ID 1）。
func ConnectCmd(app string, extra ...Pair) []byte {
	return Command("connect", 1, ConnectObj(app, "rtmp://127.0.0.1/"+app, extra...))
}

// CreateStreamCmd 编码 createStream 命令。
func CreateStreamCmd(txid float64) []byte { return Command("createStream", txid, Null()) }

// PublishCmd 编码 publish 命令。
func PublishCmd(txid float64, name, kind string) []byte {
	return Command("publish", txid, Null(), Str(name), Str(kind))
}

// PlayCmd 编码 play 命令（起播位置取默认的 -2，表示先找直播再找录像）。
func PlayCmd(txid float64, name string) []byte {
	return Command("play", txid, Null(), Str(name), Num(-2))
}

// DeleteStreamCmd 编码 deleteStream 命令。
func DeleteStreamCmd(txid float64, stream float64) []byte {
	return Command("deleteStream", txid, Null(), Num(stream))
}

// SetDataFrame 编码 @setDataFrame 数据消息：先是 @setDataFrame，再是 onMetaData 和元数据对象。
func SetDataFrame(meta []byte) []byte {
	return Cat(Str("@setDataFrame"), Str("onMetaData"), meta)
}

// StreamName 返回名字加序号的流名，方便同一个用例里开多条互不相干的流。
func StreamName(base string, n int) string { return base + "_" + strconv.Itoa(n) }

// HandshakeSimple 用简单握手完成握手。
func (s *Session) HandshakeSimple() { s.Handshake(SimpleC1()) }

// Connect 发标准 connect 命令并把回复记成名为 connect 的阶段。
func (s *Session) Connect(app string, extra ...Pair) {
	s.SendCmd(0, ConnectCmd(app, extra...))
	s.Drain("connect")
}

// Setup 完成简单握手和 connect，是多数用例的起点。
func (s *Session) Setup() {
	s.HandshakeSimple()
	s.Connect(DefaultApp)
}
