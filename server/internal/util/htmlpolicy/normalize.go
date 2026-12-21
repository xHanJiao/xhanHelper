package htmlpolicy

import (
	"errors"
	"fmt"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/text/unicode/norm"
)

// ---------- 白名单 ----------

// forbiddenDrop — 整棵移除的标签（HTML 与 SVG/MathML 通用，均为小写比较）。
var forbiddenDrop = map[string]bool{
	"iframe": true, "frame": true, "frameset": true, "object": true, "embed": true,
	"applet": true, "portal": true, "link": true, "base": true,
	"noscript": true, "xmp": true, "plaintext": true, "noembed": true, "noframes": true,
	// SMIL 动画（v1 直接剥）
	"animate": true, "set": true, "animatetransform": true, "animatemotion": true, "discard": true,
	"foreignobject": true, "annotation": true, "annotation-xml": true,
}

var htmlAllowedTags = map[string]bool{
	"a": true, "abbr": true, "address": true, "article": true, "aside": true, "audio": true,
	"b": true, "bdi": true, "bdo": true, "blockquote": true, "br": true, "button": true,
	"canvas": true, "caption": true, "cite": true, "code": true, "col": true, "colgroup": true,
	"data": true, "datalist": true, "dd": true, "del": true, "details": true, "dfn": true,
	"dialog": true, "div": true, "dl": true, "dt": true, "em": true, "fieldset": true,
	"figcaption": true, "figure": true, "footer": true, "h1": true, "h2": true, "h3": true,
	"h4": true, "h5": true, "h6": true, "header": true, "hgroup": true, "hr": true, "i": true,
	"img": true, "input": true, "ins": true, "kbd": true, "label": true, "legend": true,
	"li": true, "main": true, "mark": true, "menu": true, "meter": true, "nav": true,
	"ol": true, "optgroup": true, "option": true, "output": true, "p": true, "picture": true,
	"pre": true, "progress": true, "q": true, "rp": true, "rt": true, "ruby": true, "s": true,
	"samp": true, "search": true, "section": true, "select": true, "small": true, "source": true,
	"span": true, "strong": true, "sub": true, "summary": true, "sup": true, "table": true,
	"tbody": true, "td": true, "template": true, "textarea": true, "tfoot": true, "th": true,
	"thead": true, "time": true, "title": true, "tr": true, "track": true, "u": true, "ul": true,
	"var": true, "video": true, "wbr": true, "style": true, "script": true,
}

var svgAllowedTags = map[string]bool{
	"svg": true, "g": true, "defs": true, "symbol": true, "use": true, "image": true,
	"path": true, "rect": true, "circle": true, "ellipse": true, "line": true, "polyline": true,
	"polygon": true, "text": true, "tspan": true, "textpath": true, "title": true, "desc": true,
	"style": true, "lineargradient": true, "radialgradient": true, "stop": true, "pattern": true,
	"clippath": true, "mask": true, "marker": true, "filter": true,
	"fegaussianblur": true, "feoffset": true, "feblend": true, "fecolormatrix": true,
	"fecomponenttransfer": true, "fecomposite": true, "feflood": true, "femerge": true,
	"femergenode": true, "femorphology": true, "feturbulence": true, "fedropshadow": true,
	"a": true,
}

var mathAllowedTags = map[string]bool{
	"math": true, "mi": true, "mn": true, "mo": true, "ms": true, "mtext": true, "mrow": true,
	"mfrac": true, "msqrt": true, "mroot": true, "mstyle": true, "merror": true, "mpadded": true,
	"mphantom": true, "mfenced": true, "menclose": true, "msub": true, "msup": true,
	"msubsup": true, "munder": true, "mover": true, "munderover": true, "mmultiscripts": true,
	"mprescripts": true, "none": true, "mtable": true, "mtr": true, "mtd": true,
	"mlabeledtr": true, "semantics": true, "mspace": true,
}

var globalAttrs = map[string]bool{
	"id": true, "class": true, "title": true, "lang": true, "dir": true, "role": true,
	"hidden": true, "tabindex": true,
}

var htmlTagAttrs = map[string]map[string]bool{
	"a":        {"href": true, "rel": true, "hreflang": true, "type": true},
	"img":      {"src": true, "alt": true, "width": true, "height": true, "loading": true, "decoding": true},
	"video":    {"src": true, "controls": true, "width": true, "height": true, "loop": true, "muted": true, "playsinline": true, "preload": true},
	"audio":    {"src": true, "controls": true, "loop": true, "muted": true, "preload": true},
	"source":   {"src": true, "type": true, "media": true},
	"track":    {"kind": true, "srclang": true, "label": true, "default": true, "src": true},
	"canvas":   {"width": true, "height": true},
	"input":    {"type": true, "name": true, "value": true, "checked": true, "disabled": true, "readonly": true, "placeholder": true, "min": true, "max": true, "step": true, "minlength": true, "maxlength": true, "pattern": true, "required": true, "size": true, "multiple": true, "autocomplete": true, "list": true, "inputmode": true},
	"button":   {"type": true, "name": true, "value": true, "disabled": true},
	"select":   {"name": true, "multiple": true, "disabled": true, "required": true, "size": true},
	"option":   {"value": true, "selected": true, "disabled": true, "label": true},
	"optgroup": {"label": true, "disabled": true},
	"textarea": {"name": true, "rows": true, "cols": true, "placeholder": true, "disabled": true, "readonly": true, "required": true, "maxlength": true, "minlength": true, "wrap": true},
	"label":    {"for": true},
	"fieldset": {"disabled": true, "name": true},
	"output":   {"for": true, "name": true},
	"progress": {"value": true, "max": true},
	"meter":    {"value": true, "min": true, "max": true, "low": true, "high": true, "optimum": true},
	"details":  {"open": true, "name": true},
	"dialog":   {"open": true},
	"ol":       {"start": true, "reversed": true, "type": true},
	"li":       {"value": true},
	"td":       {"colspan": true, "rowspan": true, "headers": true, "scope": true, "abbr": true},
	"th":       {"colspan": true, "rowspan": true, "headers": true, "scope": true, "abbr": true},
	"col":      {"span": true},
	"colgroup": {"span": true},
	"data":     {"value": true},
	"time":     {"datetime": true},
	"del":      {"datetime": true},
	"ins":      {"datetime": true},
	"style":    {"media": true},
	"script":   {"type": true},
	"template": {},
	"title":    {},
}

var svgAttrs = map[string]bool{
	"viewbox": true, "preserveaspectratio": true, "width": true, "height": true, "x": true, "y": true,
	"x1": true, "x2": true, "y1": true, "y2": true, "cx": true, "cy": true, "r": true, "rx": true,
	"ry": true, "fx": true, "fy": true, "fr": true, "d": true, "points": true, "pathlength": true,
	"transform": true, "gradientunits": true, "gradienttransform": true, "spreadmethod": true,
	"offset": true, "stop-color": true, "stop-opacity": true, "fill": true, "fill-opacity": true,
	"fill-rule": true, "stroke": true, "stroke-width": true, "stroke-linecap": true,
	"stroke-linejoin": true, "stroke-miterlimit": true, "stroke-dasharray": true,
	"stroke-dashoffset": true, "stroke-opacity": true, "opacity": true, "color": true,
	"display": true, "visibility": true, "overflow": true, "clip-path": true, "clip-rule": true,
	"mask": true, "filter": true, "marker-start": true, "marker-mid": true, "marker-end": true,
	"marker": true, "paint-order": true, "vector-effect": true, "shape-rendering": true,
	"text-rendering": true, "image-rendering": true, "font-family": true, "font-size": true,
	"font-weight": true, "font-style": true, "text-anchor": true, "dominant-baseline": true,
	"alignment-baseline": true, "letter-spacing": true, "word-spacing": true, "dx": true,
	"dy": true, "rotate": true, "textlength": true, "lengthadjust": true, "startoffset": true,
	"method": true, "spacing": true, "side": true, "href": true, "xlink:href": true,
	"xmlns": true, "xml:lang": true, "xml:space": true, "patternunits": true,
	"patterncontentunits": true, "patterntransform": true, "maskunits": true,
	"maskcontentunits": true, "clippathunits": true, "filterunits": true, "primitiveunits": true,
	"cursor": true, "type": true, "media": true, "in": true, "in2": true, "result": true,
	"stddeviation": true, "mode": true, "values": true, "k1": true, "k2": true, "k3": true, "k4": true,
	"operator": true, "radius": true, "basefrequency": true,
	"numoctaves": true, "seed": true, "stitchtiles": true, "scale": true, "xchannelselector": true,
	"ychannelselector": true, "flood-color": true, "flood-opacity": true, "lighting-color": true,
	"azimuth": true, "elevation": true, "limitingconeangle": true, "pointsatx": true,
	"pointsaty": true, "pointsatz": true, "specularconstant": true, "specularexponent": true,
	"surfacescale": true, "diffuseconstant": true, "kernelmatrix": true, "order": true,
	"divisor": true, "bias": true, "targetx": true, "targety": true, "edgemode": true,
	"preservealpha": true, "tablevalues": true, "slope": true, "intercept": true, "amplitude": true,
	"exponent": true, "transformer": true, "declarative": true, "tabindex": true,
}

// svgPresentationURLAttrs — 值里可能带 url(...) 的 SVG 表现属性：url 只允许 #fragment 或 data:image 栅格。
var svgPresentationURLAttrs = map[string]bool{
	"fill": true, "stroke": true, "filter": true, "clip-path": true, "mask": true,
	"marker-start": true, "marker-mid": true, "marker-end": true, "marker": true, "cursor": true,
}

var mathAttrs = map[string]bool{
	"display": true, "displaystyle": true, "mathvariant": true, "mathsize": true, "mathcolor": true,
	"mathbackground": true, "scriptlevel": true, "lspace": true, "rspace": true, "stretchy": true,
	"symmetric": true, "maxsize": true, "minsize": true, "movablelimits": true, "accent": true,
	"accentunder": true, "fence": true, "separator": true, "form": true, "largeop": true,
	"linethickness": true, "numalign": true, "denomalign": true, "bevelled": true,
	"columnspan": true, "rowspan": true, "columnlines": true, "rowlines": true, "frame": true,
	"framespacing": true, "equalrows": true, "equalcolumns": true, "side": true,
	"minlabelspacing": true, "width": true, "height": true, "depth": true, "voffset": true,
	"notation": true, "columnalign": true, "rowalign": true, "columnspacing": true,
	"rowspacing": true, "columnwidth": true, "dir": true, "href": true, "xlink:href": true,
}

// ---------- 错误包装 ----------

func wrapErr(base error, detail string) error {
	return fmt.Errorf("%w: %s", base, detail)
}

// ---------- 主流程 ----------

// Normalize — 输入已解码文本，输出 canonical HTML（Profile v1）。
func Normalize(raw string, opts ...Options) (*Result, error) {
	var o Options
	if len(opts) > 0 {
		o = opts[0]
	}
	if o.TitleMaxRunes <= 0 {
		o.TitleMaxRunes = MaxArtTitleRunes
	}
	if strings.TrimSpace(raw) == "" {
		return nil, ErrEmpty
	}
	if len(raw) > MaxInputBytes {
		return nil, fmt.Errorf("%w（%d 字节，上限 %d）", ErrTooLarge, len(raw), MaxInputBytes)
	}
	wc := newWarnCollector()
	doc, canonical, ids, err := normalizeCore(raw, wc)
	if err != nil {
		return nil, err
	}
	if err := validateCanonical(string(canonical)); err != nil {
		return nil, wrapErr(ErrInvalidOutput, err.Error())
	}
	res := &Result{HTML: canonical, ImageIDs: ids, Warnings: wc.list()}
	if !o.SkipMeta {
		res.Title = extractTitle(doc, o)
		res.Summary = extractSummary(doc, res.Title)
	}
	return res, nil
}

// NormalizeBytes — 原始字节 → 解码 + 规范化；同时返回解码后的原文（供 source_html 保存）。
func NormalizeBytes(raw []byte, opts ...Options) (*Result, string, error) {
	source, err := DecodeHTML(raw)
	if err != nil {
		return nil, "", err
	}
	res, err := Normalize(source, opts...)
	if err != nil {
		return nil, "", err
	}
	return res, source, nil
}

type cleaner struct {
	wc      *warnCollector
	imgIDs  []string
	imgSeen map[string]bool
}

func normalizeCore(src string, wc *warnCollector) (*html.Node, CanonicalHTML, []string, error) {
	doc, err := html.ParseWithOptions(strings.NewReader(src), html.ParseOptionEnableScripting(true))
	if err != nil {
		if strings.Contains(err.Error(), "open stack of elements exceeds") {
			return nil, "", nil, ErrTooDeep
		}
		return nil, "", nil, fmt.Errorf("HTML 解析失败：%w", err)
	}
	if err := checkDOMLimits(doc, injectedHeadPrefix(doc)); err != nil {
		return nil, "", nil, err
	}
	htmlNode := findElement(doc, "html", "")
	if htmlNode == nil {
		return nil, "", nil, errors.New("HTML 解析失败：缺少 html 根节点")
	}
	head := findElement(htmlNode, "head", "")
	body := findElement(htmlNode, "body", "")
	if head == nil {
		head = &html.Node{Type: html.ElementNode, Data: "head"}
		htmlNode.InsertBefore(head, htmlNode.FirstChild)
	}
	if body == nil {
		body = &html.Node{Type: html.ElementNode, Data: "body"}
		htmlNode.AppendChild(body)
	}

	c := &cleaner{wc: wc, imgSeen: map[string]bool{}}
	c.cleanAttrs(htmlNode, "")
	c.cleanAttrs(body, "")
	c.cleanChildren(head)
	c.cleanChildren(body)

	// 采集用户 head 子节点
	var userHead []*html.Node
	for head.FirstChild != nil {
		ch := head.FirstChild
		head.RemoveChild(ch)
		userHead = append(userHead, ch)
	}
	// 重建 head 固定前缀：charset → CSP → baseline 占位 → 守卫 → 用户 head
	charsetMeta := &html.Node{Type: html.ElementNode, Data: "meta", Attr: []html.Attribute{{Key: "charset", Val: "utf-8"}}}
	cspMeta := &html.Node{Type: html.ElementNode, Data: "meta", Attr: []html.Attribute{
		{Key: "http-equiv", Val: "Content-Security-Policy"},
		{Key: "content", Val: CSPV1},
	}}
	baseline := &html.Node{Type: html.ElementNode, Data: "style", Attr: []html.Attribute{{Key: "id", Val: BaselineStyleID}}}
	guard := &html.Node{Type: html.ElementNode, Data: "script", Attr: []html.Attribute{{Key: GuardMarkerAttr, Val: "1"}}}
	guard.AppendChild(&html.Node{Type: html.TextNode, Data: guardScript})
	for _, n := range []*html.Node{charsetMeta, cspMeta, baseline, guard} {
		head.AppendChild(n)
	}
	for _, n := range userHead {
		head.AppendChild(n)
	}

	var buf strings.Builder
	buf.WriteString("<!doctype html>")
	if err := html.Render(&buf, htmlNode); err != nil {
		return nil, "", nil, fmt.Errorf("HTML 序列化失败：%w", err)
	}
	out := buf.String()
	if len(out) > MaxInlineBytes {
		return nil, "", nil, fmt.Errorf("%w（页面 %d 字节，上限 %d）", ErrTooLarge, len(out), MaxInlineBytes)
	}
	return doc, CanonicalHTML(out), c.imgIDs, nil
}

// injectedHeadPrefix — 只把 head 最前部「精确匹配 canonical 固定前缀」的四个注入节点
// （charset meta / CSP meta / 空基线占位 / 守卫脚本）排除出用户 DOM 节点计数/深度闸。
// 用户伪造同名 meta/守卫脚本/Style 不计入豁免，仍受 200k 节点与 256 层限制。
func injectedHeadPrefix(doc *html.Node) map[*html.Node]bool {
	marks := map[*html.Node]bool{}
	htmlNode := findElement(doc, "html", "")
	if htmlNode == nil {
		return marks
	}
	head := findElement(htmlNode, "head", "")
	if head == nil {
		return marks
	}
	var elems []*html.Node
	for ch := head.FirstChild; ch != nil && len(elems) < 4; ch = ch.NextSibling {
		if ch.Type == html.ElementNode {
			elems = append(elems, ch)
		}
	}
	if len(elems) < 4 {
		return marks
	}
	m0, m1, st, sc := elems[0], elems[1], elems[2], elems[3]
	if m0.Data != "meta" || len(m0.Attr) != 1 || attrValue(m0, "charset") != "utf-8" {
		return marks
	}
	if m1.Data != "meta" || len(m1.Attr) != 2 || !strings.EqualFold(attrValue(m1, "http-equiv"), "Content-Security-Policy") || attrValue(m1, "content") != CSPV1 {
		return marks
	}
	if st.Data != "style" || len(st.Attr) != 1 || attrValue(st, "id") != BaselineStyleID || hasElementChildren(st) || strings.TrimSpace(textContentRaw(st)) != "" {
		return marks
	}
	if sc.Data != "script" || len(sc.Attr) != 1 || !hasAttr(sc, GuardMarkerAttr) || textContentRaw(sc) != guardScript {
		return marks
	}
	for _, n := range elems {
		marks[n] = true
	}
	return marks
}

func checkDOMLimits(doc *html.Node, injected map[*html.Node]bool) error {
	type item struct {
		n     *html.Node
		depth int
	}
	stack := []item{{doc, 0}}
	count := 0
	for len(stack) > 0 {
		it := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		count++
		if count > MaxDOMNodes {
			return ErrTooManyNodes
		}
		if it.depth > MaxDOMDepth {
			return ErrTooDeep
		}
		for ch := it.n.LastChild; ch != nil; ch = ch.PrevSibling {
			if ch.Type == html.DoctypeNode || injected[ch] {
				continue
			}
			d := it.depth
			if ch.Type == html.ElementNode {
				tag := strings.ToLower(ch.Data)
				if ch.Namespace != "" || (tag != "html" && tag != "head" && tag != "body") {
					d++
				}
			}
			stack = append(stack, item{ch, d})
		}
	}
	return nil
}

func findElement(root *html.Node, tag, ns string) *html.Node {
	if root.Type == html.ElementNode && strings.EqualFold(root.Data, tag) && root.Namespace == ns {
		return root
	}
	for ch := root.FirstChild; ch != nil; ch = ch.NextSibling {
		if got := findElement(ch, tag, ns); got != nil {
			return got
		}
	}
	return nil
}

func (c *cleaner) cleanChildren(parent *html.Node) {
	for child := parent.FirstChild; child != nil; {
		next := child.NextSibling
		switch child.Type {
		case html.TextNode:
			// 文本原样保留
		case html.CommentNode, html.DoctypeNode:
			parent.RemoveChild(child)
		case html.ElementNode:
			c.processElement(parent, child)
		default:
			parent.RemoveChild(child)
		}
		child = next
	}
}

func (c *cleaner) unwrap(parent, n *html.Node) {
	c.cleanChildren(n)
	for n.FirstChild != nil {
		ch := n.FirstChild
		n.RemoveChild(ch)
		parent.InsertBefore(ch, n)
	}
	parent.RemoveChild(n)
}

func warnCode(tag, ns string) (code, message string, ok bool) {
	switch tag {
	case "iframe", "frame", "frameset", "object", "embed", "applet", "portal":
		return "removed_embedded", "已移除可嵌入内容（iframe/object/embed 等）", true
	case "link", "base":
		return "removed_external_resource", "已移除外部资源/基址标签（link/base）", true
	case "noscript", "xmp", "plaintext", "noembed", "noframes":
		return "removed_parse_hazard", "已移除解析敏感标签（noscript/xmp 等）", true
	case "animate", "set", "animatetransform", "animatemotion", "discard":
		return "removed_smil", "已移除 SVG 动画（SMIL）", true
	case "foreignobject", "annotation", "annotation-xml":
		return "removed_embedded", "已移除可嵌入外部内容的标签（foreignObject/annotation-xml）", true
	}
	return "", "", false
}

func (c *cleaner) processElement(parent, n *html.Node) {
	ns := n.Namespace
	tag := strings.ToLower(n.Data)

	// fixed point：丢掉自己上次注入的占位 style / 守卫脚本，再重建
	if ns == "" && tag == "style" && attrValue(n, "id") == BaselineStyleID && !hasElementChildren(n) && strings.TrimSpace(textContentRaw(n)) == "" {
		c.wc.add("removed_guard_marker", "已移除伪造/残留的注入占位（基线占位/守卫脚本），由服务端重新生成", 1)
		parent.RemoveChild(n)
		return
	}
	if ns == "" && tag == "script" && hasAttr(n, GuardMarkerAttr) {
		c.wc.add("removed_guard_marker", "已移除伪造/残留的注入占位（基线占位/守卫脚本），由服务端重新生成", 1)
		parent.RemoveChild(n)
		return
	}

	if forbiddenDrop[tag] {
		if code, msg, ok := warnCode(tag, ns); ok {
			c.wc.add(code, msg, 1)
		}
		parent.RemoveChild(n)
		return
	}
	if tag == "meta" {
		parent.RemoveChild(n)
		return
	}
	// SVG/MathML 里的 script 一律不要
	if (ns == "svg" || ns == "math") && tag == "script" {
		parent.RemoveChild(n)
		return
	}
	if ns == "" && tag == "form" {
		c.unwrap(parent, n)
		return
	}

	switch ns {
	case "":
		switch tag {
		case "script":
			c.cleanScript(parent, n)
			return
		case "style":
			c.cleanStyleNode(parent, n)
			return
		case "input":
			if strings.EqualFold(strings.TrimSpace(attrValue(n, "type")), "file") {
				c.wc.add("removed_file_input", "已移除文件选择控件（input type=file）", 1)
				parent.RemoveChild(n)
				return
			}
		}
		if !htmlAllowedTags[tag] {
			c.unwrap(parent, n)
			return
		}
	case "svg":
		if tag == "style" {
			c.cleanStyleNode(parent, n)
			return
		}
		if !svgAllowedTags[tag] {
			c.unwrap(parent, n)
			return
		}
	case "math":
		if tag == "style" {
			c.cleanStyleNode(parent, n)
			return
		}
		if !mathAllowedTags[tag] {
			c.unwrap(parent, n)
			return
		}
	default:
		// 未知命名空间：解包（白名单外）
		c.unwrap(parent, n)
		return
	}

	c.cleanAttrs(n, ns)
	c.cleanChildren(n)
}

func (c *cleaner) cleanScript(parent, n *html.Node) {
	if hasAttr(n, "src") {
		c.wc.add("removed_external_script", "已移除外部或非内联脚本（script src / 不支持的 type）", 1)
		parent.RemoveChild(n)
		return
	}
	typ := strings.ToLower(strings.TrimSpace(attrValue(n, "type")))
	if typ != "" && typ != "text/javascript" && typ != "application/javascript" {
		c.wc.add("removed_external_script", "已移除外部或非内联脚本（script src / 不支持的 type）", 1)
		parent.RemoveChild(n)
		return
	}
	// 保留内联 JS 文本原样；只留白名单属性并做 lint
	c.cleanAttrs(n, "")
	for ch := n.FirstChild; ch != nil; {
		next := ch.NextSibling
		if ch.Type == html.TextNode {
			c.lintJS(ch.Data)
		} else {
			n.RemoveChild(ch)
		}
		ch = next
	}
	_ = parent
}

func (c *cleaner) cleanStyleNode(parent, n *html.Node) {
	c.cleanAttrs(n, n.Namespace)
	removedTotal := 0
	for ch := n.FirstChild; ch != nil; {
		next := ch.NextSibling
		if ch.Type == html.TextNode {
			cleaned, removed := CleanCSS(ch.Data)
			ch.Data = cleaned
			removedTotal += removed
		} else {
			n.RemoveChild(ch)
		}
		ch = next
	}
	if removedTotal > 0 {
		c.wc.add("removed_css_external", "已移除 CSS 中的外链或危险写法（url/@import/expression 等）", removedTotal)
	}
	_ = parent
}

func (c *cleaner) lintJS(text string) {
	if text == "" {
		return
	}
	for _, p := range jsLintPatterns {
		n := strings.Count(text, p.needle)
		if n > 0 {
			c.wc.add("js_suspicious_pattern", "脚本包含可能尝试外链/导航的写法："+p.label+"（沙箱会限制但无法完全阻止浏览器跳转）", n)
		}
	}
}

var jsLintPatterns = []struct {
	label  string
	needle string
}{
	{"location", "location"},
	{"window.open", "window.open"},
	{"fetch(", "fetch("},
	{"XMLHttpRequest", "XMLHttpRequest"},
	{"WebSocket", "WebSocket"},
	{"sendBeacon", "sendBeacon"},
	{"document.cookie", "document.cookie"},
	{"localStorage", "localStorage"},
	{"eval(", "eval("},
	{"Function(", "Function("},
	{"import(", "import("},
	{"https?://", "://"},
	{"protocol-relative-url", "//"},
}

func (c *cleaner) cleanAttrs(n *html.Node, ns string) {
	tag := strings.ToLower(n.Data)
	out := n.Attr[:0]
	seenAttr := make(map[string]bool, len(n.Attr))
	for _, a := range n.Attr {
		keyRaw := a.Key
		key := strings.ToLower(keyRaw)
		if a.Namespace == "xlink" && key == "href" {
			key = "xlink:href"
		}
		if seenAttr[key] {
			continue // 重复属性按 HTML 标准取首值
		}
		seenAttr[key] = true
		val := a.Val

		// 全局属性
		if key == "style" {
			cleaned, removed := CleanCSS(val)
			if removed > 0 {
				c.wc.add("removed_css_external", "已移除 CSS 中的外链或危险写法（url/@import/expression 等）", removed)
			}
			if strings.TrimSpace(cleaned) == "" {
				continue
			}
			out = append(out, html.Attribute{Key: "style", Val: cleaned})
			continue
		}
		if strings.HasPrefix(key, "on") && len(key) > 2 {
			c.lintJS(val)
			out = append(out, html.Attribute{Key: key, Val: val})
			continue
		}
		if strings.HasPrefix(key, "aria-") || strings.HasPrefix(key, "data-") {
			out = append(out, html.Attribute{Key: key, Val: val})
			continue
		}

		// 标签/命名空间专有属性
		switch ns {
		case "":
			if !htmlTagAttrs[tag][key] && !globalAttrs[key] {
				continue
			}
		case "svg":
			if !svgAttrs[key] && !globalAttrs[key] {
				continue
			}
		case "math":
			if !mathAttrs[key] && !globalAttrs[key] {
				continue
			}
		}
		// globalAttrs 在 SVG/MathML 下也要 key 小写化？SVG 的 global 属性本来小写
		if globalAttrs[key] && ns == "" {
			keyRaw = key
		}

		// URL / 特殊属性策略
		if ns == "" {
			switch {
			case tag == "img" && key == "src":
				v := strings.TrimSpace(val)
				if canonical, ok := isAllowedImageRef(v); ok {
					c.addImageID(strings.TrimPrefix(canonical, "image:"))
					out = append(out, html.Attribute{Key: key, Val: canonical})
				} else if isAllowedDataImage(v) {
					out = append(out, html.Attribute{Key: key, Val: v})
				} else if len(strings.ToLower(v)) >= len("image:") && strings.HasPrefix(strings.ToLower(v), "image:") {
					c.wc.add("removed_invalid_image_ref", "已移除无效的图片引用（image:<id> 格式不正确）", 1)
				} else if v != "" {
					c.wc.add("removed_external_image", "已移除外链图片/媒体资源", 1)
				}
				continue
			case (tag == "video" || tag == "audio" || tag == "source") && key == "src":
				v := strings.TrimSpace(val)
				if isAllowedDataMedia(v) {
					out = append(out, html.Attribute{Key: key, Val: v})
				} else if v != "" {
					c.wc.add("removed_external_image", "已移除外链图片/媒体资源", 1)
				}
				continue
			case tag == "track" && key == "src":
				if strings.TrimSpace(val) != "" {
					c.wc.add("removed_external_image", "已移除外链图片/媒体资源", 1)
				}
				continue
			case tag == "a" && key == "href":
				v, ok := cleanFragmentURL(val)
				if !ok {
					c.wc.add("removed_unsafe_url", "已移除外部或危险链接（仅保留页内锚点）", 1)
					continue
				}
				out = append(out, html.Attribute{Key: key, Val: v})
				continue
			}
		} else {
			// SVG / MathML
			if key == "href" || key == "xlink:href" {
				v, ok := cleanFragmentURL(val)
				if !ok {
					c.wc.add("removed_unsafe_url", "已移除外部或危险链接（仅保留页内锚点）", 1)
					continue
				}
				out = append(out, html.Attribute{Key: key, Val: v})
				continue
			}
			if ns == "svg" && svgPresentationURLAttrs[key] {
				if !validateSVGPresentationValue(val) {
					c.wc.add("removed_css_external", "已移除 CSS/SVG 中的外链或危险写法", 1)
					continue
				}
			}
		}

		a.Key = keyRaw
		a.Namespace = ""
		a.Val = val
		out = append(out, a)
	}
	n.Attr = out
}

func (c *cleaner) addImageID(id string) {
	if !c.imgSeen[id] {
		c.imgSeen[id] = true
		c.imgIDs = append(c.imgIDs, id)
	}
}

// cleanFragmentURL — URL 只允许页内锚点 #fragment（去首尾空白/控制字符）。
func cleanFragmentURL(v string) (string, bool) {
	s := strings.TrimSpace(v)
	if s == "" {
		return "", false
	}
	if s[0] != '#' {
		return "", false
	}
	return s, true
}

// validateSVGPresentationValue — 表现属性值里的所有 url(...) 只允许 #fragment 或 data:image 栅格。
func validateSVGPresentationValue(val string) bool {
	decoded := cssUnescape(val)
	lower := strings.ToLower(decoded)
	idx := 0
	for {
		pos := strings.Index(lower[idx:], "url(")
		if pos < 0 {
			return true
		}
		start := idx + pos + len("url(")
		// 找配对的 )
		end := -1
		quote := byte(0)
		for i := start; i < len(decoded); i++ {
			c := decoded[i]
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
			if c == ')' {
				end = i
				break
			}
		}
		if end < 0 {
			return false
		}
		inner := strings.TrimSpace(decoded[start:end])
		inner = trimCSSQuotes(inner)
		if !(strings.HasPrefix(inner, "#") && len(inner) > 1) && !isAllowedDataImage(inner) {
			return false
		}
		idx = end + 1
		if idx >= len(decoded) {
			return true
		}
	}
}

func attrValue(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			return a.Val
		}
	}
	return ""
}

func hasAttr(n *html.Node, key string) bool {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			return true
		}
	}
	return false
}

func hasElementChildren(n *html.Node) bool {
	for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
		if ch.Type == html.ElementNode {
			return true
		}
	}
	return false
}

func textContentRaw(n *html.Node) string {
	var b strings.Builder
	for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
		if ch.Type == html.TextNode {
			b.WriteString(ch.Data)
		}
	}
	return b.String()
}

// ---------- 输出校验（fixed point + 不变量） ----------

func validateCanonical(canonical string) error {
	doc, err := html.ParseWithOptions(strings.NewReader(canonical), html.ParseOptionEnableScripting(true))
	if err != nil {
		return fmt.Errorf("二次解析失败：%w", err)
	}
	htmlNode := findElement(doc, "html", "")
	if htmlNode == nil {
		return errors.New("缺少 html 根节点")
	}
	head := findElement(htmlNode, "head", "")
	if head == nil {
		return errors.New("缺少 head")
	}
	if err := checkCanonicalInvariants(doc, head); err != nil {
		return err
	}
	// fixed point：再规范化一遍必须逐字节一致
	fresh := newWarnCollector()
	_, again, _, err := normalizeCore(canonical, fresh)
	if err != nil {
		return fmt.Errorf("二次规范化失败：%w", err)
	}
	if string(again) != canonical {
		return errors.New("规范化结果不是固定点（再次规范化发生变化）")
	}
	return nil
}

func checkCanonicalInvariants(doc, head *html.Node) error {
	// head 最前四个元素必须是 charset meta → CSP meta → baseline 占位 → 守卫 script
	var headElems []*html.Node
	for ch := head.FirstChild; ch != nil; ch = ch.NextSibling {
		if ch.Type == html.ElementNode {
			headElems = append(headElems, ch)
		}
	}
	if len(headElems) < 4 {
		return errors.New("head 头部缺少固定注入节点")
	}
	m0, m1, st, sc := headElems[0], headElems[1], headElems[2], headElems[3]
	if m0.Data != "meta" || attrValue(m0, "charset") != "utf-8" || len(m0.Attr) != 1 {
		return errors.New("head 首项不是 charset meta")
	}
	if m1.Data != "meta" || !strings.EqualFold(attrValue(m1, "http-equiv"), "Content-Security-Policy") || attrValue(m1, "content") != CSPV1 {
		return errors.New("head 第二项不是 CSP meta")
	}
	if st.Data != "style" || attrValue(st, "id") != BaselineStyleID || strings.TrimSpace(textContentRaw(st)) != "" {
		return errors.New("head 第三项不是空的基线占位 style")
	}
	if sc.Data != "script" || !hasAttr(sc, GuardMarkerAttr) || hasAttr(sc, "src") {
		return errors.New("head 第四项不是守卫脚本")
	}
	// 全树检查：无注释、无 meta 残留、script 无 src、禁止标签不残留
	type item struct{ n *html.Node }
	stack := []item{{doc}}
	metaCount := 0
	for len(stack) > 0 {
		it := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		n := it.n
		if n.Type == html.CommentNode {
			return errors.New("输出残留注释")
		}
		if n.Type == html.ElementNode {
			tag := strings.ToLower(n.Data)
			if forbiddenDrop[tag] {
				return fmt.Errorf("输出残留禁止标签 <%s>", tag)
			}
			if tag == "meta" {
				metaCount++
				if n != m0 && n != m1 {
					return errors.New("输出残留用户 meta")
				}
			}
			if tag == "script" {
				if hasAttr(n, "src") {
					return errors.New("输出 script 带 src")
				}
				typ := strings.ToLower(strings.TrimSpace(attrValue(n, "type")))
				if typ != "" && typ != "text/javascript" && typ != "application/javascript" {
					return errors.New("输出 script type 不在白名单")
				}
			}
		}
		for ch := n.LastChild; ch != nil; ch = ch.PrevSibling {
			stack = append(stack, item{ch})
		}
	}
	if metaCount != 2 {
		return fmt.Errorf("输出 meta 数量异常：%d", metaCount)
	}
	return nil
}

// ---------- 标题 / 摘要提取 ----------

func findElementOutsideTemplate(root *html.Node, tag string) *html.Node {
	if root.Type == html.ElementNode {
		if strings.EqualFold(root.Data, "template") {
			return nil
		}
		if strings.EqualFold(root.Data, tag) && root.Namespace == "" {
			return root
		}
	}
	for ch := root.FirstChild; ch != nil; ch = ch.NextSibling {
		if got := findElementOutsideTemplate(ch, tag); got != nil {
			return got
		}
	}
	return nil
}

func extractTitle(doc *html.Node, o Options) string {
	// 1) <title>
	if t := findElementOutsideTemplate(doc, "title"); t != nil {
		if s := cleanMetaText(textContentRaw(t)); s != "" {
			return truncateRunes(s, o.TitleMaxRunes)
		}
	}
	// 2) 首个 <h1>（忽略 script/style/template 文本）
	if h1 := findElementOutsideTemplate(doc, "h1"); h1 != nil {
		var b strings.Builder
		collectText(h1, &b)
		if s := cleanMetaText(b.String()); s != "" {
			return truncateRunes(s, o.TitleMaxRunes)
		}
	}
	// 3) 回退（文件名）
	if s := cleanMetaText(o.FallbackTitle); s != "" {
		return truncateRunes(s, o.TitleMaxRunes)
	}
	return ""
}

func extractSummary(doc *html.Node, title string) string {
	var body *html.Node
	if htmlNode := findElement(doc, "html", ""); htmlNode != nil {
		body = findElement(htmlNode, "body", "")
	}
	if body == nil {
		body = doc
	}
	var b strings.Builder
	collectText(body, &b)
	s := cleanMetaText(b.String())
	if s == "" {
		return truncateRunes(norm.NFC.String(title), MaxSummaryRunes)
	}
	r := []rune(s)
	limit := SummaryPrefixRunes
	if limit > MaxSummaryRunes-1 {
		limit = MaxSummaryRunes - 1
	}
	if len(r) > limit {
		return string(r[:limit]) + "…"
	}
	return truncateRunes(s, MaxSummaryRunes)
}

// collectText — 提取纯文本：跳过 script/style/template，<br> 与块边界补空格。
func collectText(n *html.Node, b *strings.Builder) {
	for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
		switch ch.Type {
		case html.TextNode:
			b.WriteString(ch.Data)
		case html.ElementNode:
			tag := strings.ToLower(ch.Data)
			if tag == "script" || tag == "style" || tag == "template" {
				continue
			}
			if tag == "br" {
				b.WriteByte(' ')
				continue
			}
			collectText(ch, b)
			b.WriteByte(' ')
		}
	}
}

// ---------- 工具（供其它包用） ----------
