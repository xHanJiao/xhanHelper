// Package htmlsanitize — 入库前的 HTML 清洗与校验。
//
// 目标不是"消毒所有东西"：渲染侧还会关掉 JS（见 docs/design/html-artifact §9.2），
// 这里挡的是**没有 JS 也会发生**的事——iframe 框本机文件、外链发请求、meta 跳转。
// 两道闸都得在：清洗挡前者，`javaScriptEnabled = false` 挡清洗漏了的情况。
package htmlsanitize

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"golang.org/x/net/html"
)

const (
	// MaxBytes — 模型给的 HTML 上限（内联图片之前），挡误存巨型 HTML。
	MaxBytes = 2 << 20
	// MaxInlineBytes — 内联图片之后的整页上限。单张图先由 imgshrink 压到最长边 1600，
	// 所以这里的字节数基本只由张数决定（见 docs/design/html-artifact §4.3）。
	// 这里兜住"很多张中等图"叠出的大页面。
	MaxInlineBytes = 8 << 20
	// MinBytes — 下限，挡空壳。
	MinBytes = 200
)

// ErrTooShort — 短于 MinBytes。patch 删块删空整页时用它给出下一步，
// 而不是让模型看到「不像一个完整页面」这种对删除操作毫无提示的文案。
var ErrTooShort = errors.New("HTML 太短")

// dropTags — 必须删掉的标签。`script` 关 JS 后虽然惰性，留着也是脏数据；
// iframe/object/embed 在 file:// 或任意页面里都能把本机内容框进来，必须删。
var dropTags = map[string]bool{
	"script": true, "iframe": true, "object": true, "embed": true, "applet": true,
	"frame": true, "frameset": true, "link": true, "meta": true, "base": true,
	"form": true, "input": true, "button": true, "select": true, "textarea": true,
}

// urlAttrs — 这些属性的值一律只允许页内锚点或 data:image。
var urlAttrs = map[string]bool{
	"src": true, "href": true, "xlink:href": true, "poster": true,
	"action": true, "formaction": true, "srcset": true, "data": true, "background": true,
}

var cssURLRe = regexp.MustCompile(`(?i)url\(\s*(['"]?)([^'")]*)(['"]?)\s*\)`)

const (
	// blob: 给 Web 灵阅（blob 文档里换 objectURL）；image: 给 App 的自定义 scheme。
	// 两者都不是外网地址，页面里也不会出现别的 img src（清洗时已只放行 data:/image:）。
	cspContent = "default-src 'none'; img-src data: blob: image:; font-src data:; style-src 'unsafe-inline'"
)

// ProcessKeepingImageRefs — 校验 + 清洗 + 注入 charset/CSP，保留 `image:<id>` 引用，返回去重后的 id（按出现顺序）。
//
// 顺序有意固定：先把 CSS 背景图引用挡掉（cleanCSS 会静默换成 none），再清洗，
// **清洗完才采集**——被 dropTags 删掉的节点、被剥掉 src 的 img 不计入引用，
// 保证 image_refs 与最终入库正文一致。id 的存在性/归属由调用方批量校验。
//
// 版式基线**不在这里注入**：基线是渲染期的表现层，写在库里就没法回溯
// （改一次版式要求把所有历史页面重新生成）。客户端加载时再插，见
// docs/design/html-artifact/design.md §9.3。
func ProcessKeepingImageRefs(raw string) (string, []string, error) {
	doc, err := parseChecked(raw)
	if err != nil {
		return "", nil, err
	}
	if err := rejectBadImageRefs(doc); err != nil {
		return "", nil, err
	}
	cleanNode(doc)
	ids, err := collectImageRefs(doc)
	if err != nil {
		return "", nil, err
	}

	head := ensureHead(doc)
	// 注入到 head 最前面（版本是服务端契约，和渲染期基线互不影响）。
	// charset 必须打头：页面被下载成文件后没有 HTTP 头，浏览器只能靠它定编码，
	// 缺了就会把 UTF-8 中文按西文猜成乱码。
	anchor := head.FirstChild
	for _, n := range []*html.Node{
		textNode("\n"),
		{Type: html.ElementNode, Data: "meta", Attr: []html.Attribute{{Key: "charset", Val: "utf-8"}}},
		textNode("\n"),
		{Type: html.ElementNode, Data: "meta", Attr: []html.Attribute{
			{Key: "http-equiv", Val: "Content-Security-Policy"},
			{Key: "content", Val: cspContent},
		}},
		textNode("\n"),
	} {
		head.InsertBefore(n, anchor)
	}

	out, err := renderPage(doc)
	if err != nil {
		return "", nil, err
	}
	return out, ids, nil
}

// parseChecked — 长度 / 截断 / 解析三道闸。
func parseChecked(raw string) (*html.Node, error) {
	if len(raw) > MaxBytes {
		return nil, fmt.Errorf("HTML 太大（%d 字节，上限 %d）", len(raw), MaxBytes)
	}
	if len(strings.TrimSpace(raw)) < MinBytes {
		return nil, fmt.Errorf("%w（不足 %d 字节），不像一个完整页面", ErrTooShort, MinBytes)
	}
	// 截断的第一信号：没有收尾标签。项目没有 finish_reason==length 处理，
	// max_tokens 触顶是静默硬截断，半张页面绝不能入库。
	if !strings.Contains(strings.ToLower(raw), "</html>") {
		return nil, errors.New("HTML 不完整：缺少 </html> 收尾（可能是输出被截断），请重新生成完整页面")
	}
	doc, err := html.Parse(strings.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("HTML 解析失败：%w", err)
	}
	return doc, nil
}

func renderPage(doc *html.Node) (string, error) {
	var buf strings.Builder
	if err := html.Render(&buf, doc); err != nil {
		return "", fmt.Errorf("HTML 序列化失败：%w", err)
	}
	out := buf.String()
	if len(out) > MaxInlineBytes {
		return "", fmt.Errorf("页面太大（%d 字节，上限 %d）：少放几张图或换小一点的图", len(out), MaxInlineBytes)
	}
	return out, nil
}

// imageScheme — 产物页里引用图床图片的写法：`<img src="image:<id>">`。
const imageScheme = "image:"

// cssImageRefRe — CSS 里的图片引用（url(image:<id>)）。v1 不支持背景图，
// 命中就报错：让 cleanCSS 静默换成 none 等于"用户点名要的图悄悄没了"。
var cssImageRefRe = regexp.MustCompile(`(?i)url\(\s*['"]?` + imageScheme)

// rejectBadImageRefs — 清洗前能判死的两类引用错误：
//   - CSS 背景图（cleanCSS 会静默换成 none，等于用户点名要的图悄悄没了）
//   - `<img src="image:">` 空 id（cleanAttrs 会把 src 剥掉，同样静默少图）
func rejectBadImageRefs(root *html.Node) error {
	var walk func(n *html.Node) error
	walk = func(n *html.Node) error {
		if n.Type == html.ElementNode {
			if err := rejectCSSImageRef(n); err != nil {
				return err
			}
			if strings.EqualFold(n.Data, "img") {
				for _, a := range n.Attr {
					if !strings.EqualFold(a.Key, "src") {
						continue
					}
					v := strings.TrimSpace(a.Val)
					if len(v) < len(imageScheme) || !strings.EqualFold(v[:len(imageScheme)], imageScheme) {
						continue
					}
					if strings.TrimSpace(v[len(imageScheme):]) == "" {
						return errors.New("图片引用缺少 id（写 <img src=\"image:<id>\">）")
					}
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if err := walk(c); err != nil {
				return err
			}
		}
		return nil
	}
	return walk(root)
}

// rejectCSSImageRef — 单个节点的 CSS 背景图检查（style 属性 + style 元素）。
func rejectCSSImageRef(n *html.Node) error {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, "style") && cssImageRefRe.MatchString(a.Val) {
			return errors.New("CSS 背景图不支持图片引用：图片只能放 <img src=\"image:<id>\">")
		}
	}
	if strings.EqualFold(n.Data, "style") {
		for t := n.FirstChild; t != nil; t = t.NextSibling {
			if t.Type == html.TextNode && cssImageRefRe.MatchString(t.Data) {
				return errors.New("CSS 背景图不支持图片引用：图片只能放 <img src=\"image:<id>\">")
			}
		}
	}
	return nil
}

// collectImageRefs — 收集 img[src=image:<id>] 的去重 id（按出现顺序）。
// 调用方保证在 cleanNode 之后调用：只统计最终正文里真的还在的图，refs 与入库正文一致。
func collectImageRefs(root *html.Node) ([]string, error) {
	seen := make(map[string]bool, 4)
	ids := make([]string, 0, 4)
	var walk func(n *html.Node) error
	walk = func(n *html.Node) error {
		if n.Type == html.ElementNode && strings.EqualFold(n.Data, "img") {
			for _, a := range n.Attr {
				if !strings.EqualFold(a.Key, "src") {
					continue
				}
				v := strings.TrimSpace(a.Val)
				if len(v) < len(imageScheme) || !strings.EqualFold(v[:len(imageScheme)], imageScheme) {
					continue
				}
				id := strings.TrimSpace(v[len(imageScheme):])
				if id == "" {
					return errors.New("图片引用缺少 id（写 <img src=\"image:<id>\">）")
				}
				if !seen[id] {
					seen[id] = true
					ids = append(ids, id)
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if err := walk(c); err != nil {
				return err
			}
		}
		return nil
	}
	return ids, walk(root)
}

// CollectImageRefs — 只读地从一段已入库 HTML 里提取图片 id（回填命令用）。
// CSS 背景图/空 id 这类坏引用让调用方跳过整页（与写入时的判定一致）。
func CollectImageRefs(page string) ([]string, error) {
	doc, err := html.Parse(strings.NewReader(page))
	if err != nil {
		return nil, fmt.Errorf("HTML 解析失败：%w", err)
	}
	if err := rejectBadImageRefs(doc); err != nil {
		return nil, err
	}
	return collectImageRefs(doc)
}

// RenderImageRefs — 读时渲染：把 img[src=image:<id>] 换成 resolve 返回的地址。
// extraSources 非空时同时把页面 meta CSP 的 img-src 扩到这些来源（分享页需要请求 origin）。
//
// 与写入路径的区别：不再清洗（入库时已经清过），只做 src 替换 + CSP 调整。
// resolve 返回空串表示保留原引用（调用方已决定降级），返回 error 则整体失败。
func RenderImageRefs(page string, resolve func(id string) (string, error), extraSources ...string) (string, error) {
	doc, err := html.Parse(strings.NewReader(page))
	if err != nil {
		return "", fmt.Errorf("HTML 解析失败：%w", err)
	}
	var walk func(n *html.Node) error
	walk = func(n *html.Node) error {
		if n.Type == html.ElementNode {
			if strings.EqualFold(n.Data, "img") {
				for i, a := range n.Attr {
					if !strings.EqualFold(a.Key, "src") {
						continue
					}
					v := strings.TrimSpace(a.Val)
					if !isImageRef(v) {
						continue
					}
					id := strings.TrimSpace(v[len(imageScheme):])
					out, err := resolve(id)
					if err != nil {
						return err
					}
					if out != "" {
						n.Attr[i].Val = out
					}
				}
			}
			if len(extraSources) > 0 && strings.EqualFold(n.Data, "meta") && isCSPMeta(n) {
				setAttr(n, "content", cspWithSources(extraSources))
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if err := walk(c); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(doc); err != nil {
		return "", err
	}
	var buf strings.Builder
	if err := html.Render(&buf, doc); err != nil {
		return "", fmt.Errorf("HTML 序列化失败：%w", err)
	}
	return buf.String(), nil
}

func isCSPMeta(n *html.Node) bool {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, "http-equiv") &&
			strings.EqualFold(strings.TrimSpace(a.Val), "Content-Security-Policy") {
			return true
		}
	}
	return false
}

func setAttr(n *html.Node, name, value string) {
	for i := range n.Attr {
		if strings.EqualFold(n.Attr[i].Key, name) {
			n.Attr[i].Val = value
			return
		}
	}
	n.Attr = append(n.Attr, html.Attribute{Key: name, Val: value})
}

// cspWithSources — 读取时扩 img-src（分享页要把请求 origin 加进去）。
func cspWithSources(extra []string) string {
	seen := make(map[string]bool, 3+len(extra))
	srcs := make([]string, 0, 3+len(extra))
	for _, s := range append([]string{"data:", "blob:", "image:"}, extra...) {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		srcs = append(srcs, s)
	}
	return "default-src 'none'; img-src " + strings.Join(srcs, " ") + "; font-src data:; style-src 'unsafe-inline'"
}

// cleanNode — 深度优先删除危险节点、清危险属性。style 元素的文本也走一遍 CSS 清洗。
func cleanNode(n *html.Node) {
	for c := n.FirstChild; c != nil; {
		next := c.NextSibling
		if c.Type == html.ElementNode {
			tag := strings.ToLower(c.Data)
			if dropTags[tag] {
				n.RemoveChild(c)
				c = next
				continue
			}
			if tag == "style" {
				// 逐个文本子节点清洗（别只看 FirstChild：漏一个就等于没清）。
				for t := c.FirstChild; t != nil; t = t.NextSibling {
					if t.Type == html.TextNode || t.Type == html.CommentNode {
						t.Data = cleanCSS(t.Data)
					}
				}
			}
			cleanAttrs(c)
			cleanNode(c)
		}
		c = next
	}
}

func cleanAttrs(n *html.Node) {
	tag := strings.ToLower(n.Data)
	keep := n.Attr[:0]
	for _, a := range n.Attr {
		name := strings.ToLower(a.Key)
		switch {
		case strings.HasPrefix(name, "on"):
			continue
		case urlAttrs[name]:
			// img 的 src 额外放行 image:<id>（作品引用）；其余属性仍只认锚点与 data:。
			// 顺手规范化：去掉 id 两侧空白/统一小写 scheme，避免 Web 正则与客户端 scheme 解析不一致。
			v := strings.TrimSpace(a.Val)
			if tag == "img" && name == "src" && isImageRef(v) {
				a.Val = imageScheme + strings.TrimSpace(v[len(imageScheme):])
				break
			}
			if !safeURL(a.Val) {
				continue
			}
		case name == "style":
			a.Val = cleanCSS(a.Val)
		}
		keep = append(keep, a)
	}
	n.Attr = keep
}

// isImageRef — 是否是 `image:<id>`（id 非空）。
func isImageRef(v string) bool {
	s := strings.TrimSpace(v)
	if len(s) <= len(imageScheme) || !strings.EqualFold(s[:len(imageScheme)], imageScheme) {
		return false
	}
	return strings.TrimSpace(s[len(imageScheme):]) != ""
}

// safeURL — 只放行页内锚点与 data:image，其余（http/https/协议相对/javascript:…）一律丢弃。
func safeURL(v string) bool {
	s := strings.ToLower(strings.TrimSpace(v))
	if strings.HasPrefix(s, "#") {
		return true
	}
	return strings.HasPrefix(s, "data:image/")
}

// cleanCSS — 去掉 @import 与指向外部的 url()。
func cleanCSS(s string) string {
	s = regexp.MustCompile(`(?i)@import[^;]*;?`).ReplaceAllString(s, "")
	return cssURLRe.ReplaceAllStringFunc(s, func(m string) string {
		sub := cssURLRe.FindStringSubmatch(m)
		if len(sub) < 3 {
			return "none"
		}
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(sub[2])), "data:") {
			return m
		}
		return "none"
	})
}

func ensureHead(doc *html.Node) *html.Node {
	var htmlNode *html.Node
	for c := doc.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && strings.EqualFold(c.Data, "html") {
			htmlNode = c
			break
		}
	}
	if htmlNode == nil {
		htmlNode = &html.Node{Type: html.ElementNode, Data: "html"}
		doc.AppendChild(htmlNode)
	}
	for c := htmlNode.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && strings.EqualFold(c.Data, "head") {
			return c
		}
	}
	head := &html.Node{Type: html.ElementNode, Data: "head"}
	htmlNode.InsertBefore(head, htmlNode.FirstChild)
	return head
}

func textNode(s string) *html.Node {
	return &html.Node{Type: html.TextNode, Data: s}
}
