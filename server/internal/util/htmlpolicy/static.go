package htmlpolicy

import (
	"fmt"
	"strings"

	"golang.org/x/net/html"
)

// ResolveImage — 读时把 image:<id> 换成 data: URI；返回空串表示保留原引用。
type ResolveImage func(id string) (string, error)

// RenderForContent — 内容端点渲染（v1 可执行内容）：填基线占位 + 内联图片；
// effectiveJS=false 时同一函数产出静态变体（去 script/on* + CSP script-src 'none'）。
// 不重写 CSP meta（除静态变体降级），不引入新标签/属性。
func RenderForContent(page string, effectiveJS bool, baselineCSS string, resolve ResolveImage) (string, error) {
	doc, err := html.ParseWithOptions(strings.NewReader(page), html.ParseOptionEnableScripting(true))
	if err != nil {
		return "", fmt.Errorf("HTML 解析失败：%w", err)
	}
	if err := applyInlineImages(doc, resolve); err != nil {
		return "", err
	}
	if baselineCSS != "" {
		fillBaseline(doc, baselineCSS)
	}
	if !effectiveJS {
		stripActiveContent(doc)
		setCSPMeta(doc, CSPStatic)
	} else {
		// 可执行内容不重写已有 CSP meta（canonical 自带 CSPV1）；只在缺失时补，响应头另有硬编码 CSP。
		ensureCSPMeta(doc, CSPV1)
	}
	return renderDocHTML(doc)
}

// RenderStatic — 无脚本静态变体（下载 / PDF / inline=1 / static=1）：填基线 + 内联图片 + 去 script/on* + 静态 CSP。
func RenderStatic(page string, baselineCSS string, resolve ResolveImage) (string, error) {
	doc, err := html.ParseWithOptions(strings.NewReader(page), html.ParseOptionEnableScripting(true))
	if err != nil {
		return "", fmt.Errorf("HTML 解析失败：%w", err)
	}
	if err := applyInlineImages(doc, resolve); err != nil {
		return "", err
	}
	stripActiveContent(doc)
	if baselineCSS != "" {
		fillBaseline(doc, baselineCSS)
	}
	setCSPMeta(doc, CSPStatic)
	return renderDocHTML(doc)
}

// FillBaselinePlaceholder — 纯字符串替换：只把空的 <style id="xh-baseline"></style> 占位填上基线 CSS。
// 找不到占位时原样返回（v0 旧页或已填充的页面）。
func FillBaselinePlaceholder(page, baselineCSS string) string {
	const empty = `<style id="xh-baseline"></style>`
	if baselineCSS == "" || !strings.Contains(page, empty) {
		return page
	}
	return strings.Replace(page, empty, `<style id="xh-baseline">`+baselineCSS+`</style>`, 1)
}

func renderDocHTML(doc *html.Node) (string, error) {
	var htmlNode *html.Node
	for ch := doc.FirstChild; ch != nil; ch = ch.NextSibling {
		if ch.Type == html.ElementNode && strings.EqualFold(ch.Data, "html") {
			htmlNode = ch
			break
		}
	}
	if htmlNode == nil {
		return "", fmt.Errorf("HTML 缺少 html 根节点")
	}
	var buf strings.Builder
	buf.WriteString("<!doctype html>")
	if err := html.Render(&buf, htmlNode); err != nil {
		return "", fmt.Errorf("HTML 序列化失败：%w", err)
	}
	return buf.String(), nil
}

// walkElements — 先序遍历（迭代避免深树爆栈），回调返回 false 则跳过子树。
func walkElements(root *html.Node, fn func(n *html.Node)) {
	stack := []*html.Node{root}
	for len(stack) > 0 {
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if n.Type == html.ElementNode {
			fn(n)
		}
		for ch := n.LastChild; ch != nil; ch = ch.PrevSibling {
			stack = append(stack, ch)
		}
	}
}

func findHeadNode(doc *html.Node) *html.Node {
	var head *html.Node
	walkElements(doc, func(n *html.Node) {
		if head == nil && n.Namespace == "" && strings.EqualFold(n.Data, "head") {
			head = n
		}
	})
	return head
}

func applyInlineImages(doc *html.Node, resolve ResolveImage) error {
	if resolve == nil {
		return nil
	}
	var firstErr error
	walkElements(doc, func(n *html.Node) {
		if firstErr != nil || n.Namespace != "" || !strings.EqualFold(n.Data, "img") {
			return
		}
		for i := range n.Attr {
			if !strings.EqualFold(n.Attr[i].Key, "src") {
				continue
			}
			v := strings.TrimSpace(n.Attr[i].Val)
			if len(v) <= len("image:") || !strings.EqualFold(v[:len("image:")], "image:") {
				continue
			}
			id := strings.TrimSpace(v[len("image:"):])
			out, err := resolve(id)
			if err != nil {
				firstErr = err
				return
			}
			if out != "" {
				n.Attr[i].Val = out
			}
		}
	})
	return firstErr
}

// stripActiveContent — 删除所有 script 元素与 on* 事件属性（静态变体用）。
func stripActiveContent(doc *html.Node) {
	var walk func(parent *html.Node)
	walk = func(parent *html.Node) {
		for ch := parent.FirstChild; ch != nil; {
			next := ch.NextSibling
			if ch.Type == html.ElementNode {
				if strings.EqualFold(ch.Data, "script") {
					parent.RemoveChild(ch)
					ch = next
					continue
				}
				keep := ch.Attr[:0]
				for _, a := range ch.Attr {
					key := strings.ToLower(a.Key)
					if strings.HasPrefix(key, "on") && len(key) > 2 {
						continue
					}
					keep = append(keep, a)
				}
				ch.Attr = keep
				walk(ch)
			}
			ch = next
		}
	}
	walk(doc)
}

// fillBaseline — 把基线 CSS 填进 style#xh-baseline 占位；没有占位（v0 旧页）就在 head 末尾插一段（在用户样式之前）。
func fillBaseline(doc *html.Node, baselineCSS string) {
	var baseline *html.Node
	walkElements(doc, func(n *html.Node) {
		if baseline == nil && n.Namespace == "" && strings.EqualFold(n.Data, "style") && attrValue(n, "id") == BaselineStyleID && !hasElementChildren(n) {
			baseline = n
		}
	})
	if baseline != nil {
		for baseline.FirstChild != nil {
			baseline.RemoveChild(baseline.FirstChild)
		}
		if baselineCSS != "" {
			baseline.AppendChild(&html.Node{Type: html.TextNode, Data: baselineCSS})
		}
		return
	}
	head := findHeadNode(doc)
	if head == nil {
		return
	}
	style := &html.Node{Type: html.ElementNode, Data: "style", Attr: []html.Attribute{{Key: "id", Val: BaselineStyleID}}}
	style.AppendChild(&html.Node{Type: html.TextNode, Data: baselineCSS})
	// 放在 head 最前面的 CSP/charset 之后、用户样式之前：基线可被用户样式覆盖。
	anchor := head.FirstChild
	for anchor != nil && anchor.Type == html.ElementNode && strings.EqualFold(anchor.Data, "meta") {
		anchor = anchor.NextSibling
	}
	if anchor == nil {
		head.AppendChild(style)
	} else {
		head.InsertBefore(style, anchor)
	}
}

// ensureCSPMeta — 只在页面缺少 CSP meta 时补一个（已有则原样保留）。
func ensureCSPMeta(doc *html.Node, csp string) {
	found := false
	walkElements(doc, func(n *html.Node) {
		if n.Namespace == "" && strings.EqualFold(n.Data, "meta") &&
			strings.EqualFold(strings.TrimSpace(attrValue(n, "http-equiv")), "Content-Security-Policy") {
			found = true
		}
	})
	if !found {
		setCSPMeta(doc, csp)
	}
}

// setCSPMeta — 把页面里的 CSP meta 改成给定值；没有就补在 charset meta 之后（或 head 开头）。
func setCSPMeta(doc *html.Node, csp string) {
	var cspMeta *html.Node
	var charsetMeta *html.Node
	walkElements(doc, func(n *html.Node) {
		if n.Namespace != "" || !strings.EqualFold(n.Data, "meta") {
			return
		}
		if strings.EqualFold(strings.TrimSpace(attrValue(n, "http-equiv")), "Content-Security-Policy") && cspMeta == nil {
			cspMeta = n
		}
		if strings.EqualFold(attrValue(n, "charset"), "utf-8") && charsetMeta == nil {
			charsetMeta = n
		}
	})
	if cspMeta != nil {
		// 只改 content 属性（没有就补一个）
		for i := range cspMeta.Attr {
			if strings.EqualFold(cspMeta.Attr[i].Key, "content") {
				cspMeta.Attr[i].Val = csp
				return
			}
		}
		cspMeta.Attr = append(cspMeta.Attr, html.Attribute{Key: "content", Val: csp})
		return
	}
	head := findHeadNode(doc)
	if head == nil {
		return
	}
	meta := &html.Node{Type: html.ElementNode, Data: "meta", Attr: []html.Attribute{
		{Key: "http-equiv", Val: "Content-Security-Policy"},
		{Key: "content", Val: csp},
	}}
	if charsetMeta != nil && charsetMeta.Parent == head {
		head.InsertBefore(meta, charsetMeta.NextSibling)
	} else {
		head.InsertBefore(meta, head.FirstChild)
	}
}
