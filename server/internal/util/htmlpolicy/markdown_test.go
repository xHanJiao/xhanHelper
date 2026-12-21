package htmlpolicy

import (
	"strings"
	"testing"
)

func TestMarkdownCodeUntouched(t *testing.T) {
	src := "# 标题\n\n```html\n<script>alert(1)</script>\n![x](https://evil/x.png)\n<div onclick=\"x\">y</div>\n```\n\n行内 `<img src=x onerror=alert(1)>` 与 `![a](https://evil/a.png)` 不改写。\n\n    <script>indented()</script>\n"
	out, warnings := CleanMarkdown(src)
	if out != src {
		t.Fatalf("代码块/行内代码应原样保留:\n%s", out)
	}
	if len(warnings) != 0 {
		t.Fatalf("代码块不应产生 warning: %+v", warnings)
	}
}

func TestMarkdownRawHTML(t *testing.T) {
	src := `<details open class="x"><summary>点开</summary></details>` + "\n\n" +
		`<br><sub>a</sub><sup>b</sup><kbd>Ctrl</kbd><mark>高亮</mark>` + "\n\n" +
		`<script>alert(1)</script>` + "\n\n" +
		`<img src=x onerror="alert(1)">` + "\n\n" +
		`<style>body{color:red}</style>` + "\n\n" +
		`<iframe src="https://evil"></iframe>` + "\n\n" +
		`<a href="https://evil">link</a>` + "\n\n" +
		`<b>加粗</b>` + "\n"
	out, warnings := CleanMarkdown(src)
	for _, good := range []string{"<details>", "</details>", "<summary>点开</summary>", "<br>", "<sub>a</sub>", "<sup>b</sup>", "<kbd>Ctrl</kbd>", "<mark>高亮</mark>"} {
		if !strings.Contains(out, good) {
			t.Errorf("白名单 HTML 应保留 %q: %s", good, out)
		}
	}
	if strings.Contains(out, `open class="x"`) {
		t.Fatalf("属性应剥离: %s", out)
	}
	for _, raw := range []string{"<script", "<img", "<style", "<iframe", "<a ", "<b>"} {
		if strings.Contains(out, raw) {
			t.Errorf("非白名单原始 HTML 应转义 %q: %s", raw, out)
		}
	}
	if !strings.Contains(out, "&lt;script&gt;alert(1)&lt;/script&gt;") || !strings.Contains(out, "&lt;img src=x onerror=\"alert(1)\"&gt;") {
		t.Fatalf("转义结果不对: %s", out)
	}
	if w, ok := hasWarning(warnings, "escaped_raw_html"); !ok || w.Count != 11 {
		t.Fatalf("escaped_raw_html warning 计数不对: %+v", warnings)
	}
}

func TestMarkdownImages(t *testing.T) {
	small := "data:image/png;base64,AAAA"
	big := "data:image/png;base64," + strings.Repeat("A", 3<<20) // >2MB 解码
	src := strings.Join([]string{
		"![外链](https://evil/x.png)",
		"![协议相对](//evil/x.png)",
		"![相对](images/x.png)",
		"![反斜杠](..\\x.png)",
		"![控制字符](x\x01.png)",
		"![自有](/images/abc-123.png)",
		"![小图](" + small + ")",
		"![大图](" + big + ")",
		"![svg](data:image/svg+xml;base64,AAA)",
		"![大写](HTTPS://EVIL/2.png)",
	}, "\n\n") + "\n"
	out, warnings := CleanMarkdown(src)
	for _, alt := range []string{"外链", "协议相对", "相对", "反斜杠", "控制字符", "大图", "svg", "大写"} {
		if strings.Contains(out, "!["+alt+"]") {
			t.Errorf("%s 图片应改写为 alt 文本: %.300s", alt, out)
		}
		if !strings.Contains(out, alt) {
			t.Errorf("应保留 alt 文本 %q: %.300s", alt, out)
		}
	}
	if !strings.Contains(out, "![自有](/images/abc-123.png)") {
		t.Error("自有 /images/ 图应保留")
	}
	if !strings.Contains(out, "!["+"小图"+"]("+small+")") {
		t.Error("小 data:image 应保留")
	}
	w, ok := hasWarning(warnings, "removed_external_image")
	if !ok || w.Count != 8 {
		t.Fatalf("图片 warning 计数不对: %+v", warnings)
	}
}

func TestMarkdownFrontMatterWikilinkCRLFBOM(t *testing.T) {
	src := "---\ntitle: x\n---\r\n\r\n见 [[页面]] 与 https://example.com。\r\n"
	out, warnings := CleanMarkdown(src)
	if out != src {
		t.Fatalf("front matter/wikilink/CRLF 不应改写:\n%q\n%q", out, src)
	}
	if len(warnings) != 0 {
		t.Fatalf("不应有 warning: %+v", warnings)
	}
}

func TestMarkdownLinksNegative(t *testing.T) {
	src := `[坏](javascript:alert(1)) [坏2](data:text/html;base64,AAA) [坏3](  JaVaScRiPt:alert(1)) [外链](https://example.com/x) [锚点](#sec) [相对](/documents/1)`
	out, warnings := CleanMarkdown(src)
	for _, bad := range []string{"javascript:", "data:text/html"} {
		if strings.Contains(strings.ToLower(out), bad) {
			t.Errorf("危险链接应剥离 %q: %s", bad, out)
		}
	}
	for _, good := range []string{"坏", "坏2", "坏3", "[外链](https://example.com/x)", "[锚点](#sec)", "[相对](/documents/1)"} {
		if !strings.Contains(out, good) {
			t.Errorf("应保留 %q: %s", good, out)
		}
	}
	if w, ok := hasWarning(warnings, "removed_unsafe_link"); !ok || w.Count != 3 {
		t.Fatalf("危险链接 warning 计数不对: %+v", warnings)
	}
	if w, ok := hasWarning(warnings, "external_link"); !ok || w.Count != 1 {
		t.Fatalf("外链 warning 计数不对: %+v", warnings)
	}
	// 引用定义里的危险 scheme 也删掉
	out, warnings = CleanMarkdown("[x][r]\n\n[r]: javascript:alert(1)\n")
	if strings.Contains(out, "javascript:") || !strings.Contains(out, "[x][r]") {
		t.Fatalf("危险引用定义应删除: %q", out)
	}
	if _, ok := hasWarning(warnings, "removed_unsafe_link"); !ok {
		t.Fatalf("应警告: %+v", warnings)
	}
}

func TestMarkdownMixedWarningsAndAutolinks(t *testing.T) {
	src := `<https://example.com/a> <a@b.com> <p>安全</p> 以及 <script>x</script> 和 ![x](https://evil/y.png) 与 [外](https://example.com)`
	out, warnings := CleanMarkdown(src)
	if !strings.Contains(out, "<https://example.com/a>") || !strings.Contains(out, "<a@b.com>") {
		t.Fatalf("自动链接应保留: %s", out)
	}
	if !strings.Contains(out, "&lt;p&gt;安全&lt;/p&gt;") {
		t.Fatalf("非白名单 <p> 应转义: %s", out)
	}
	for _, code := range []string{"escaped_raw_html", "removed_external_image", "external_link"} {
		if _, ok := hasWarning(warnings, code); !ok {
			t.Errorf("缺少 warning %s: %+v", code, warnings)
		}
	}
}

func TestSanitizeImportFilename(t *testing.T) {
	cases := map[string]string{
		"../../x.md":               "x",
		"..\\..\\dir\\report.HTML": "report",
		"a/b/c.md":                 "c",
		"笔记.markdown":              "笔记",
		"  spaced name .htm ":      "spaced name",
		"e\u0301.md":               "é",
		"bad\x00name\n.md":         "badname",
		"noext":                    "noext",
		"":                         "",
		".":                        "",
		".md":                      "",
		"/":                        "",
	}
	for in, want := range cases {
		if got := SanitizeImportFilename(in); got != want {
			t.Errorf("SanitizeImportFilename(%q) = %q, want %q", in, got, want)
		}
	}
}

// 引用式图片 / label 内原始 HTML / 懒续行缩进 的清洗（reviewer P2）
func TestMarkdownReferenceImagesAndInlineHTML(t *testing.T) {
	src := "![外链][evil]\n\n![自有][ok]\n\n![捷径]\n\n![坏标签<script>alert(1)</script>](https://evil/x.png)\n\n[<img src=x onerror=alert(1)>](https://example.com)\n\n[危险<script>x()</script>](javascript:alert(1))\n\n[evil]: https://evil/x.png\n[ok]: /images/ok.png\n[捷径]: images/rel.png\n"
	out, warnings := CleanMarkdown(src)
	if strings.Contains(out, "![外链][evil]") || strings.Contains(out, "![捷径]") {
		t.Fatalf("引用式外链/相对图应改写为 alt: %s", out)
	}
	if !strings.Contains(out, "![自有][ok]") {
		t.Fatalf("引用式自有图应保留: %s", out)
	}
	for _, alt := range []string{"外链", "捷径", "坏标签", "危险"} {
		if !strings.Contains(out, alt) {
			t.Errorf("应保留 alt/文本 %q: %s", alt, out)
		}
	}
	// label/alt 里的原始 HTML 必须转义（不落库成标签）
	for _, raw := range []string{"<script>alert(1)</script>", "<img src=x onerror=alert(1)>", "<script>x()</script>"} {
		if strings.Contains(out, raw) {
			t.Errorf("内联片段原始 HTML 未转义 %q: %s", raw, out)
		}
	}
	if !strings.Contains(out, "&lt;img src=x onerror=alert(1)&gt;") {
		t.Fatalf("链接 label 原始 HTML 应转义: %s", out)
	}
	if w, ok := hasWarning(warnings, "removed_external_image"); !ok || w.Count < 3 {
		t.Fatalf("引用式外链图应计 warning: %+v", warnings)
	}
	if w, ok := hasWarning(warnings, "escaped_raw_html"); !ok || w.Count < 3 {
		t.Fatalf("label/alt 原始 HTML 应计 warning: %+v", warnings)
	}
}

func TestMarkdownCleanInlineHTMLBranches(t *testing.T) {
	wc := newWarnCollector()
	if got := mdCleanInlineHTML("plain alt", wc); got != "plain alt" {
		t.Fatalf("无 < 应原样返回: %q", got)
	}
	if got := mdCleanInlineHTML("a < b", wc); got != "a < b" || len(wc.list()) != 0 {
		t.Fatalf("未配对 < 应原样返回且不报 warning: %q %+v", got, wc.list())
	}
	out, warnings := CleanMarkdown("![a <notatag href=\"notclosed\"](https://evil/x.png) ok")
	if strings.Contains(out, "![") || !strings.Contains(out, "a <notatag") || len(warnings) == 0 {
		t.Fatalf("alt 里未闭合标签改写异常: %q %+v", out, warnings)
	}
	// CSS image() 外链函数也剥除
	if got, n := CleanCSS(`a{background:image("https://evil/x.png")}`); strings.Contains(got, "evil") || n != 1 {
		t.Fatalf("CSS image() 应剥除: %q n=%d", got, n)
	}
}

func TestMarkdownIndentedLazyContinuation(t *testing.T) {
	// 段落后的 4 空格是段落续行（CommonMark），不是代码块：其中原始 HTML 必须被转义
	src := "段落第一行\n    <script>alert(1)</script> <img src=x onerror=y>\n\n    <b>真正缩进代码块</b>\n"
	out, warnings := CleanMarkdown(src)
	if strings.Contains(out, "<script>alert(1)</script>") || strings.Contains(out, "<img src=x onerror=y>") {
		t.Fatalf("懒续行里的原始 HTML 应转义: %s", out)
	}
	if !strings.Contains(out, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Fatalf("懒续行应按文本清洗: %s", out)
	}
	// 空行后的缩进代码块保持原文（含 <b>）不改写、不报 warning
	if !strings.Contains(out, "    <b>真正缩进代码块</b>") {
		t.Fatalf("真正缩进代码块应原样保留: %s", out)
	}
	if _, ok := hasWarning(warnings, "escaped_raw_html"); !ok {
		t.Fatalf("应只对懒续行计 escape warning: %+v", warnings)
	}
}
