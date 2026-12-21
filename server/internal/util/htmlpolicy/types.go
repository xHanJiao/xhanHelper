package htmlpolicy

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/html/charset"
	"golang.org/x/text/encoding"
	"golang.org/x/text/unicode/norm"
)

// 硬口径（设计 §4.1 / D16）。
const (
	MaxInputBytes      = 2 << 20
	MaxInlineBytes     = 8 << 20
	MaxDOMDepth        = 256
	MaxDOMNodes        = 200000
	MaxMarkdownRunes   = 500000
	MaxDocTitleRunes   = 50
	MaxArtTitleRunes   = 80
	MaxSummaryRunes    = 200
	SummaryPrefixRunes = 80
)

var (
	ErrEmpty         = errors.New("内容为空")
	ErrTooLarge      = errors.New("内容超过大小上限")
	ErrBinary        = errors.New("看起来是二进制文件，无法作为文本导入")
	ErrBadEncoding   = errors.New("无法识别的文本编码（仅支持 UTF-8，HTML 可通过 meta 声明 GBK/GB18030）")
	ErrTooDeep       = errors.New("HTML 嵌套层级过深（上限 256 层）")
	ErrTooManyNodes  = errors.New("HTML 节点数量过多（上限 200000）")
	ErrInvalidOutput = errors.New("HTML 规范化校验失败")
)

// CanonicalHTML — 只能由 Normalize 产出的规范 HTML；ArtifactRepo 写接口只接受它（编译期挡住任意字符串直写）。
type CanonicalHTML string

// Warning — 导入/清洗的提示项（统一 schema，文档与灵阅共用）。
type Warning struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Count   int    `json:"count"`
}

// Options — 标题提取的可选项。
type Options struct {
	// FallbackTitle — 没有 <title>/<h1> 时的回退标题（导入时传文件名；工具 create 不关心）。
	FallbackTitle string
	// TitleMaxRunes — 标题截断长度（文档 50 / 灵阅 80）。
	TitleMaxRunes int
	// SkipMeta — 跳过标题/摘要提取（仅内部校验用）。
	SkipMeta bool
}

// Result — 一次规范化的产物。
type Result struct {
	HTML     CanonicalHTML
	ImageIDs []string
	Warnings []Warning
	Title    string
	Summary  string
}

type warnCollector struct {
	order []string
	m     map[string]*Warning
}

func newWarnCollector() *warnCollector {
	return &warnCollector{m: map[string]*Warning{}}
}

func (w *warnCollector) add(code, message string, n int) {
	if n <= 0 {
		return
	}
	key := code + "\x00" + message
	if existing, ok := w.m[key]; ok {
		existing.Count += n
		return
	}
	w.m[key] = &Warning{Code: code, Message: message, Count: n}
	w.order = append(w.order, key)
}

func (w *warnCollector) list() []Warning {
	out := make([]Warning, 0, len(w.order))
	for _, k := range w.order {
		out = append(out, *w.m[k])
	}
	return out
}

// DecodeHTML — 原始字节 → UTF-8 字符串（BOM / meta charset / GBK/GB18030 / UTF-16 支持；无声明且非法 UTF-8 拒绝）。
// 调用方应先把解码结果作为 source_html 保存；再做 Normalize。
func DecodeHTML(raw []byte) (string, error) {
	if len(raw) > MaxInputBytes {
		return "", fmt.Errorf("%w（%d 字节，上限 %d）", ErrTooLarge, len(raw), MaxInputBytes)
	}
	if len(raw) == 0 {
		return "", ErrEmpty
	}
	// UTF-8 BOM
	if bytes.HasPrefix(raw, []byte{0xEF, 0xBB, 0xBF}) {
		rest := raw[3:]
		if !utf8.Valid(rest) {
			return "", ErrBadEncoding
		}
		return checkDecodedText(string(rest))
	}
	// UTF-16 BOM
	if bytes.HasPrefix(raw, []byte{0xFF, 0xFE}) || bytes.HasPrefix(raw, []byte{0xFE, 0xFF}) {
		label := "utf-16le"
		if raw[0] == 0xFE {
			label = "utf-16be"
		}
		enc, _ := charset.Lookup(label)
		if enc == nil {
			return "", ErrBadEncoding
		}
		decoded, err := decodeWith(enc, raw)
		if err != nil {
			return "", err
		}
		decoded = strings.TrimPrefix(decoded, "\ufeff")
		return checkDecodedText(decoded)
	}
	label := declaredCharset(raw)
	if label == "" {
		if !utf8.Valid(raw) {
			return "", ErrBadEncoding
		}
		return checkDecodedText(string(raw))
	}
	enc, name := charset.Lookup(label)
	if enc == nil {
		return "", fmt.Errorf("%w：不支持的编码声明 %q", ErrBadEncoding, label)
	}
	if name == "utf-8" || name == "utf8" {
		if !utf8.Valid(raw) {
			return "", ErrBadEncoding
		}
		return checkDecodedText(string(raw))
	}
	decoded, err := decodeWith(enc, raw)
	if err != nil {
		return "", err
	}
	decoded = strings.TrimPrefix(decoded, "\ufeff")
	return checkDecodedText(decoded)
}

func decodeWith(enc encoding.Encoding, raw []byte) (string, error) {
	out, err := io.ReadAll(enc.NewDecoder().Reader(bytes.NewReader(raw)))
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrBadEncoding, err)
	}
	return string(out), nil
}

// checkDecodedText — 解码后字节上限 + 二进制嗅探（NUL / 前 8KB C0 控制字符占比 >2%）。
func checkDecodedText(s string) (string, error) {
	if len(s) > MaxInputBytes {
		return "", fmt.Errorf("%w（解码后 %d 字节，上限 %d）", ErrTooLarge, len(s), MaxInputBytes)
	}
	if strings.IndexByte(s, 0) >= 0 {
		return "", ErrBinary
	}
	head := s
	if len(head) > 8192 {
		head = head[:8192]
	}
	ctrl := 0
	for i := 0; i < len(head); i++ {
		b := head[i]
		if b < 0x20 && b != '\t' && b != '\n' && b != '\r' {
			ctrl++
		}
	}
	// 占比严格 > 2% 才拒（2% 整通过）。
	if len(head) > 0 && ctrl*50 > len(head) {
		return "", ErrBinary
	}
	return s, nil
}

// DecodeMarkdown — Markdown 仅 UTF-8（去 BOM，非法 UTF-8 / 二进制拒绝）。
func DecodeMarkdown(raw []byte) (string, error) {
	if len(raw) > MaxInputBytes {
		return "", fmt.Errorf("%w（%d 字节，上限 %d）", ErrTooLarge, len(raw), MaxInputBytes)
	}
	if len(raw) == 0 {
		return "", ErrEmpty
	}
	if bytes.HasPrefix(raw, []byte{0xEF, 0xBB, 0xBF}) {
		raw = raw[3:]
	}
	if !utf8.Valid(raw) {
		return "", ErrBadEncoding
	}
	return checkDecodedText(string(raw))
}

// declaredCharset — 扫描前 1024 字节里的 <meta charset> / <meta http-equiv=content-type content="...charset=...">。
func declaredCharset(raw []byte) string {
	head := raw
	if len(head) > 1024 {
		head = head[:1024]
	}
	z := html.NewTokenizer(bytes.NewReader(head))
	for {
		switch tt := z.Next(); tt {
		case html.ErrorToken:
			return ""
		case html.StartTagToken, html.SelfClosingTagToken:
			name, hasAttr := z.TagName()
			if !strings.EqualFold(string(name), "meta") {
				break
			}
			var httpEquiv, content, cs string
			for hasAttr {
				var k, v []byte
				k, v, hasAttr = z.TagAttr()
				switch strings.ToLower(string(k)) {
				case "charset":
					cs = strings.ToLower(strings.TrimSpace(string(v)))
				case "http-equiv":
					httpEquiv = strings.ToLower(strings.TrimSpace(string(v)))
				case "content":
					content = strings.ToLower(string(v))
				}
			}
			if cs != "" {
				return cs
			}
			if httpEquiv == "content-type" && content != "" {
				if i := strings.Index(content, "charset="); i >= 0 {
					v := content[i+len("charset="):]
					if j := strings.IndexAny(v, "; \t\r\n"); j >= 0 {
						v = v[:j]
					}
					v = strings.Trim(v, `"'<>`)
					if v != "" {
						return v
					}
				}
			}
		}
	}
}

// truncateRunes — 超过 max 时保留 max-1 个字符 + "…"，结果 ≤ max。
func truncateRunes(s string, max int) string {
	if max <= 0 {
		return s
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-1]) + "…"
}

// cleanMetaText — 去控制字符、折叠空白、NFC。
func cleanMetaText(s string) string {
	s = norm.NFC.String(s)
	var b strings.Builder
	space := false
	for _, r := range s {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			if !space {
				b.WriteByte(' ')
				space = true
			}
			continue
		}
		space = false
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}
