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
