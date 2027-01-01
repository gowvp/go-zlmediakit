package flv

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// ErrShortFLV 表示输入在 FLV 结构中途结束。
var ErrShortFLV = errors.New("flv: 数据被截断")

// Handler 是 FlvPlayer 解析出的一个 RTMP 风格包（与推流端 TypeAudio/TypeVideo/TypeData 一致）。
type Handler func(pkt *rtmp.Packet) error

// Player 通过 HTTP 拉取 FLV 直播并按标签回调，供拉流代理等模块复用。
type Player struct {
	client     *http.Client
	OnBodyRead func(int)
}

// NewPlayer 创建播放器；client 为 nil 时用默认 HTTP 客户端。
func NewPlayer(client *http.Client) *Player {
	if client == nil {
		client = http.DefaultClient
	}
	return &Player{client: client}
}

// Play 请求 url 并在响应体上解析 FLV；ctx 取消时会中止请求。
func (p *Player) Play(ctx context.Context, url string, fn Handler) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }() // 尽力清理：读完后释放连接
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096)) // 尽力清理：错误体仅用于报错文字，读失败则用空串
		return fmt.Errorf("flv: HTTP %d %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	var reader io.Reader = resp.Body
	if p.OnBodyRead != nil {
		reader = observedReader{reader, p.OnBodyRead}
	}
	return ParseStream(reader, fn)
}

// ParseStream 从 r 读取完整 FLV 流并对每个音视频/脚本标签调用 fn（跳过文件头与 PreviousTagSize）。
func ParseStream(r io.Reader, fn Handler) error {
	var hdr [fileHeaderLen + prevTagLen]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return err
	}
	if string(hdr[:3]) != "FLV" {
		return errors.New("flv: 不是 FLV 文件头")
	}
	for {
		var th [tagHeaderLen]byte
		if _, err := io.ReadFull(r, th[:]); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		size := int(th[1])<<16 | int(th[2])<<8 | int(th[3])
		if size < 0 {
			return ErrShortFLV
		}
		body := make([]byte, size)
		if _, err := io.ReadFull(r, body); err != nil {
			return err
		}
		var prev [prevTagLen]byte
		if _, err := io.ReadFull(r, prev[:]); err != nil {
			return err
		}
		typ := th[0]
		rt := typ
		if typ == typeScriptData {
			rt = rtmp.TypeData
		}
		ts := uint32(th[4])<<16 | uint32(th[5])<<8 | uint32(th[6]) | uint32(th[7])<<24
		pkt := &rtmp.Packet{Type: rt, Timestamp: ts, Payload: body}
		if err := fn(pkt); err != nil {
			return err
		}
	}
}

// ParseStarPts 解析 starPts 查询参数，非法或缺失时返回 0。
func ParseStarPts(raw string) uint32 {
	if raw == "" {
		return 0
	}
	n, err := strconv.ParseUint(raw, 10, 32)
	if err != nil {
		return 0
	}
	return uint32(n)
}

type observedReader struct {
	io.Reader
	observe func(int)
}

// Read 统计实际读入的媒体数据，不改变原始读取结果。
func (r observedReader) Read(b []byte) (int, error) {
	n, err := r.Reader.Read(b)
	r.observe(n)
	return n, err
}
