package htmlpolicy

import (
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/tdewolff/parse/v2"
	"github.com/tdewolff/parse/v2/css"
)

type cssTok struct {
	tt css.TokenType
	s  string
}

// CleanCSS — 用 CSS tokenizer 清洗 <style> 文本 / style 属性：
// 去 @import/@namespace/@document、expression()/behavior/-moz-binding、image-set()/src()，
// 所有 url() 只放行 data:image/(png|jpeg|gif|webp|avif);base64 与 data:font/woff|woff2|ttf|otf。
// 返回清洗后的文本与被移除的可疑构造数量（warning 计数）。字符串/属性选择器里的 "url(" 不受影响。
func CleanCSS(s string) (string, int) {
	if strings.TrimSpace(s) == "" {
		return s, 0
	}
	l := css.NewLexer(parse.NewInputString(s))
	toks := make([]cssTok, 0, 32)
	for {
		tt, data := l.Next()
		if tt == css.ErrorToken {
			break
		}
		if tt == css.CommentToken {
			continue // 注释直接去掉，避免藏在注释里的规则干扰视觉
		}
		toks = append(toks, cssTok{tt: tt, s: string(data)})
	}
	var b strings.Builder
	removed := 0
	i := 0
	for i < len(toks) {
		t := toks[i]
		if t.tt == css.IdentToken && atDeclStart(toks, i) {
			name := strings.ToLower(cssUnescape(t.s))
			if name == "behavior" || name == "-moz-binding" || name == "-webkit-binding" || name == "-o-link" || name == "-o-link-source" {
				// 整个声明丢到 ; 或 } 之前（保留 ; / }）
				i++
				for i < len(toks) && toks[i].tt != css.SemicolonToken && toks[i].tt != css.RightBraceToken {
					i++
				}
				removed++
				continue
			}
		}
		switch t.tt {
		case css.AtKeywordToken:
			name := strings.ToLower(cssUnescape(t.s))
			if name == "@import" || name == "@namespace" || name == "@document" {
				i = skipAtRule(toks, i)
				removed++
				continue
			}
			b.WriteString(t.s)
			i++
		case css.URLToken:
			inner := urlTokenInner(t.s)
			if !allowedCSSURL(cssUnescape(strings.TrimSpace(inner))) {
				b.WriteString("none")
				removed++
			} else {
				b.WriteString(t.s)
			}
			i++
		case css.BadURLToken, css.BadStringToken:
			// 畸形 URL/字符串（如嵌套括号的 url(javascript:…)）一律抹掉，不能让解析器差异漏过去。
			b.WriteString("none")
			removed++
			i++
		case css.FunctionToken:
			name := strings.ToLower(cssUnescape(strings.TrimSuffix(t.s, "(")))
			switch name {
			case "url", "expression", "image-set", "-webkit-image-set", "src":
				start := i
				i++
				depth := 1
				var arg strings.Builder
				for i < len(toks) && depth > 0 {
					x := toks[i]
					switch x.tt {
					case css.FunctionToken, css.LeftParenthesisToken:
						depth++
					case css.RightParenthesisToken:
						depth--
					}
					if depth > 0 {
						arg.WriteString(x.s)
					}
					i++
				}
				if name == "url" {
					raw := cssUnescape(strings.TrimSpace(trimCSSQuotes(arg.String())))
					if allowedCSSURL(raw) {
						for j := start; j < i; j++ {
							b.WriteString(toks[j].s)
						}
					} else {
						b.WriteString("none")
						removed++
					}
				} else if name == "expression" {
					// 去掉整个函数调用
					removed++
				} else {
					b.WriteString("none")
					removed++
				}
			default:
				b.WriteString(t.s)
				i++
			}
		default:
			b.WriteString(t.s)
			i++
		}
	}
	return b.String(), removed
}

func atDeclStart(toks []cssTok, idx int) bool {
	for j := idx - 1; j >= 0; j-- {
		switch toks[j].tt {
		case css.WhitespaceToken:
			continue
		case css.LeftBraceToken, css.SemicolonToken, css.RightBraceToken:
			return true
		default:
			return false
		}
	}
	return true
}

// skipAtRule — 跳过 @import 等 at 规则：到 ; 或配平的 {…} 块为止（不吞掉外层的 }）。
func skipAtRule(toks []cssTok, i int) int {
	i++ // @keyword
	for i < len(toks) {
		switch toks[i].tt {
		case css.LeftBraceToken:
			depth := 1
			i++
			for i < len(toks) && depth > 0 {
				if toks[i].tt == css.LeftBraceToken {
					depth++
				} else if toks[i].tt == css.RightBraceToken {
					depth--
				}
				i++
			}
			return i
		case css.SemicolonToken:
			return i + 1
		case css.RightBraceToken:
			return i
		}
		i++
	}
	return i
}

func urlTokenInner(s string) string {
	s = strings.TrimSpace(s)
	l := strings.ToLower(s)
	if strings.HasPrefix(l, "url(") && strings.HasSuffix(s, ")") {
		return s[4 : len(s)-1]
	}
	return s
}

func trimCSSQuotes(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'')) {
		return s[1 : len(s)-1]
	}
	return s
}

func isHexByte(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

// cssUnescape — 解开 CSS 转义（\72 → r、\000072 → r、\<newline> 续行）。
func cssUnescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] != '\\' {
			b.WriteByte(s[i])
			i++
			continue
		}
		i++
		if i >= len(s) {
			break
		}
		if s[i] == '\n' || s[i] == '\r' || s[i] == '\f' {
			if s[i] == '\r' && i+1 < len(s) && s[i+1] == '\n' {
				i += 2
			} else {
				i++
			}
			continue
		}
		if isHexByte(s[i]) {
			j := i
			for j < len(s) && j < i+6 && isHexByte(s[j]) {
				j++
			}
			v, err := strconv.ParseUint(s[i:j], 16, 32)
			if err != nil || v == 0 || v > 0x10FFFF || (v >= 0xD800 && v <= 0xDFFF) {
				b.WriteRune('\uFFFD')
			} else {
				b.WriteRune(rune(v))
			}
			if j < len(s) && (s[j] == ' ' || s[j] == '\t' || s[j] == '\n' || s[j] == '\r' || s[j] == '\f') {
				if s[j] == '\r' && j+1 < len(s) && s[j+1] == '\n' {
					j += 2
				} else {
					j++
				}
			}
			i = j
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

// dataURLParts — 解析 data: URL（只接受带 media 的 base64/非 base64 表单），返回 media 与是否 base64 + payload。
func dataURLParts(v string) (media string, base64 bool, payload string, ok bool) {
	l := strings.ToLower(strings.TrimSpace(v))
	if !strings.HasPrefix(l, "data:") {
		return "", false, "", false
	}
	rest := l[len("data:"):]
	comma := strings.IndexByte(rest, ',')
	if comma < 0 {
		return "", false, "", false
	}
	meta := rest[:comma]
	orig := strings.TrimSpace(v)
	origRest := orig[len("data:"):]
	payload = origRest[comma+1:]
	params := strings.Split(meta, ";")
	media = params[0]
	for _, p := range params[1:] {
		if p == "base64" {
			base64 = true
		} else if p != "" {
			return "", false, "", false
		}
	}
	return media, base64, payload, true
}

func validBase64Payload(p string) bool {
	if p == "" {
		return false
	}
	for i := 0; i < len(p); i++ {
		c := p[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '+' || c == '/' || c == '=' || c == '\n' || c == '\r' || c == ' ' || c == '\t' {
			continue
		}
		return false
	}
	return true
}

var rasterImageMedia = map[string]bool{
	"image/png": true, "image/jpeg": true, "image/jpg": true,
	"image/gif": true, "image/webp": true, "image/avif": true,
}

var fontMedia = map[string]bool{
	"font/woff": true, "font/woff2": true, "font/ttf": true, "font/otf": true,
	"application/font-woff": true, "application/x-font-woff": true, "application/x-font-ttf": true,
	"application/x-font-otf": true, "application/vnd.ms-fontobject": false,
}

// isAllowedDataImage — data:image/(png|jpeg|gif|webp|avif);base64,...（不含 svg）。
func isAllowedDataImage(v string) bool {
	media, b64, payload, ok := dataURLParts(v)
	if !ok || !rasterImageMedia[media] || !b64 {
		return false
	}
	return validBase64Payload(payload)
}

// isAllowedDataMedia — <video>/<audio>/<source> 的 data:audio/* 或 data:video/*（base64）。
func isAllowedDataMedia(v string) bool {
	media, b64, payload, ok := dataURLParts(v)
	if !ok || !b64 {
		return false
	}
	if !(strings.HasPrefix(media, "audio/") || strings.HasPrefix(media, "video/")) {
		return false
	}
	if len(media) > 64 || strings.ContainsAny(media, " \t\r\n") {
		return false
	}
	return validBase64Payload(payload)
}

// allowedCSSURL — CSS url() 只允许 data:image 栅格 base64 与 data:font/woff|woff2|ttf|otf。
func allowedCSSURL(v string) bool {
	if isAllowedDataImage(v) {
		return true
	}
	media, b64, payload, ok := dataURLParts(v)
	if !ok || !fontMedia[media] {
		return false
	}
	if b64 {
		return validBase64Payload(payload)
	}
	return payload != ""
}

// isAllowedImageRef — 纯格式检查：image:<uuid>（规范化为小写）。归属/存在性由调用方查库。
func isAllowedImageRef(v string) (string, bool) {
	s := strings.TrimSpace(v)
	if len(s) <= len("image:") || !strings.EqualFold(s[:len("image:")], "image:") {
		return "", false
	}
	id := strings.ToLower(strings.TrimSpace(s[len("image:"):]))
	if len(id) != 36 || id[8] != '-' || id[13] != '-' || id[18] != '-' || id[23] != '-' {
		return "", false
	}
	if _, err := uuid.Parse(id); err != nil {
		return "", false
	}
	return "image:" + id, true
}

// trimURLProbe — 去掉前导空白与控制字符，用于 scheme 判定（防 "java\nscript:" 之类的绕过）。
func trimURLProbe(v string) string {
	var b strings.Builder
	for _, r := range v {
		if r <= 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	return strings.ToLower(b.String())
}
