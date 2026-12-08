package tool

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ---------- 文本工具 ----------

// webMarkdownEscapeRe 匹配 CommonMark 的可转义字符：反斜杠 + ASCII 标点。
var webMarkdownEscapeRe = regexp.MustCompile(`\\([[:punct:]])`)

// unescapeMarkdown 还原上游清洗器加的转义（它会把 `{"id":`、`## 标题`、`|` 全部转义，
// 不还原则 JSON 无法解析、表格与标题层级直接毁掉）。代价：代码块里本想显示字面 `\.` 的会被还原。
func unescapeMarkdown(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	return webMarkdownEscapeRe.ReplaceAllString(s, "$1")
}

// webBoilerplateHints — 行级页面外壳（APP 引导、客户端提示、运营位）。只对短行生效，避免误删正文。
var webBoilerplateHints = []string{
	"打开APP", "打开 APP", "下载APP", "下载 APP", "下载客户端", "客户端内打开",
	"扫码", "点击查看", "继续阅读", "阅读全文", "查看全文", "即将离开", "回到顶部",
	"分享到", "分享至", "责任编辑", "免责声明", "版权所有",
}

// webEngagementLineRe — 纯互动计数的行，如「评论 0」「点赞 1.2万」。
var webEngagementLineRe = regexp.MustCompile(`^(?:评论|点赞|收藏|分享|转发|参与|阅读|浏览|关注)\s*[\d.,万亿]*\s*$`)

// webRelatedSectionRe — 推荐位起始行，命中后正文到此为止。
var webRelatedSectionRe = regexp.MustCompile(`^(?:相关推荐|热门推荐|猜你喜欢|延伸阅读|相关阅读|推荐阅读)`)

// cleanArticleContent 去掉抓取正文里的页面外壳：
//   - 短行里的 APP 引导 / 客户端提示 / 运营位
//   - 纯互动计数行（评论 0、点赞 1.2万）
//   - 推荐位之后的内容
//   - 弹幕/表情墙（符号占比 >80% 且不短的行）
//   - 连续空行压缩
//
// 保守起见：长行一律不动（宁留噪声，不误删正文）；不做行去重（会毁掉 JSON 的缩进结构）。
func cleanArticleContent(s string) string {
	if s == "" {
		return s
	}
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	blanks := 0
	for _, raw := range lines {
		line := strings.TrimRight(raw, " \t")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			blanks++
			if blanks > 1 {
				continue
			}
			out = append(out, "")
			continue
		}
		blanks = 0
		if webRelatedSectionRe.MatchString(trimmed) {
			break
		}
		if isWebBoilerplateLine(trimmed) {
			continue
		}
		out = append(out, line)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func isWebBoilerplateLine(line string) bool {
	n := utf8.RuneCountInString(line)
	if n > 40 {
		return false
	}
	for _, h := range webBoilerplateHints {
		if strings.Contains(line, h) {
			return true
		}
	}
	if webEngagementLineRe.MatchString(line) {
		return true
	}
	return n >= 8 && webSymbolRatio(line) > 0.8
}

// webSymbolRatio 统计非空白字符里表情/杂符号的占比（弹幕颜文字墙用）。
func webSymbolRatio(s string) float64 {
	total, symbolic := 0, 0
	for _, r := range s {
		if unicode.IsSpace(r) {
			continue
		}
		total++
		if unicode.Is(unicode.So, r) || (r >= 0x1F000 && r <= 0x1FAFF) ||
			(r >= 0x2600 && r <= 0x27BF) || r == 0xFE0F || r == 0x200D {
			symbolic++
		}
	}
	if total == 0 {
		return 0
	}
	return float64(symbolic) / float64(total)
}

// truncateRunes 按字符（rune）截断，避免切在多字节字符中间。
func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes])
}
