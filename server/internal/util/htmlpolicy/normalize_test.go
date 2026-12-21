package htmlpolicy

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/unicode"
)

func mustNormalize(t *testing.T, raw string, opts ...Options) *Result {
	t.Helper()
	res, err := Normalize(raw, opts...)
	if err != nil {
		t.Fatalf("Normalize failed: %v\ninput=%.300s", err, raw)
	}
	again, err := Normalize(string(res.HTML), opts...)
	if err != nil {
		t.Fatalf("renormalize failed: %v", err)
	}
	if again.HTML != res.HTML {
		t.Fatalf("not fixed point:\nfirst=%.500s\nsecond=%.500s", res.HTML, again.HTML)
	}
	return res
}

func parseDoc(t *testing.T, s string) *html.Node {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(s))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return doc
}

func allElements(root *html.Node) []*html.Node {
	var out []*html.Node
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			out = append(out, n)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
	return out
}

func findTag(root *html.Node, tag string) []*html.Node {
	var out []*html.Node
	for _, n := range allElements(root) {
		if strings.EqualFold(n.Data, tag) {
			out = append(out, n)
		}
	}
	return out
}

func nodeAttr(n *html.Node, key string) (string, bool) {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			return a.Val, true
		}
	}
	return "", false
}

func hasWarning(warnings []Warning, code string) (Warning, bool) {
	for _, w := range warnings {
		if w.Code == code {
			return w, true
		}
	}
	return Warning{}, false
}

func TestCanonicalHeadOrderAndFullOfflinePage(t *testing.T) {
	raw, err := os.ReadFile("testdata/full-offline.html")
	if err != nil {
		t.Fatal(err)
	}
	res := mustNormalize(t, string(raw))
	doc := parseDoc(t, string(res.HTML))
	head := findTag(doc, "head")[0]
	var elems []*html.Node
	for c := head.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode {
			elems = append(elems, c)
		}
	}
	if len(elems) < 6 {
		t.Fatalf("head 元素太少: %d", len(elems))
	}
	if elems[0].Data != "meta" || elems[1].Data != "meta" || elems[2].Data != "style" || elems[3].Data != "script" {
		t.Fatalf("head 前四项顺序不对: %s %s %s %s", elems[0].Data, elems[1].Data, elems[2].Data, elems[3].Data)
	}
	if v, _ := nodeAttr(elems[0], "charset"); v != "utf-8" {
		t.Fatalf("charset meta 不对: %q", v)
	}
	if v, _ := nodeAttr(elems[1], "http-equiv"); !strings.EqualFold(v, "Content-Security-Policy") {
		t.Fatalf("第二项应是 CSP meta，实际 %q", v)
	}
	if v, _ := nodeAttr(elems[1], "content"); v != CSPV1 {
		t.Fatalf("CSP meta 内容不对: %q", v)
	}
	if v, _ := nodeAttr(elems[2], "id"); v != BaselineStyleID {
		t.Fatalf("第三项应是基线占位，实际 %q", v)
	}
	if _, hasGuard := nodeAttr(elems[3], GuardMarkerAttr); !hasGuard {
		t.Fatal("第四项应是守卫脚本")
	}
	if elems[4].Data != "title" || elems[5].Data != "style" {
		t.Fatalf("用户 head 应在守卫之后且保持原序: %s %s", elems[4].Data, elems[5].Data)
	}
	// 用户 meta 不残留（含 refresh）
	if metas := findTag(doc, "meta"); len(metas) != 2 {
		t.Fatalf("应只剩注入的 2 个 meta，实际 %d", len(metas))
	}
	// 表单解包，控件保留
	if forms := findTag(doc, "form"); len(forms) != 0 {
		t.Fatal("form 应被解包")
	}
	for _, tag := range []string{"input", "select", "textarea", "button", "table", "details", "svg", "script"} {
		if len(findTag(doc, tag)) == 0 {
			t.Errorf("应保留 <%s>", tag)
		}
	}
	body := string(res.HTML)
	if strings.Contains(body, `action="/submit"`) || strings.Contains(body, `method="post"`) {
		t.Fatal("form 的 action/method 应消失")
	}
	if !strings.Contains(body, "data-xh-policy-guard") || !strings.Contains(body, "localStorage") ||
		!strings.Contains(body, "navigation") || !strings.Contains(body, "showPicker") || !strings.Contains(body, "RTCPeerConnection") {
		t.Fatal("守卫脚本应含 storage shim / 导航 / 文件选择 / WebRTC 标记")
	}
	// 用户脚本应在守卫之后（在 canonical 里守卫在 head 前部）
	guardIdx := strings.Index(body, "data-xh-policy-guard")
	userIdx := strings.Index(body, "window.__ready = true")
	if guardIdx < 0 || userIdx < 0 || guardIdx > userIdx {
		t.Fatal("用户脚本必须在守卫脚本之后")
	}
	if res.Title != "离线页面" {
		t.Fatalf("title = %q", res.Title)
	}
	if res.Summary == "" || !strings.Contains(res.Summary, "这是一段文字") {
		t.Fatalf("summary = %q", res.Summary)
	}
	// 良性 CSS 保留
	if !strings.Contains(body, "@media") || !strings.Contains(body, "@supports") || !strings.Contains(body, "data:font/woff2") || !strings.Contains(body, "calc(8px + 1%)") {
		t.Fatalf("良性 CSS 被误删: %.200s", body)
	}
	if !strings.Contains(body, "var(--accent)") || !strings.Contains(body, `[title="url("]`) {
		t.Fatal("CSS 变量/字符串选择器应保留")
	}
}

func TestFragmentWrappingAndBodyAttrs(t *testing.T) {
	res := mustNormalize(t, `<p>hello</p><p>world</p>`)
	doc := parseDoc(t, string(res.HTML))
	if len(findTag(doc, "html")) != 1 || len(findTag(doc, "head")) != 1 || len(findTag(doc, "body")) != 1 {
		t.Fatal("碎片应自动包装 html/head/body")
	}
	if !strings.Contains(string(res.HTML), "<p>hello</p><p>world</p>") {
		t.Fatalf("碎片内容丢失: %s", res.HTML)
	}

	res = mustNormalize(t, `<html class="h" style="background:#fff" lang="zh" data-theme="w" data-size="l" onclick="x()" dir="rtl" foo="bar"><head></head><body class="b" style="color:red" data-theme="w" bgcolor="#fff"><p>x</p></body></html>`)
	doc = parseDoc(t, string(res.HTML))
	h := findTag(doc, "html")[0]
	for _, k := range []string{"class", "style", "lang", "data-theme", "data-size", "dir", "onclick"} {
		if _, ok := nodeAttr(h, k); !ok {
			t.Errorf("html 应保留 %s", k)
		}
	}
	if _, ok := nodeAttr(h, "foo"); ok {
		t.Error("html 应剥未知属性")
	}
	b := findTag(doc, "body")[0]
	if v, _ := nodeAttr(b, "class"); v != "b" {
		t.Errorf("body class 丢了: %q", v)
	}
	if _, ok := nodeAttr(b, "bgcolor"); ok {
		t.Error("body 应剥 bgcolor")
	}
	if _, ok := nodeAttr(b, "style"); !ok {
		t.Error("body 应保留 style")
	}
}

func TestFormControlsAndFileInput(t *testing.T) {
	res := mustNormalize(t, `<form action="https://evil" method="post" target="_blank"><input type="text" name="a"><input type="file" name="f"><button formaction="https://evil" type="submit">Go</button><select name="s"><option value="1" selected>一</option></select><textarea name="t">v</textarea></form>`)
	s := string(res.HTML)
	for _, bad := range []string{"<form", "action=", "method=", "target=", `type="file"`, "formaction="} {
		if strings.Contains(s, bad) {
			t.Errorf("不应包含 %q: %s", bad, s)
		}
	}
	for _, good := range []string{`<input type="text" name="a"`, `<button type="submit">Go</button>`, `<select name="s"><option value="1" selected="">一</option></select>`, `<textarea name="t">v</textarea>`} {
		if !strings.Contains(s, good) {
			t.Errorf("应保留 %q: %s", good, s)
		}
	}
	w, ok := hasWarning(res.Warnings, "removed_file_input")
	if !ok || w.Count != 1 {
		t.Fatalf("应有 removed_file_input warning: %+v", res.Warnings)
	}
}

func TestSVGAllowAndStrip(t *testing.T) {
	raw := `<svg viewBox="0 0 10 10"><defs><linearGradient id="g"><stop offset="0"/></linearGradient><clipPath id="c"><rect width="5" height="5"/></clipPath></defs><rect fill="url(#g)" clip-path="url(#c)" stroke="url(https://evil/x.svg)"/><use xlink:href="#shape"></use><use xlink:href="https://evil/x.svg#a"></use><animate attributeName="x" values="0;1"/><set attributeName="y" to="1"/><animateTransform/><animateMotion/><discard/><foreignObject><p>bad</p></foreignObject><script>alert(1)</script><a href="#ok">ok</a><a href="https://evil">bad</a></svg>`
	res := mustNormalize(t, raw)
	s := string(res.HTML)
	if !strings.Contains(s, `fill="url(#g)"`) || !strings.Contains(s, `clip-path="url(#c)"`) || !strings.Contains(s, `xlink:href="#shape"`) {
		t.Fatalf("SVG 页内引用应保留: %s", s)
	}
	for _, bad := range []string{"https://evil", "animate", "<set", "animateTransform", "animateMotion", "discard", "foreignObject", "<p>bad</p>", "alert(1)"} {
		if strings.Contains(s, bad) {
			t.Errorf("SVG 应剥离 %q: %s", bad, s)
		}
	}
	if w, ok := hasWarning(res.Warnings, "removed_smil"); !ok || w.Count < 5 {
		t.Fatalf("应该有 SMIL 警告: %+v", res.Warnings)
	}
}

func TestCSSMaliciousAndDataURLs(t *testing.T) {
	raw := `<html><head><style>
@import url(https://evil/a.css);
a{background:url(https://evil/x.png)}
b{mask:url("https://evil/m.svg");filter:url(#f);cursor:url(https://evil/c.cur),auto}
c{width:expression(alert(1));behavior:url(x.htc);-moz-binding:url(x.xml#x)}
d{background:u\72l(https://evil/e.png)}
e{background-image:image-set(url(https://evil/i.png) 1x);src:url(https://evil/s.css)}
.f{background:url(data:image/png;base64,AAAA);border-image:url(data:image/svg+xml;base64,AAA);list-style:url(data:text/html;base64,AAA)}
.g{color:red;--x:calc(1px + 2px)}
@font-face{font-family:X;src:url(data:font/woff2;base64,AAA)}
</style><style>.u\72l{color:blue}</style></head><body><p style="background:url(https://evil/p.png);color:green" onclick="x()">x</p><img src="data:image/png;base64,AAAA"><img src="data:image/svg+xml;base64,AAA"><img src="data:text/html;base64,AAA"><img src="data:image/png,AAAA"></body></html>`
	res := mustNormalize(t, raw)
	s := string(res.HTML)
	for _, bad := range []string{"https://evil", "@import", "expression(", "behavior", "-moz-binding", "image-set", "svg+xml", "text/html"} {
		if strings.Contains(s, bad) {
			t.Errorf("CSS/图片清洗漏掉 %q: %s", bad, s)
		}
	}
	if strings.Count(s, "data:image/png;base64,AAAA") < 2 {
		t.Fatalf("栅格 base64 图应保留（CSS + img）: %s", s)
	}
	if !strings.Contains(s, "data:font/woff2;base64,AAA") {
		t.Fatal("data:font 应保留")
	}
	if !strings.Contains(s, "color:green") || !strings.Contains(s, "calc(1px + 2px)") {
		t.Fatal("良性样式被误删")
	}
	if _, ok := hasWarning(res.Warnings, "removed_css_external"); !ok {
		t.Fatalf("应有 CSS 外链 warning: %+v", res.Warnings)
	}
	// style 属性也清洗
	if strings.Contains(s, "url(https://evil/p.png)") {
		t.Fatal("style 属性外链未清洗")
	}
}

func TestMediaDataURLs(t *testing.T) {
	raw := `<video controls src="data:video/mp4;base64,AAAA" poster="https://evil/p.png"></video><audio src="https://evil/a.mp3" controls muted></audio><video><source src="data:audio/ogg;base64,AAAA" type="audio/ogg"><source src="https://evil/v.mp4"></video><track src="https://evil/t.vtt" kind="captions">`
	res := mustNormalize(t, raw)
	s := string(res.HTML)
	if !strings.Contains(s, "data:video/mp4;base64,AAAA") || !strings.Contains(s, "data:audio/ogg;base64,AAAA") {
		t.Fatalf("data 媒体应保留: %s", s)
	}
	for _, bad := range []string{"https://evil", "poster="} {
		if strings.Contains(s, bad) {
			t.Errorf("外链媒体应剥离 %q: %s", bad, s)
		}
	}
	if w, ok := hasWarning(res.Warnings, "removed_external_image"); !ok || w.Count != 3 {
		t.Fatalf("外链媒体应计数警告: %+v", res.Warnings)
	}
}

func TestScriptsMetaLinkBase(t *testing.T) {
	raw := `<html><head><meta charset="gbk"><base href="https://evil/"><link rel="stylesheet" href="https://evil/x.css"><meta http-equiv="refresh" content="0;url=https://evil"><title>T</title><script src="https://evil/x.js"></script><script type="module">import x from "https://evil/m.js"</script><script type="text/plain">not js</script></head><body><script>var s = "</head></body><style><!--"; window.__x = s;</script></body></html>`
	res := mustNormalize(t, raw)
	s := string(res.HTML)
	if strings.Contains(s, `src="https://evil/x.js"`) || strings.Contains(s, `type="module"`) || strings.Contains(s, "text/plain") {
		t.Fatalf("外链/非内联 script 应移除: %s", s)
	}
	if strings.Contains(s, "https://evil") {
		t.Fatalf("link/base/meta refresh 应移除: %s", s)
	}
	// 内联 script 字节保真
	want := `var s = "</head></body><style><!--"; window.__x = s;`
	if !strings.Contains(s, want) {
		t.Fatalf("内联脚本字节应保真，期望包含 %q: %.400s", want, s)
	}
	if w, ok := hasWarning(res.Warnings, "removed_external_script"); !ok || w.Count < 3 {
		t.Fatalf("外链脚本警告计数不对: %+v", res.Warnings)
	}
	if _, ok := hasWarning(res.Warnings, "removed_external_resource"); !ok {
		t.Fatal("link/base 应有警告")
	}
}

func TestAttributesAndURLMatrix(t *testing.T) {
	raw := `<html><body>
<p onclick="ok()" OnMouseOver="hover()" id="p1" class="c" style="color:red" title="t" lang="zh" dir="ltr" role="note" aria-label="x" data-x="1" tabindex="0">p</p>
<a href="#x" target="_blank" download="a" ping="https://evil/p" rel="noopener">anchor</a>
<a href="javascript:alert(1)">js</a><a href="java&#115;cript:alert(1)">ent</a><a href=" JaVaScRiPt:alert(1)">sp</a>
<a href="https://evil/x">ext</a><a href="//evil/x">proto</a><a href="/relative">rel</a>
<img src="https://evil/x.png" srcset="https://evil/2x.png 2x" onerror="x()" alt="a" width="10" height="20">
<img src="data:image/svg+xml;base64,AAA" background="https://evil/bg.png">
<blockquote cite="https://evil/c">q</blockquote>
<button formaction="https://evil/f" formmethod="post" autofocus>btn</button>
<input name="a" src="https://evil/i" formaction="https://evil/f" autocomplete="off" autofocus>
<video poster="https://evil/p.png" autoplay src="https://evil/v.mp4"></video>
<object data="https://evil/o"></object><embed src="https://evil/e"><iframe srcdoc="<script>alert(1)</script>" src="https://evil/f"></iframe>
<table><tr><td background="https://evil/b">x</td></tr></table>
</body></html>`
	res := mustNormalize(t, raw)
	s := string(res.HTML)
	if !strings.Contains(s, `onclick="ok()"`) || !strings.Contains(s, `onmouseover="hover()"`) {
		t.Fatalf("on* 应保留: %s", s)
	}
	if !strings.Contains(s, `href="#x"`) || !strings.Contains(s, `id="p1"`) || !strings.Contains(s, `aria-label="x"`) || !strings.Contains(s, `data-x="1"`) {
		t.Fatal("合法属性应保留")
	}
	for _, bad := range []string{"javascript:", "evil", "target=", "download=", "ping=", "srcset=", "formaction=", "formmethod=", "autofocus", "background=", "cite=", "srcdoc"} {
		if strings.Contains(strings.ToLower(s), strings.ToLower(bad)) {
			t.Errorf("应剥离 %q: %s", bad, s)
		}
	}
	if strings.Contains(s, "<object") || strings.Contains(s, "<embed") || strings.Contains(s, "<iframe") {
		t.Fatal("嵌入标签应移除")
	}
	if w, ok := hasWarning(res.Warnings, "removed_embedded"); !ok || w.Count != 3 {
		t.Fatalf("嵌入标签警告计数不对: %+v", res.Warnings)
	}
	if _, ok := hasWarning(res.Warnings, "removed_unsafe_url"); !ok {
		t.Fatalf("应有 unsafe url 警告: %+v", res.Warnings)
	}
}

func TestImageRefsPureValidation(t *testing.T) {
	valid := "123e4567-e89b-42d3-a456-426614174000"
	raw := `<img src="image:` + strings.ToUpper(valid) + `" alt="a"><img src="image:` + valid + `"><img src="image:"><img src="image:not-a-uuid"><img src="image:123e4567-e89b-42d3-a456-42661417400Z">`
	res := mustNormalize(t, raw)
	if len(res.ImageIDs) != 1 || res.ImageIDs[0] != valid {
		t.Fatalf("image ids = %v", res.ImageIDs)
	}
	s := string(res.HTML)
	if !strings.Contains(s, `src="image:`+valid+`"`) {
		t.Fatalf("合法引用应规范化保留: %s", s)
	}
	if strings.Count(s, "src=\"image:") != 2 {
		t.Fatalf("只应保留两条合法引用: %s", s)
	}
	w, ok := hasWarning(res.Warnings, "removed_invalid_image_ref")
	if !ok || w.Count != 3 {
		t.Fatalf("无效引用警告计数不对: %+v", res.Warnings)
	}
	if ids := CollectImageRefs(string(res.HTML)); len(ids) != 1 || ids[0] != valid {
		t.Fatalf("CollectImageRefs = %v", ids)
	}
}

func TestForbiddenDropAndUnknownUnwrap(t *testing.T) {
	raw := `<html><head></head><body><noscript><p>ns</p></noscript><xmp><b>x</b></xmp><noembed>ne</noembed><noframes>nf</noframes><my-widget data-x="1"><span>child</span><unknown-nested><b>deep</b></unknown-nested></my-widget><frame><frameset><frame></frameset><applet><p>a</p></applet><portal><p>p</p></portal></body></html>`
	res := mustNormalize(t, raw)
	s := string(res.HTML)
	for _, bad := range []string{"noscript", "xmp", "noembed", "noframes", "my-widget", "unknown-nested", "<b>x</b>", "<p>ns</p>"} {
		if strings.Contains(s, bad) {
			t.Errorf("应移除/解包 %q: %s", bad, s)
		}
	}
	for _, n := range allElements(parseDoc(t, s)) {
		switch strings.ToLower(n.Data) {
		case "frame", "frameset", "applet", "portal", "plaintext":
			t.Errorf("禁止标签 <%s> 残留", n.Data)
		}
	}
	// plaintext 会把后面全吞成文本，单独测
	pres := mustNormalize(t, `<p>before</p><plaintext><b>raw</b>`)
	if strings.Contains(string(pres.HTML), "plaintext") || strings.Contains(string(pres.HTML), "<b>raw</b>") {
		t.Fatalf("plaintext 应整棵移除: %s", pres.HTML)
	}
	for _, good := range []string{"<span", ">child</span>", "<b>deep</b>"} {
		if !strings.Contains(s, good) {
			t.Errorf("解包应保留子节点 %q: %s", good, s)
		}
	}
}

func TestCommentsDuplicatesAndEmpty(t *testing.T) {
	if _, err := Normalize("   \n\t "); !errors.Is(err, ErrEmpty) {
		t.Fatalf("空输入应 ErrEmpty，实际 %v", err)
	}
	res := mustNormalize(t, `<!-- comment --><p id="first" id="second" class="a">x`)
	s := string(res.HTML)
	if strings.Contains(s, "comment") {
		t.Fatal("注释应剥离")
	}
	if !strings.Contains(s, `id="first"`) || strings.Contains(s, `id="second"`) {
		t.Fatalf("重复属性应取首值: %s", s)
	}
	if !strings.Contains(s, "<p") || !strings.Contains(s, "</p>") {
		t.Fatalf("缺失闭合应确定性补齐: %s", s)
	}
}

func TestJSLintWarnings(t *testing.T) {
	clean := mustNormalize(t, `<button onclick="document.body.classList.add('ok')">ok</button><script>const n = 1 + 2; document.title = String(n);</script>`)
	if _, ok := hasWarning(clean.Warnings, "js_suspicious_pattern"); ok {
		t.Fatalf("干净脚本不应有 lint warning: %+v", clean.Warnings)
	}
	dirty := mustNormalize(t, `<p onclick="window.open('https://evil')">x</p><script>location.href='https://evil'; fetch('/x'); localStorage.setItem('a','b'); eval('1');</script>`)
	for _, label := range []string{"location", "window.open", "fetch(", "localStorage", "eval(", "https?://", "protocol-relative-url"} {
		found := false
		for _, w := range dirty.Warnings {
			if w.Code == "js_suspicious_pattern" && strings.Contains(w.Message, label) {
				found = true
				if w.Count <= 0 {
					t.Errorf("count 应为正: %+v", w)
				}
			}
		}
		if !found {
			t.Errorf("应命中 lint 模式 %q: %+v", label, dirty.Warnings)
		}
	}
}

func TestTitleAndSummaryExtraction(t *testing.T) {
	res := mustNormalize(t, `<html><head><title>  A
  <b>Title</b>
  标题  </title></head><body><h1>H1</h1></body></html>`)
	if res.Title != "A <b>Title</b> 标题" {
		t.Fatalf("title = %q", res.Title)
	}
	// RCDATA：<title> 里的 <script> 是文本，不是元素
	res = mustNormalize(t, `<html><head><title><script>alert(1)</script></title></head><body><p>x</p></body></html>`)
	if len(findTag(parseDoc(t, string(res.HTML)), "script")) != 1 {
		t.Fatalf("只应有守卫脚本，title 内 <script> 不得变成元素: %s", res.HTML)
	}
	if !strings.Contains(string(res.HTML), `<title>&lt;script&gt;alert(1)&lt;/script&gt;</title>`) {
		t.Fatalf("RCDATA title 应转义输出: %s", res.HTML)
	}
	// 仅 h1
	res = mustNormalize(t, `<html><head><template><title>忽略</title></template><style>/*x*/</style></head><body><template><h1>也忽略</h1></template><h1>首个 <span>H1</span></h1></body></html>`)
	if res.Title != "首个 H1" {
		t.Fatalf("h1 fallback title = %q", res.Title)
	}
	// 都无 → 文件名
	res = mustNormalize(t, `<p>only body</p>`, Options{FallbackTitle: "  文件名\n\t.wav  "})
	if res.Title != "文件名 .wav" {
		t.Fatalf("fallback title = %q", res.Title)
	}
	// 控制字符 / 换行 / NFC / 截断
	long := strings.Repeat("字", 100)
	res = mustNormalize(t, "<html><head><title>"+long+"</title></head><body><p>x</p></body></html>", Options{TitleMaxRunes: 80})
	if n := utf8.RuneCountInString(res.Title); n > 80 || !strings.HasSuffix(res.Title, "…") {
		t.Fatalf("title 截断不对: len=%d %q", n, res.Title)
	}
	if strings.ContainsAny(res.Title, "\n\r\t\x00") {
		t.Fatalf("title 不应含控制字符: %q", res.Title)
	}
	res = mustNormalize(t, "<html><head><title>e\u0301</title></head><body><p>x</p></body></html>")
	if res.Title != "é" {
		t.Fatalf("title 应 NFC: %q", res.Title)
	}
	// summary：忽略 script/style/template，折叠空白，≤200，空回落标题
	body := strings.Repeat("字", 120)
	res = mustNormalize(t, `<html><head><title>T</title></head><body><script>var x="不应出现";</script><style>.a{color:red}</style><template><p>模板文本</p></template><p>`+body+`</p></body></html>`)
	if strings.Contains(res.Summary, "不应出现") || strings.Contains(res.Summary, "模板文本") || strings.Contains(res.Summary, "color:red") {
		t.Fatalf("summary 应忽略 script/style/template: %q", res.Summary)
	}
	if n := utf8.RuneCountInString(res.Summary); n > 200 || !strings.HasSuffix(res.Summary, "…") {
		t.Fatalf("summary 截断不对: len=%d", n)
	}
	res = mustNormalize(t, `<html><head><title>只有标题</title></head><body><script>x()</script></body></html>`)
	if res.Summary != "只有标题" {
		t.Fatalf("空正文 summary 应回落标题: %q", res.Summary)
	}
}

func TestFixedPointAndMXSSCorpus(t *testing.T) {
	corpus := []string{
		`<noscript><p title="</noscript><img src=x onerror=alert(1)>">x</p></noscript>`,
		`<svg><style><img src=x onerror=alert(1)></style></svg>`,
		`<svg><style><a id="</style><img src=x onerror=alert(1)>"></a></style></svg>`,
		`<math><mtext><table><mglyph><style><!--</style><img title="--><img src=1 onerror=alert(1)>">`,
		`<form><math><mtext></form><form><mglyph><style></math><img src onerror=alert(1)>`,
		`<math><annotation-xml encoding="text/html"><img src=x onerror=alert(1)></annotation-xml></math>`,
		`<xmp><img src=x onerror=alert(1)></xmp>`,
		`<noembed><img src=x onerror=alert(1)></noembed>`,
		`<table><style><img src=x onerror=alert(1)></style></table>`,
		`<p title="x"><svg><a xlink:href="javascript:alert(1)"><text>click</text></a></svg></p>`,
		`<svg><use href="data:image/svg+xml;base64,PHN2Zz4="/></svg>`,
		`<img src="x" onerror="alert(1)">`,
		`</head><script>alert(1)</script><body><p>x</p>`,
		`<html><body><div><style>a{background:url(javascript:alert(1))}</style></div></body></html>`,
	}
	for i, raw := range corpus {
		res, err := Normalize(raw)
		if err != nil {
			t.Errorf("corpus %d rejected: %v (raw=%.100s)", i, err, raw)
			continue
		}
		again, err := Normalize(string(res.HTML))
		if err != nil || again.HTML != res.HTML {
			t.Fatalf("corpus %d not fixed point (err=%v)", i, err)
		}
		s := string(res.HTML)
		doc := parseDoc(t, s)
		for _, n := range allElements(doc) {
			tag := strings.ToLower(n.Data)
			if forbiddenDrop[tag] {
				t.Errorf("corpus %d 残留禁止标签 <%s>", i, tag)
			}
			if tag == "script" {
				if _, hasSrc := nodeAttr(n, "src"); hasSrc {
					t.Errorf("corpus %d script 带 src", i)
				}
			}
			for _, a := range n.Attr {
				k := strings.ToLower(a.Key)
				if k == "src" || k == "href" || k == "xlink:href" || k == "action" || k == "formaction" {
					v := strings.ToLower(strings.TrimSpace(a.Val))
					if strings.Contains(v, "javascript:") || strings.HasPrefix(v, "http:") || strings.HasPrefix(v, "https:") || strings.HasPrefix(v, "//") {
						t.Errorf("corpus %d 残留外链 URL attr: %s=%q", i, k, a.Val)
					}
				}
			}
		}
		lower := strings.ToLower(s)
		for _, bad := range []string{"javascript:", "expression(", "@import", "https://" + "evil", "url(http"} {
			if strings.Contains(lower, bad) {
				t.Errorf("corpus %d 残留 %q: %s", i, bad, s)
			}
		}
		if !strings.Contains(s, `data-xh-policy-guard="1"`) {
			t.Errorf("corpus %d 缺守卫脚本", i)
		}
	}
}

func TestInjectedHeadPrefixMatching(t *testing.T) {
	res := mustNormalize(t, `<p>x</p>`)
	doc := parseDoc(t, string(res.HTML))
	if marks := injectedHeadPrefix(doc); len(marks) != 4 {
		t.Fatalf("精确 canonical 前缀应豁免 4 个注入节点，实际 %d", len(marks))
	}
	cases := []struct {
		name string
		from string
		to   string
	}{
		{"bad charset", `charset="utf-8"`, `charset="gbk"`},
		{"bad csp", "script-src &#39;unsafe-inline&#39;", "script-src &#39;unsafe-eval&#39; &#39;unsafe-inline&#39;"},
		{"nonempty baseline", `<style id="xh-baseline"></style>`, `<style id="xh-baseline">x{}</style>`},
		{"guard wrong text", "RTCPeerConnection", "EvilApi"},
		{"missing guard marker", `data-xh-policy-guard="1"`, `data-other="1"`},
	}
	for _, tc := range cases {
		tampered := strings.Replace(string(res.HTML), tc.from, tc.to, 1)
		if tampered == string(res.HTML) {
			t.Fatalf("%s 构造失败", tc.name)
		}
		if marks := injectedHeadPrefix(parseDoc(t, tampered)); len(marks) != 0 {
			t.Errorf("%s: 前缀不匹配不应豁免任何节点，实际 %d", tc.name, len(marks))
		}
	}
	if marks := injectedHeadPrefix(parseDoc(t, "<p>no head</p>")); len(marks) != 0 {
		t.Error("无 head 不应豁免")
	}
}

func TestDOMLimits(t *testing.T) {
	// 256 层嵌套通过（body 内 256 个 div），257 层拒绝
	mk := func(depth int) string {
		return strings.Repeat("<div>", depth) + "x" + strings.Repeat("</div>", depth)
	}
	if _, err := Normalize(mk(MaxDOMDepth)); err != nil {
		t.Fatalf("深度 %d 应通过，实际 %v", MaxDOMDepth, err)
	}
	if _, err := Normalize(mk(MaxDOMDepth + 1)); !errors.Is(err, ErrTooDeep) {
		t.Fatalf("深度 %d 应 ErrTooDeep，实际 %v", MaxDOMDepth+1, err)
	}
	if _, err := Normalize(strings.Repeat("<div>", 10000) + "x" + strings.Repeat("</div>", 10000)); !errors.Is(err, ErrTooDeep) {
		t.Fatalf("10k 嵌套应 ErrTooDeep，实际 %v", err)
	}
	// 节点数边界：恰好 200000 通过，200001 拒绝（每对 <i></i> 贡献 1 个元素节点）
	const base = 4 // document + html + head + body
	nPass := MaxDOMNodes - base
	if _, err := Normalize(strings.Repeat("<i></i>", nPass)); err != nil {
		t.Fatalf("节点数 %d 应通过，实际 %v", MaxDOMNodes, err)
	}
	if _, err := Normalize(strings.Repeat("<i></i>", nPass+1)); !errors.Is(err, ErrTooManyNodes) {
		t.Fatalf("节点数 %d 应 ErrTooManyNodes，实际 %v", MaxDOMNodes+1, err)
	}
}

func TestEncodingDecode(t *testing.T) {
	// UTF-8 BOM
	s, err := DecodeHTML(append([]byte{0xEF, 0xBB, 0xBF}, []byte("<p>中文</p>")...))
	if err != nil || s != "<p>中文</p>" {
		t.Fatalf("UTF-8 BOM: %q %v", s, err)
	}
	// GBK / GB18030 显式声明
	gbkBytes, err := simplifiedchinese.GBK.NewEncoder().Bytes([]byte("<meta charset=gbk><p>中文</p>"))
	if err != nil {
		t.Fatal(err)
	}
	s, err = DecodeHTML(gbkBytes)
	if err != nil || !strings.Contains(s, "中文") {
		t.Fatalf("GBK 解码失败: %q %v", s, err)
	}
	gb18030Bytes, err := simplifiedchinese.GB18030.NewEncoder().Bytes([]byte(`<meta http-equiv="Content-Type" content="text/html; charset=gb18030"><p>汉字</p>`))
	if err != nil {
		t.Fatal(err)
	}
	s, err = DecodeHTML(gb18030Bytes)
	if err != nil || !strings.Contains(s, "汉字") {
		t.Fatalf("GB18030 解码失败: %q %v", s, err)
	}
	// UTF-16 LE / BE BOM
	le, err := unicode.UTF16(unicode.LittleEndian, unicode.UseBOM).NewEncoder().Bytes([]byte("<p>UTF16</p>"))
	if err != nil {
		t.Fatal(err)
	}
	s, err = DecodeHTML(le)
	if err != nil || !strings.Contains(s, "UTF16") {
		t.Fatalf("UTF-16LE: %q %v", s, err)
	}
	be, err := unicode.UTF16(unicode.BigEndian, unicode.UseBOM).NewEncoder().Bytes([]byte("<p>UTF16BE</p>"))
	if err != nil {
		t.Fatal(err)
	}
	s, err = DecodeHTML(be)
	if err != nil || !strings.Contains(s, "UTF16BE") {
		t.Fatalf("UTF-16BE: %q %v", s, err)
	}
	// 无声明非法 UTF-8 拒绝（不静默当 GB18030 / windows-1252）
	if _, err := DecodeHTML([]byte{0x3C, 0x70, 0x3E, 0xD6, 0xD0, 0xCE, 0xC4}); !errors.Is(err, ErrBadEncoding) {
		t.Fatalf("无声明非法 UTF-8 应 ErrBadEncoding，实际 %v", err)
	}
	// NUL 拒绝
	if _, err := DecodeHTML([]byte("<p>a\x00b</p>")); !errors.Is(err, ErrBinary) {
		t.Fatalf("NUL 应 ErrBinary，实际 %v", err)
	}
	// 前 8KB 控制字符 2% 通过 / >2% 拒绝
	head := func(ctrl int) []byte {
		b := make([]byte, 8192)
		for i := range b {
			b[i] = 'a'
		}
		for i := 0; i < ctrl; i++ {
			b[i*10] = 0x01
		}
		return b
	}
	if _, err := DecodeHTML(head(163)); err != nil {
		t.Fatalf("163/8192=1.99%% 应通过: %v", err)
	}
	if _, err := DecodeHTML(head(164)); !errors.Is(err, ErrBinary) {
		t.Fatalf("164/8192=2.002%% 应 ErrBinary: %v", err)
	}
	// 解码后字节 >2MB 拒绝（GBK 原始 <2MB，UTF-8 解码后 >2MB）
	big := append([]byte("<meta charset=gbk><p>"), bytes.Repeat([]byte{0xD6, 0xD0}, 1_040_000)...)
	big = append(big, []byte("</p>")...)
	if len(big) > MaxInputBytes {
		t.Fatalf("测试数据原始尺寸不该超限: %d", len(big))
	}
	if _, err := DecodeHTML(big); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("解码后超 2MB 应 ErrTooLarge，实际 %v", err)
	}
	// 原始 >2MB
	if _, err := DecodeHTML(bytes.Repeat([]byte("a"), MaxInputBytes+1)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("原始超 2MB 应 ErrTooLarge，实际 %v", err)
	}
	// Markdown 仅 UTF-8
	if _, err := DecodeMarkdown(gbkBytes); !errors.Is(err, ErrBadEncoding) {
		t.Fatalf("Markdown GBK 应 ErrBadEncoding，实际 %v", err)
	}
	if s, err := DecodeMarkdown(append([]byte{0xEF, 0xBB, 0xBF}, []byte("# 标题")...)); err != nil || s != "# 标题" {
		t.Fatalf("Markdown BOM 应剥离: %q %v", s, err)
	}
}

func TestSizeBoundariesAndTitleTruncation(t *testing.T) {
	// 原始恰好 2MB 通过，2MB+1 拒绝
	pad := MaxInputBytes - len("<p></p>")
	exact := "<p>" + strings.Repeat("a", pad) + "</p>"
	if len(exact) != MaxInputBytes {
		t.Fatalf("构造长度不对: %d", len(exact))
	}
	if _, err := Normalize(exact); err != nil {
		t.Fatalf("2MB 整应通过: %v", err)
	}
	if _, err := Normalize(exact + " "); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("2MB+1 应 ErrTooLarge: %v", err)
	}
	if got := TruncateTitle(strings.Repeat("字", 51), MaxDocTitleRunes); utf8.RuneCountInString(got) != 50 || !strings.HasSuffix(got, "…") {
		t.Fatalf("doc title 50 截断: len=%d", utf8.RuneCountInString(got))
	}
	if got := TruncateTitle(strings.Repeat("字", 80), MaxArtTitleRunes); utf8.RuneCountInString(got) != 80 || strings.HasSuffix(got, "…") {
		t.Fatalf("80 字不应截断: %q", got)
	}
	if got := TruncateTitle(strings.Repeat("字", 81), MaxArtTitleRunes); utf8.RuneCountInString(got) != 80 || !strings.HasSuffix(got, "…") {
		t.Fatalf("81 字应截断: len=%d", utf8.RuneCountInString(got))
	}
}

func TestDecodeEdgeBranches(t *testing.T) {
	if _, err := DecodeHTML(nil); !errors.Is(err, ErrEmpty) {
		t.Fatalf("空字节应 ErrEmpty: %v", err)
	}
	if _, err := DecodeHTML([]byte{0xEF, 0xBB, 0xBF, 0xFF}); !errors.Is(err, ErrBadEncoding) {
		t.Fatalf("UTF-8 BOM + 非法字节应 ErrBadEncoding: %v", err)
	}
	if _, err := DecodeHTML([]byte(`<meta charset="x-unknown-charset"><p>x</p>`)); !errors.Is(err, ErrBadEncoding) {
		t.Fatalf("不支持编码应 ErrBadEncoding: %v", err)
	}
	if _, err := DecodeHTML([]byte(`<meta charset="utf-8"><p>` + "中文" + `</p>`)); err != nil {
		t.Fatalf("显式 utf-8 合法应通过: %v", err)
	}
	if _, err := DecodeHTML([]byte("<meta charset=\"utf-8\"><p>\xff\xfe</p>")); !errors.Is(err, ErrBadEncoding) {
		t.Fatalf("显式 utf-8 非法字节应 ErrBadEncoding: %v", err)
	}
	// meta http-equiv content-type 声明
	if s, err := DecodeHTML([]byte(`<meta http-equiv="Content-Type" content="text/html; charset=utf-8"><p>ok</p>`)); err != nil || !strings.Contains(s, "ok") {
		t.Fatalf("http-equiv charset 声明: %q %v", s, err)
	}
	if _, err := DecodeMarkdown(nil); !errors.Is(err, ErrEmpty) {
		t.Fatalf("空 Markdown 应 ErrEmpty: %v", err)
	}
	if _, err := DecodeMarkdown(bytes.Repeat([]byte("a"), MaxInputBytes+1)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("超 2MB Markdown 应 ErrTooLarge: %v", err)
	}
	if _, err := DecodeMarkdown([]byte("a\x00b")); !errors.Is(err, ErrBinary) {
		t.Fatalf("Markdown NUL 应 ErrBinary: %v", err)
	}
}

func TestNormalizeBytesAndGuardMarker(t *testing.T) {
	res, source, err := NormalizeBytes([]byte("<p>hi</p>"))
	if err != nil || source != "<p>hi</p>" || !strings.Contains(string(res.HTML), "<p>hi</p>") {
		t.Fatalf("NormalizeBytes: %v source=%q", err, source)
	}
	if _, _, err := NormalizeBytes([]byte{0xFF, 0xFE}); err == nil {
		// 只有 BOM 没有内容：解码为空白 → ErrEmpty
		t.Fatal("只有 BOM 应失败")
	}
	if _, _, err := NormalizeBytes([]byte("<p>\x00</p>")); !errors.Is(err, ErrBinary) {
		t.Fatalf("NUL 应 ErrBinary: %v", err)
	}
	// 用户伪造守卫标记/基线占位：不静默吞，给 warning 并重新生成；内容不残留
	res = mustNormalize(t, `<script data-xh-policy-guard="1">user_evil()</script><style id="xh-baseline"></style><p>x</p>`)
	if strings.Contains(string(res.HTML), "user_evil") {
		t.Fatalf("伪造守卫脚本内容不应残留: %s", res.HTML)
	}
	if w, ok := hasWarning(res.Warnings, "removed_guard_marker"); !ok || w.Count != 2 {
		t.Fatalf("应警告移除伪造占位: %+v", res.Warnings)
	}
	// 伪造前缀后的海量 meta 仍受 200k 节点闸限制（跳过注入节点不能变成绕过口）
	res = mustNormalize(t, `<p>x</p>`)
	canonicalPrefix := string(res.HTML)
	bodyStart := strings.Index(canonicalPrefix, "<body>") + len("<body>")
	flood := canonicalPrefix[:bodyStart] + strings.Repeat("<i></i>", MaxDOMNodes+10) + canonicalPrefix[bodyStart:]
	if _, err := Normalize(flood); !errors.Is(err, ErrTooManyNodes) {
		t.Fatalf("伪造前缀后海量节点应触发 ErrTooManyNodes，实际 %v", err)
	}
}
