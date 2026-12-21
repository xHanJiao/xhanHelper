package htmlpolicy

import (
	"path"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// 导入 Markdown 的原始 HTML 白名单（无属性保留）。
var mdHTMLWhitelist = map[string]bool{
	"br": true, "sub": true, "sup": true, "kbd": true, "mark": true, "details": true, "summary": true,
}

// CleanMarkdown — 导入 Markdown（文档）的静态清洗：
//   - 代码块 / 行内代码原样保留（不改写、不报 warning）
//   - 原始 HTML 白名单（br/sub/sup/kbd/mark/details/summary）保留标签、剥属性；其余转义为文本 + warning
//   - 图片：仅保留自有 /images/<file> 与 ≤2MB 的栅格 data:image base64；外链/相对/svg/大图改写为 alt + warning
//   - 链接：javascript:/data:/vbscript: 剔除链接改纯文本 + warning；外链保留 + warning
//   - front matter / wikilink / CRLF 不改写
func CleanMarkdown(src string) (string, []Warning) {
	wc := newWarnCollector()
	defs := mdCollectReferenceDefs(src)
	var out strings.Builder
	n := len(src)
	i := 0
	atLineStart := true
	prevLineBlank := true
	inIndentedCode := false
	lineHasContent := false
	for i < n {
		// ---- 行首：围栏代码块 / 缩进代码 / 链接引用定义 ----
		if atLineStart {
			if fenceCh, fenceLen, ok := mdFenceOpen(src, i); ok {
				end := mdFenceEnd(src, i, fenceCh, fenceLen)
				out.WriteString(src[i:end])
				i = end
				atLineStart = true
				prevLineBlank = true
				inIndentedCode = false
				lineHasContent = false
				continue
			}
			// 缩进代码块不能打断段落（CommonMark 懒续行）：只有空闲行之后/已在缩进代码块中才按代码整行保留。
			if mdIndentedCodeLine(src, i) && (inIndentedCode || prevLineBlank) {
				end := i
				for end < n && src[end] != '\n' {
					end++
				}
				lineText := src[i:end]
				if end < n {
					end++
				}
				out.WriteString(src[i:end])
				i = end
				atLineStart = true
				prevLineBlank = strings.TrimSpace(strings.TrimRight(lineText, "\r")) == ""
				inIndentedCode = true
				lineHasContent = false
				continue
			}
			if consumed, repl, handled := mdDefinitionLine(src, i, wc); handled {
				out.WriteString(repl)
				i += consumed
				atLineStart = true
				prevLineBlank = false
				inIndentedCode = false
				lineHasContent = false
				continue
			}
		}

		c := src[i]
		if c == '\n' {
			out.WriteByte(c)
			i++
			atLineStart = true
			prevLineBlank = !lineHasContent
			lineHasContent = false
			continue
		}
		if c == ' ' || c == '\t' {
			out.WriteByte(c)
			i++
			continue
		}
		atLineStart = false
		inIndentedCode = false
		lineHasContent = true

		// 行内代码
		if c == '`' {
			j := i
			for j < n && src[j] == '`' {
				j++
			}
			runLen := j - i
			if end := mdInlineCodeEnd(src, j, runLen); end > 0 {
				out.WriteString(src[i:end])
				i = end
				continue
			}
			out.WriteString(src[i:j])
			i = j
			continue
		}
		// 图片 ![alt](dest) / 引用式图片 ![alt][ref]
		if c == '!' && i+1 < n && src[i+1] == '[' {
			if consumed, repl, handled := mdParseImage(src, i, wc, defs); handled {
				out.WriteString(repl)
				i += consumed
				continue
			}
		}
		// 链接 [text](dest)
		if c == '[' {
			if consumed, repl, handled := mdParseLink(src, i, wc); handled {
				out.WriteString(repl)
				i += consumed
				continue
			}
		}
		// 原始 HTML / 自动链接
		if c == '<' {
			if consumed, repl, handled := mdParseAngle(src, i, wc); handled {
				out.WriteString(repl)
				i += consumed
				continue
			}
		}
		out.WriteByte(c)
		i++
	}
	return out.String(), wc.list()
}

// ---------- 代码块 / 行内代码 ----------

func mdFenceOpen(src string, i int) (byte, int, bool) {
	j := i
	spaces := 0
	for j < len(src) && src[j] == ' ' && spaces < 4 {
		j++
		spaces++
	}
	if spaces > 3 || j >= len(src) {
		return 0, 0, false
	}
	ch := src[j]
	if ch != '`' && ch != '~' {
		return 0, 0, false
	}
	k := j
	for k < len(src) && src[k] == ch {
		k++
	}
	if k-j < 3 {
		return 0, 0, false
	}
	// 反引号围栏的 info string 不允许含反引号（CommonMark）
	if ch == '`' {
		lineEnd := k
		for lineEnd < len(src) && src[lineEnd] != '\n' {
			lineEnd++
		}
		if strings.ContainsRune(src[k:lineEnd], '`') {
			return 0, 0, false
		}
	}
	return ch, k - j, true
}

func mdFenceEnd(src string, start int, ch byte, length int) int {
	// 跳过开围栏行
	i := start
	for i < len(src) && src[i] != '\n' {
		i++
	}
	if i < len(src) {
		i++
	}
	for i < len(src) {
		lineStart := i
		j := i
		spaces := 0
		for j < len(src) && src[j] == ' ' && spaces < 4 {
			j++
			spaces++
		}
		if spaces <= 3 && j < len(src) && src[j] == ch {
			k := j
			for k < len(src) && src[k] == ch {
				k++
			}
			rest := k
			for rest < len(src) && (src[rest] == ' ' || src[rest] == '\t' || src[rest] == '\r') {
				rest++
			}
			if k-j >= length && (rest >= len(src) || src[rest] == '\n') {
				// 包含收尾行
				if rest < len(src) {
					rest++
				}
				return rest
			}
		}
		// 下一行
		i = lineStart
		for i < len(src) && src[i] != '\n' {
			i++
		}
		if i < len(src) {
			i++
		}
	}
	return len(src)
}

func mdIndentedCodeLine(src string, i int) bool {
	if i+4 <= len(src) && src[i:i+4] == "    " {
		return true
	}
	return i < len(src) && src[i] == '\t'
}

func mdInlineCodeEnd(src string, start, runLen int) int {
	for i := start; i < len(src); i++ {
		if src[i] != '`' {
			continue
		}
		j := i
		for j < len(src) && src[j] == '`' {
			j++
		}
		if j-i == runLen {
			return j
		}
		i = j - 1
	}
	return 0
}

// ---------- 图片 / 链接 ----------

// mdScanBracket — 从 '[' 开始找配对的 ']'（处理反斜杠转义与嵌套方括号）。
func mdScanBracket(src string, open int) int {
	depth := 0
	for i := open; i < len(src); i++ {
		switch src[i] {
		case '\\':
			i++
		case '[':
			depth++
		case ']':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// mdScanParenDest — 解析 '(' 之后的 destination/title 到配对 ')'，返回结束位置（含 ')'）与原始 destination。
func mdScanParenDest(src string, openParen int) (end int, dest string, ok bool) {
	i := openParen + 1
	n := len(src)
	for i < n && (src[i] == ' ' || src[i] == '\t' || src[i] == '\n' || src[i] == '\r') {
		i++
	}
	if i >= n {
		return 0, "", false
	}
	if src[i] == '<' {
		i++
		start := i
		for i < n && src[i] != '>' && src[i] != '\n' {
			if src[i] == '\\' && i+1 < n {
				i += 2
				continue
			}
			i++
		}
		if i >= n || src[i] != '>' {
			return 0, "", false
		}
		dest = src[start:i]
		i++
	} else {
		start := i
		depth := 0
		for i < n {
			c := src[i]
			if c == '\\' && i+1 < n {
				i += 2
				continue
			}
			if c == '(' {
				depth++
				i++
				continue
			}
			if c == ')' {
				if depth == 0 {
					break
				}
				depth--
				i++
				continue
			}
			if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
				break
			}
			i++
		}
		dest = src[start:i]
	}
	// 跳过空白与可选 title
	for i < n && (src[i] == ' ' || src[i] == '\t' || src[i] == '\n' || src[i] == '\r') {
		i++
	}
	if i < n && src[i] != ')' {
		quote := src[i]
		var closeQuote byte
		switch quote {
		case '"', '\'':
			closeQuote = quote
		case '(':
			closeQuote = ')'
		default:
			return 0, "", false
		}
		i++
		for i < n && src[i] != closeQuote {
			if src[i] == '\\' && i+1 < n {
				i += 2
				continue
			}
			i++
		}
		if i >= n {
			return 0, "", false
		}
		i++
		for i < n && (src[i] == ' ' || src[i] == '\t' || src[i] == '\n' || src[i] == '\r') {
			i++
		}
	}
	if i >= n || src[i] != ')' {
		return 0, "", false
	}
	return i + 1, dest, true
}

// mdUnescapeDest — 去掉 Markdown 反斜杠转义（用于 scheme/策略判定，不改写保留的原文）。
func mdUnescapeDest(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func mdParseImage(src string, start int, wc *warnCollector, defs map[string]string) (consumed int, repl string, handled bool) {
	closeBracket := mdScanBracket(src, start+1)
	if closeBracket < 0 || closeBracket+1 >= len(src) {
		return 0, "", false
	}
	alt := src[start+2 : closeBracket]
	cleanAlt := mdCleanInlineHTML(alt, wc)
	next := src[closeBracket+1]
	if next == '(' {
		end, destRaw, ok := mdScanParenDest(src, closeBracket+1)
		if !ok {
			return 0, "", false
		}
		dest := mdUnescapeDest(strings.TrimSpace(destRaw))
		if mdAllowedImageDest(dest) {
			return end - start, "![" + cleanAlt + "]" + src[closeBracket+1:end], true
		}
		wc.add("removed_external_image", "已移除外链/相对路径/不合规的 Markdown 图片（改写为 alt 文本）", 1)
		return end - start, cleanAlt, true
	}
	// 引用式图片：![alt][ref] / ![alt][] / ![alt]
	var end int
	refLabel := ""
	if next == '[' {
		refEnd := mdScanRefLabel(src, closeBracket+1)
		if refEnd < 0 {
			return 0, "", false
		}
		refLabel = src[closeBracket+2 : refEnd]
		if strings.TrimSpace(refLabel) == "" {
			refLabel = alt
		}
		end = refEnd + 1
	} else {
		refLabel = alt
		end = closeBracket + 1
	}
	dest, ok := defs[mdNormalizeRefLabel(refLabel)]
	if !ok {
		return 0, "", false
	}
	if mdAllowedImageDest(dest) {
		return end - start, "![" + cleanAlt + "]" + src[closeBracket+1:end], true
	}
	wc.add("removed_external_image", "已移除外链/相对路径/不合规的 Markdown 图片（改写为 alt 文本）", 1)
	return end - start, cleanAlt, true
}

// mdScanRefLabel — 从 '[' 开始找引用标签的 ']'（不支持嵌套/换行，支持反斜杠转义）。
func mdScanRefLabel(src string, open int) int {
	if open >= len(src) || src[open] != '[' {
		return -1
	}
	for i := open + 1; i < len(src); i++ {
		switch src[i] {
		case '\\':
			i++
		case '\n', '\r':
			return -1
		case ']':
			return i
		}
	}
	return -1
}

// mdCleanInlineHTML — 处理跳过的内联片段（图片 alt / 链接 label）里的原始 HTML：
// 白名单标签保留（剥属性），其余 HTML 标签/注释转义为文本并计 warning。
func mdCleanInlineHTML(s string, wc *warnCollector) string {
	if !strings.Contains(s, "<") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] != '<' {
			b.WriteByte(s[i])
			i++
			continue
		}
		if consumed, repl, handled := mdParseAngle(s, i, wc); handled {
			b.WriteString(repl)
			i += consumed
			continue
		}
		b.WriteByte('<')
		i++
	}
	return b.String()
}

// mdCollectReferenceDefs — 预扫全文的链接引用定义（[label]: dest），跳过围栏代码块；供引用式图片校验。
func mdCollectReferenceDefs(src string) map[string]string {
	defs := map[string]string{}
	n := len(src)
	i := 0
	var fenceCh byte
	fenceLen := 0
	for i < n {
		lineEnd := i
		for lineEnd < n && src[lineEnd] != '\n' {
			lineEnd++
		}
		line := strings.TrimRight(src[i:lineEnd], "\r")
		if fenceCh != 0 {
			if mdFenceCloseLine(line, fenceCh, fenceLen) {
				fenceCh = 0
				fenceLen = 0
			}
		} else if ch, l, ok := mdFenceOpen(line, 0); ok {
			fenceCh, fenceLen = ch, l
		} else if label, dest, ok := mdParseRefDefLine(line); ok {
			defs[mdNormalizeRefLabel(label)] = dest
		}
		i = lineEnd
		if i < n {
			i++
		}
	}
	return defs
}

func mdFenceCloseLine(line string, ch byte, length int) bool {
	j := 0
	spaces := 0
	for j < len(line) && line[j] == ' ' && spaces < 4 {
		j++
		spaces++
	}
	if spaces > 3 || j >= len(line) || line[j] != ch {
		return false
	}
	k := j
	for k < len(line) && line[k] == ch {
		k++
	}
	if k-j < length {
		return false
	}
	return strings.TrimSpace(line[k:]) == ""
}

func mdParseRefDefLine(line string) (label, dest string, ok bool) {
	j := 0
	spaces := 0
	for j < len(line) && line[j] == ' ' && spaces < 4 {
		j++
		spaces++
	}
	if spaces > 3 || j >= len(line) || line[j] != '[' {
		return "", "", false
	}
	start := j + 1
	k := start
	for k < len(line) {
		if line[k] == '\\' && k+1 < len(line) {
			k += 2
			continue
		}
		if line[k] == ']' {
			break
		}
		k++
	}
	if k >= len(line) || k+1 >= len(line) || line[k+1] != ':' {
		return "", "", false
	}
	label = line[start:k]
	d := k + 2
	for d < len(line) && (line[d] == ' ' || line[d] == '\t') {
		d++
	}
	if d >= len(line) {
		return "", "", false
	}
	if line[d] == '<' {
		end := strings.IndexByte(line[d+1:], '>')
		if end < 0 {
			return "", "", false
		}
		dest = line[d+1 : d+1+end]
		rest := strings.TrimSpace(line[d+2+end:])
		if rest != "" && rest[0] != '"' && rest[0] != '\'' && rest[0] != '(' {
			return "", "", false
		}
	} else {
		e := d
		for e < len(line) && line[e] != ' ' && line[e] != '\t' {
			e++
		}
		dest = line[d:e]
		rest := strings.TrimSpace(line[e:])
		if rest != "" && rest[0] != '"' && rest[0] != '\'' && rest[0] != '(' {
			return "", "", false
		}
	}
	if strings.TrimSpace(label) == "" || dest == "" {
		return "", "", false
	}
	return label, mdUnescapeDest(dest), true
}

func mdNormalizeRefLabel(label string) string {
	return strings.ToLower(strings.Join(strings.Fields(label), " "))
}

func mdAllowedImageDest(dest string) bool {
	if dest == "" {
		return false
	}
	if strings.ContainsAny(dest, "\\") || hasControlChar(dest) {
		return false
	}
	// 自有图床图片：/images/<file>
	if strings.HasPrefix(dest, "/images/") {
		rest := strings.TrimPrefix(dest, "/images/")
		if rest == "" || rest == "." || rest == ".." || strings.Contains(rest, "..") || strings.Contains(rest, "/") {
			return false
		}
		for _, r := range rest {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-' || r == '%') {
				return false
			}
		}
		return true
	}
	// data:image 栅格 base64 ≤2MB
	if isAllowedDataImage(dest) {
		_, _, payload, _ := dataURLParts(dest)
		clean := strings.Map(func(r rune) rune {
			if r == '\n' || r == '\r' || r == ' ' || r == '\t' {
				return -1
			}
			return r
		}, payload)
		if clean == "" {
			return false
		}
		decodedLen := len(clean) * 3 / 4
		if strings.HasSuffix(clean, "==") {
			decodedLen -= 2
		} else if strings.HasSuffix(clean, "=") {
			decodedLen--
		}
		return decodedLen >= 0 && decodedLen <= 2<<20
	}
	return false
}

func hasControlChar(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

func mdDangerousLinkScheme(dest string) bool {
	d := strings.TrimSpace(dest)
	// trim leading control/space characters
	d = strings.TrimLeftFunc(d, func(r rune) bool { return r <= 0x20 || r == 0x7f })
	lower := strings.ToLower(d)
	return strings.HasPrefix(lower, "javascript:") || strings.HasPrefix(lower, "data:") || strings.HasPrefix(lower, "vbscript:")
}

func mdExternalLink(dest string) bool {
	d := strings.ToLower(strings.TrimSpace(dest))
	return strings.HasPrefix(d, "http://") || strings.HasPrefix(d, "https://") || strings.HasPrefix(d, "//")
}

func mdParseLink(src string, start int, wc *warnCollector) (consumed int, repl string, handled bool) {
	closeBracket := mdScanBracket(src, start)
	if closeBracket < 0 || closeBracket+1 >= len(src) || src[closeBracket+1] != '(' {
		return 0, "", false
	}
	end, destRaw, ok := mdScanParenDest(src, closeBracket+1)
	if !ok {
		return 0, "", false
	}
	label := src[start+1 : closeBracket]
	cleanLabel := mdCleanInlineHTML(label, wc)
	dest := mdUnescapeDest(strings.TrimSpace(destRaw))
	if mdDangerousLinkScheme(dest) {
		wc.add("removed_unsafe_link", "已移除危险链接（javascript:/data: 等，改为纯文本）", 1)
		return end - start, cleanLabel, true
	}
	if mdExternalLink(dest) {
		wc.add("external_link", "包含外部链接", 1)
	}
	return end - start, "[" + cleanLabel + "]" + src[closeBracket+1:end], true
}

// mdDefinitionLine — 链接引用定义行 `[id]: dest`：危险 scheme 删除整行 + warning；外链保留 + warning。
func mdDefinitionLine(src string, i int, wc *warnCollector) (consumed int, repl string, handled bool) {
	j := i
	spaces := 0
	for j < len(src) && src[j] == ' ' && spaces < 4 {
		j++
		spaces++
	}
	if spaces > 3 || j >= len(src) || src[j] != '[' {
		return 0, "", false
	}
	closeIdx := strings.IndexByte(src[j:], ']')
	if closeIdx < 0 {
		return 0, "", false
	}
	closeIdx += j
	if closeIdx+1 >= len(src) || src[closeIdx+1] != ':' {
		return 0, "", false
	}
	k := closeIdx + 2
	for k < len(src) && (src[k] == ' ' || src[k] == '\t') {
		k++
	}
	destStart := k
	for k < len(src) && src[k] != '\n' && src[k] != '\r' && src[k] != ' ' && src[k] != '\t' {
		k++
	}
	dest := mdUnescapeDest(src[destStart:k])
	if dest == "" {
		return 0, "", false
	}
	lineEnd := k
	for lineEnd < len(src) && src[lineEnd] != '\n' {
		lineEnd++
	}
	if strings.TrimSpace(src[k:lineEnd]) != "" {
		return 0, "", false // 引用定义行后面不该有别的（可能是普通文本）
	}
	if lineEnd < len(src) {
		lineEnd++
	}
	if mdDangerousLinkScheme(dest) {
		wc.add("removed_unsafe_link", "已移除危险链接（javascript:/data: 等，改为纯文本）", 1)
		return lineEnd - i, "", true
	}
	if mdExternalLink(dest) {
		wc.add("external_link", "包含外部链接", 1)
	}
	return 0, "", false
}

// ---------- 原始 HTML / 自动链接 ----------

func mdParseAngle(src string, start int, wc *warnCollector) (consumed int, repl string, handled bool) {
	n := len(src)
	if start+1 >= n {
		return 0, "", false
	}
	next := src[start+1]
	// 注释 / CDATA / 声明 / 处理指令
	if strings.HasPrefix(src[start:], "<!--") {
		if end := strings.Index(src[start+4:], "-->"); end >= 0 {
			total := 4 + end + 3
			wc.add("escaped_raw_html", "已转义非白名单原始 HTML", 1)
			return total, escapeAngleToken(src[start : start+total]), true
		}
		return 0, "", false
	}
	if strings.HasPrefix(src[start:], "<![CDATA[") {
		if end := strings.Index(src[start+9:], "]]>"); end >= 0 {
			total := 9 + end + 3
			wc.add("escaped_raw_html", "已转义非白名单原始 HTML", 1)
			return total, escapeAngleToken(src[start : start+total]), true
		}
		return 0, "", false
	}
	if next == '!' || next == '?' {
		if end := strings.IndexByte(src[start:], '>'); end >= 0 {
			total := end + 1
			wc.add("escaped_raw_html", "已转义非白名单原始 HTML", 1)
			return total, escapeAngleToken(src[start : start+total]), true
		}
		return 0, "", false
	}
	// 自动链接 <scheme:...> / <email>
	if end := mdAutolinkEnd(src, start); end > 0 {
		return end - start, src[start:end], true
	}
	// 标签：<tag ...> 或 </tag>
	isClose := next == '/'
	nameStart := start + 1
	if isClose {
		nameStart++
	}
	if nameStart >= n || !isASCIIAlpha(src[nameStart]) {
		return 0, "", false
	}
	k := nameStart
	for k < n && (isASCIIAlpha(src[k]) || src[k] >= '0' && src[k] <= '9' || src[k] == '-') {
		k++
	}
	name := strings.ToLower(src[nameStart:k])
	// 找配对 '>'（跳过引号内的）
	end := mdTagEnd(src, k)
	if end < 0 {
		return 0, "", false
	}
	token := src[start:end]
	if mdHTMLWhitelist[name] {
		if isClose {
			if name == "br" {
				return 0, "", false
			}
			return end - start, "</" + name + ">", true
		}
		return end - start, "<" + name + ">", true
	}
	wc.add("escaped_raw_html", "已转义非白名单原始 HTML", 1)
	return end - start, escapeAngleToken(token), true
}

func escapeAngleToken(tok string) string {
	if len(tok) < 2 {
		return strings.ReplaceAll(tok, "<", "&lt;")
	}
	inner := strings.ReplaceAll(tok[1:len(tok)-1], "<", "&lt;")
	inner = strings.ReplaceAll(inner, ">", "&gt;")
	return "&lt;" + inner + "&gt;"
}

func mdTagEnd(src string, from int) int {
	quote := byte(0)
	for i := from; i < len(src); i++ {
		c := src[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if c == '>' {
			return i + 1
		}
		if c == '\n' {
			return -1
		}
	}
	return -1
}

func isASCIIAlpha(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func mdAutolinkEnd(src string, start int) int {
	n := len(src)
	// scheme autolink
	if start+1 < n && isASCIIAlpha(src[start+1]) {
		i := start + 2
		for i < n && (isASCIIAlpha(src[i]) || src[i] >= '0' && src[i] <= '9' || src[i] == '+' || src[i] == '.' || src[i] == '-') && i-start <= 32 {
			i++
		}
		if i < n && src[i] == ':' && i-start >= 2 {
			j := i + 1
			for j < n && src[j] != '>' && src[j] != '<' && src[j] != ' ' && src[j] != '\n' && src[j] != '\r' && src[j] != '\t' {
				j++
			}
			if j < n && src[j] == '>' && j > i+1 {
				return j + 1
			}
		}
	}
	// email autolink
	i := start + 1
	for i < n && (isASCIIAlpha(src[i]) || src[i] >= '0' && src[i] <= '9' || strings.ContainsRune(".!#$%&'*+/=?^_`{|}~-", rune(src[i]))) {
		i++
	}
	if i > start+1 && i < n && src[i] == '@' {
		j := i + 1
		dot := false
		for j < n && (isASCIIAlpha(src[j]) || src[j] >= '0' && src[j] <= '9' || src[j] == '-' || src[j] == '.') {
			if src[j] == '.' {
				dot = true
			}
			j++
		}
		if dot && j < n && src[j] == '>' && j > i+2 {
			return j + 1
		}
	}
	return 0
}

// SanitizeImportFilename — 导入文件名清洗：取 basename（兼容 Windows 反斜杠）、NFC、去控制字符/换行、去扩展名。
// 不保留任何路径。
func SanitizeImportFilename(raw string) string {
	s := strings.ReplaceAll(raw, "\\", "/")
	s = path.Base(s)
	if s == "." || s == "/" || s == "" {
		return ""
	}
	s = norm.NFC.String(s)
	var b strings.Builder
	for _, r := range s {
		if unicode.IsControl(r) {
			continue
		}
		b.WriteRune(r)
	}
	s = strings.TrimSpace(b.String())
	// 去扩展名（仅已知导入扩展名；未知扩展名原样保留，方便用户看清）
	ext := strings.ToLower(path.Ext(s))
	switch ext {
	case ".md", ".markdown", ".html", ".htm":
		s = strings.TrimSuffix(s, path.Ext(s))
	}
	s = strings.TrimSpace(s)
	return s
}
