package apidiff

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	// OwnersVersion 是负责卡表当前的格式版本。
	OwnersVersion = 1

	// maxPendingChars 是「去掉标记的条件」最多允许的字符数，和对照测试台的 PendingGo 保持一致。
	maxPendingChars = 200
)

// cardRe 是卡片编号的格式：ZLM- 后面跟不以 0 开头的正整数，和对照测试台的 PendingGo 一致。
var cardRe = regexp.MustCompile(`^ZLM-[1-9][0-9]*$`)

// State 是 Go 版实现某个接口的进度。
type State string

const (
	// StateDone 表示 Go 版已经实现，用例要对 Go 版跑。
	StateDone State = "done"
	// StatePending 表示 Go 版还没实现，用例对 Go 版跳过并写明负责卡。
	StatePending State = "pending"
	// StateNever 表示这个接口永远不做（比如 ONVIF），用例对 Go 版跳过并写明原因。
	StateNever State = "never"
)

// Owner 登记一个接口由哪张卡负责以及实现进度。
type Owner struct {
	// Card 是负责实现这个接口的卡，格式 ZLM-12；永不实现的接口可以不写。
	Card string `json:"card,omitempty"`
	// Pending 非空表示 Go 版还没实现，内容是「去掉这条登记的条件」；实现这个接口的卡负责删掉这个字段。
	Pending string `json:"pending,omitempty"`
	// Never 非空表示这个接口永远不做，内容是原因（比如 AGENTS.md 规定永久不做 ONVIF）。
	Never string `json:"never,omitempty"`
}

// State 返回这条登记表示的实现进度。
func (o Owner) State() State {
	switch {
	case o.Pending != "":
		return StatePending
	case o.Never != "":
		return StateNever
	}
	return StateDone
}

// Owners 是全部接口的负责卡登记，键是接口名。
type Owners struct {
	Version int              `json:"version"`
	APIs    map[string]Owner `json:"apis"`
}

// LoadOwners 读取并校验负责卡表文件，校验时对照规格表里的接口集合。
func LoadOwners(path string, spec Spec) (Owners, error) {
	data, err := readLimited(path)
	if err != nil {
		return Owners{}, err
	}
	return ParseOwners(data, spec)
}

// ParseOwners 解析并校验负责卡表：不认识的字段、末尾多余内容都算错。
func ParseOwners(data []byte, spec Spec) (Owners, error) {
	var o Owners
	if err := decodeStrict(data, &o); err != nil {
		return Owners{}, fmt.Errorf("负责卡表: %w", err)
	}
	if err := o.Validate(spec); err != nil {
		return Owners{}, err
	}
	return o, nil
}

// MarshalOwners 把负责卡表写成固定格式的 JSON；键按字节序排列，便于审查差异。
func MarshalOwners(o Owners) ([]byte, error) {
	return marshalIndent(o)
}

// Validate 检查负责卡表：每个接口恰好一条登记，没有多余的；每条登记自洽。
func (o Owners) Validate(spec Spec) error {
	if o.Version != OwnersVersion {
		return fmt.Errorf("负责卡表版本是 %d，应为 %d", o.Version, OwnersVersion)
	}
	for _, a := range spec.APIs {
		if _, ok := o.APIs[a.Name]; !ok {
			return fmt.Errorf("接口 %s 没有登记负责卡", a.Name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(o.APIs)) {
		if _, ok := spec.Find(name); !ok {
			return fmt.Errorf("负责卡表里的 %q 不在规格表里", name)
		}
		if err := o.APIs[name].validate(); err != nil {
			return fmt.Errorf("接口 %s: %w", name, err)
		}
	}
	return nil
}

// validate 检查一条登记：待实现和永不实现不能同时写；永不实现的原因不能是空白也不能过长，卡号可以不写；
// 其余登记必须有合法的卡号，待实现的条件不能是空白，也不能超过 maxPendingChars 个字符。
func (o Owner) validate() error {
	if o.Pending != "" && o.Never != "" {
		return errors.New("pending 和 never 不能同时写")
	}
	if o.Never != "" {
		if strings.TrimSpace(o.Never) == "" || len(o.Never) > maxTextLen {
			return fmt.Errorf("never 不能是空白，也不能超过 %d 字节", maxTextLen)
		}
		if o.Card == "" {
			return nil
		}
	}
	if !cardRe.MatchString(o.Card) {
		return fmt.Errorf("卡片编号 %q 不合法，必须形如 ZLM-12", o.Card)
	}
	if o.Pending != "" && (strings.TrimSpace(o.Pending) == "" || utf8.RuneCountInString(o.Pending) > maxPendingChars) {
		return fmt.Errorf("pending 不能是空白，也不能超过 %d 个字符", maxPendingChars)
	}
	return nil
}

// Lookup 返回接口的登记；没有登记返回 false。
func (o Owners) Lookup(name string) (Owner, bool) {
	own, ok := o.APIs[name]
	return own, ok
}
