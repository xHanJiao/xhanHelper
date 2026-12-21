// Package htmlpatch — HTML 原文的细粒度编辑：按块（文本 / 图片）与 <style> 精确定位替换。
//
// 页面仍然是模型自由写的 HTML（见 docs/design/html-artifact/fine-grained-edit.md），
// 这里只负责「找到那一小块、换成新的」——不引入内容模型、不拆模板。
//
// 编号（nid）每次现场生成、不落库；每个块带 hash，调用方必须回传，
// 用来发现「页面已被另一处改过」，避免把新文字写到错位的段落上。
package htmlpatch

import (
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"xhan-helper/internal/util/htmlpolicy"
)

const (
	// MaxTextRunes — 单块文本上限，挡住「整页塞进一个段落」这类误用。
	MaxTextRunes = 8000
	// MaxAltRunes — 图片说明上限（与 title/summary 同一档，别把整段正文塞进 alt）。
	MaxAltRunes = 200
	// MaxInsertOps / MaxRemoveOps — 单次结构修改上限，挡住「把整页搬一遍」。
	MaxInsertOps = 10
	MaxRemoveOps = 20
	// MaxFragmentBytes — 单段插入 HTML 的上限（正常一个卡片/段落几百字节）。
	MaxFragmentBytes = 64 << 10
)

// semanticTextTags — 原有语义文字块。captionLike 的「语义块由模型自己删」判据只看这一组：
// div 现在也能当文字块，但 div.cap 仍然是图注，删图时要跟着走。
var semanticTextTags = map[string]bool{
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true,
	"p": true, "li": true, "td": true, "th": true, "figcaption": true,
	"blockquote": true, "dt": true, "dd": true, "caption": true,
	// 刻意不收 `pre`：里面的缩进是内容的一部分，归一化文本会压平，patch 回去就坏了
}

// 可编辑的文本块：只收叶子块级元素（内部允许内联格式）。
// div 另外特判：只有「文字非空、子节点只有文字/内联」时才算文本块（见 isTextBlock），
// 空布局 div（.dot/.tape）仍是容器。

// containerTags — 非文字块的容器（发 eN）。普通文字版已被 semanticTextTags 收走，
// 所以 div/li/td 这些只有「带块级子元素」时才落进容器。
var containerTags = map[string]bool{
	"div": true, "section": true, "article": true, "header": true, "footer": true,
	"main": true, "aside": true, "nav": true, "figure": true, "picture": true,
	"table": true, "thead": true, "tbody": true, "tfoot": true, "tr": true,
	"colgroup": true, "ul": true, "ol": true, "dl": true,
	// 下面这些正常是文字块；只有混了块级子元素（如 td 里放 p）才落进容器。
	"li": true, "td": true, "th": true, "blockquote": true, "figcaption": true,
	"caption": true, "p": true, "h1": true, "h2": true, "h3": true, "h4": true,
	"h5": true, "h6": true, "dt": true, "dd": true,
}

// childTagsByContext — 这些容器的直接子节点只能是特定标签。插入/替换时按
// 落点父节点解析片段，不能一律用 <div> 上下文（否则 tr/td 会被 HTML5 静默丢掉）。
var childTagsByContext = map[string]map[string]bool{
	"table":    {"caption": true, "colgroup": true, "thead": true, "tbody": true, "tfoot": true, "tr": true},
	"thead":    {"tr": true},
	"tbody":    {"tr": true},
	"tfoot":    {"tr": true},
	"tr":       {"td": true, "th": true},
	"ul":       {"li": true},
	"ol":       {"li": true},
	"dl":       {"dt": true, "dd": true, "div": true},
	"picture":  {"source": true, "img": true},
	"colgroup": {"col": true},
}

// phrasingOnlyTags — 内容模型只收内联内容的文字块（p/h1–h6）。
var phrasingOnlyTags = map[string]bool{
	"p": true, "h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true,
}

// 视为「块内格式」的内联标签：出现即标 rich，文本 patch 会被拒绝（避免静默压平）。
var inlineTags = map[string]bool{
	"span": true, "a": true, "b": true, "i": true, "em": true, "strong": true,
	"code": true, "small": true, "mark": true, "sup": true, "sub": true, "u": true,
	"s": true, "del": true, "ins": true, "kbd": true, "abbr": true,
	"q": true, "cite": true, "time": true, "data": true, "var": true, "dfn": true,
	"samp": true, "bdi": true, "bdo": true, "wbr": true, "ruby": true, "rt": true, "rp": true,
}

var (
	ErrNoSuchBlock   = errors.New("没有这个块")
	ErrDuplicateNID  = errors.New("同一次请求里重复的块")
	ErrHashMismatch  = errors.New("块 hash 不匹配")
	ErrRichBlock     = errors.New("块里含高亮/链接等内联格式")
	ErrNotTextBlock  = errors.New("这个块不能写纯文字")
	ErrNotImageBlock = errors.New("这个块不能换图")
	ErrBadImageRef   = errors.New("图片引用不合法")
	ErrTextTooLong   = errors.New("文字太长")
	ErrAltTooLong    = errors.New("图片说明太长")
	ErrMixedOp       = errors.New("同一项只能选 text / image / html / outer 之一")
	ErrEmptyOp       = errors.New("这一项既没有 text / image / html / outer，也没有 alt")
	ErrNoHead        = errors.New("页面缺少 <head>，没法新建 <style>")
	ErrStyleHash     = errors.New("样式 hash 不匹配")
	ErrBadFragment   = errors.New("插入内容不合法")
	ErrBadAnchor     = errors.New("锚点位置不能插块")
	ErrEditConflict  = errors.New("同一块不能同时修改和删除")
	ErrNoInner       = errors.New("这个块没有内层 HTML")
)

// liftAlways — 内容模型只收特定子元素的容器：锚点是它们的直接子块时，插块要落到
// 容器**之后**（容器兄弟层级）。否则「锚在列表项上」会把 <p> 塞进 <ul>，结构非法。
// 布局用的 div 不在此列：卡片里加段落就该留在卡片里。
//
// figure 不在里面：figure 允许 flow content，只有 figcaption 必须首/尾，所以
// 「锚在照片上、在照片下面加一句说明」应该留在 figure 内；只有锚点是图注本身时才抬
// （插在图注之后会变成「图注后面还有内容」，非法）。
var liftAlways = map[string]bool{"ul": true, "ol": true, "dl": true, "picture": true}

// Block — 一个可定位的块（给 get outline 用）。
type Block struct {
	NID       string `json:"nid"`
	Tag       string `json:"tag"`
	Class     string `json:"class,omitempty"` // 原样的 class 属性：模型插新块时照抄，间距才不会丢
	Text      string `json:"text"`            // 文本块：归一化后的全文
	Image     string `json:"image,omitempty"` // 图片块：image:<id> 或 data:（早期页面）
	Alt       string `json:"alt,omitempty"`
	Hash      string `json:"hash"`
	Rich      bool   `json:"rich,omitempty"`
	Legacy    bool   `json:"legacy,omitempty"` // 图片已内联成 data:，不能 patch
	CharCount int    `json:"chars,omitempty"`
}

// Node — get(tree) 的容器清单项。只给结构编辑用，不混进日常 outline。
type Node struct {
	NID       string `json:"nid"`
	Tag       string `json:"tag"`
	Class     string `json:"class,omitempty"`
	Depth     int    `json:"depth"`
	Text      string `json:"text,omitempty"`
	CharCount int    `json:"chars,omitempty"`
	Hash      string `json:"hash"`
}

// Detail — get(block) 的完整内容：块元信息 + 内层/外层 HTML。
type Detail struct {
	Block
	Inner       string
	Outer       string
	LegacyImage bool // 子树里有 data: 直写的老图；inner/outer 不能回传（会带 base64）
}

// Op — 一次替换。Text / Image / HTML / Outer 四选一；Alt 可单独改。
type Op struct {
	NID   string
	Hash  string
	Text  *string
	Image *string
	HTML  *string
	Outer *string
	Alt   *string
}

type scanned struct {
	Block
	node      *html.Node
	container bool
	depth     int
}

// Scan 按文档顺序返回所有可编辑块（文本块 + 图片）。
func Scan(source string) ([]Block, error) {
	_, blocks, _, err := parse(source)
	if err != nil {
		return nil, err
	}
	out := make([]Block, len(blocks))
	for i := range blocks {
		out[i] = blocks[i].Block
	}
	return out, nil
}

// ScanTree 按文档顺序返回容器（eN）。只在改结构时读；日常改文字用 Scan 的 tN。
func ScanTree(source string) ([]Node, error) {
	_, _, containers, err := parse(source)
	if err != nil {
		return nil, err
	}
	out := make([]Node, len(containers))
	for i := range containers {
		c := containers[i]
		out[i] = Node{
			NID:       c.NID,
			Tag:       c.Tag,
			Class:     c.Class,
			Depth:     c.depth,
			Text:      c.Text,
			CharCount: c.CharCount,
			Hash:      c.Hash,
		}
	}
	return out, nil
}

// Lookup 返回某一块的完整内容（含 inner / outer），view=block 用。
func Lookup(source, nid string) (*Detail, error) {
	_, blocks, containers, err := parse(source)
	if err != nil {
		return nil, err
	}
	var target *scanned
	for i := range blocks {
		if blocks[i].NID == nid {
			target = &blocks[i]
			break
		}
	}
	if target == nil {
		for i := range containers {
			if containers[i].NID == nid {
				target = &containers[i]
				break
			}
		}
	}
	if target == nil {
		return nil, fmt.Errorf("%w: %s", ErrNoSuchBlock, nid)
	}
	legacy := hasDataImage(target.node)
	var inner, outer string
	if !legacy {
		inner, err = renderInner(target.node)
		if err != nil {
			return nil, err
		}
		outer, err = renderNode(target.node)
		if err != nil {
			return nil, err
		}
	}
	return &Detail{Block: target.Block, Inner: inner, Outer: outer, LegacyImage: legacy}, nil
}

// hasDataImage — 子树里有没有 data: 直写的老图（这些图不能局部 patch，也不能把 base64 回传）。
func hasDataImage(n *html.Node) bool {
	if n.Type == html.ElementNode && n.Data == "img" && strings.HasPrefix(strings.TrimSpace(attr(n, "src")), "data:") {
		return true
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if hasDataImage(c) {
			return true
		}
	}
	return false
}

// Op、InsertOp、RemoveOp 组成一次编辑。三者都基于**同一份原始文档**的 nid：
// 同一块不能既改又删，插入锚点也不能是被删的块。
type InsertOp struct {
	After string // 插到哪个块之后
	Hash  string // 锚点的版本凭证
	HTML  string // 块级 HTML 片段（可含 image:<id>）
}

type RemoveOp struct {
	NID  string
	Hash string
}

type Edit struct {
	Ops     []Op
	Inserts []InsertOp
	Removes []RemoveOp
}

// ApplyEdit 应用一批编辑：替换内容 + 插入片段 + 删除块。
//
// 全部校验通过才动节点：任一 nid/hash 不符、片段不合法、同一块既改又删、
// 同一批里外层替换与内层修改冲突，都直接返回错误，不做部分写入。
func ApplyEdit(source string, edit Edit) (string, []string, error) {
	return ApplyEditWithPolicy(source, edit, htmlpolicy.PolicyV0)
}

// ApplyEditWithPolicy — 按页面策略版本应用编辑：v0 保持旧拒绝（禁 script/表单控件/on* 片段）；
// v1（Profile v1）允许内联 script 与表单控件（后续仍会经 htmlpolicy.Normalize 统一清洗）。
func ApplyEditWithPolicy(source string, edit Edit, pv htmlpolicy.PolicyVersion) (string, []string, error) {
	v1 := pv >= htmlpolicy.PolicyV1
	if len(edit.Ops) == 0 && len(edit.Inserts) == 0 && len(edit.Removes) == 0 {
		return "", nil, errors.New("没有任何修改")
	}
	doc, blocks, containers, err := parse(source)
	if err != nil {
		return "", nil, err
	}
	byNID := make(map[string]*scanned, len(blocks)+len(containers))
	for i := range blocks {
		byNID[blocks[i].NID] = &blocks[i]
	}
	for i := range containers {
		byNID[containers[i].NID] = &containers[i]
	}

	// ---- 校验（全部通过前不动节点） ----
	removed := make(map[string]bool, len(edit.Removes))
	for _, r := range edit.Removes {
		b, ok := byNID[r.NID]
		if !ok {
			return "", nil, fmt.Errorf("%w: %s", ErrNoSuchBlock, r.NID)
		}
		if removed[r.NID] {
			return "", nil, fmt.Errorf("%w: %s", ErrDuplicateNID, r.NID)
		}
		if r.Hash != b.Hash {
			return "", nil, fmt.Errorf("%w: %s", ErrHashMismatch, r.NID)
		}
		removed[r.NID] = true
	}

	seen := make(map[string]bool, len(edit.Ops))
	opPlans := make([]opPlan, 0, len(edit.Ops))
	for _, op := range edit.Ops {
		b, ok := byNID[op.NID]
		if !ok {
			return "", nil, fmt.Errorf("%w: %s", ErrNoSuchBlock, op.NID)
		}
		if seen[op.NID] {
			return "", nil, fmt.Errorf("%w: %s", ErrDuplicateNID, op.NID)
		}
		seen[op.NID] = true
		if removed[op.NID] {
			return "", nil, fmt.Errorf("%w: %s", ErrEditConflict, op.NID)
		}
		plan, err := prepareOp(b, op, v1)
		if err != nil {
			return "", nil, err
		}
		opPlans = append(opPlans, *plan)
	}

	anchors := make([]*scanned, 0, len(edit.Inserts))
	for _, ins := range edit.Inserts {
		a, ok := byNID[ins.After]
		if !ok {
			return "", nil, fmt.Errorf("%w: %s（插入锚点）", ErrNoSuchBlock, ins.After)
		}
		if removed[ins.After] {
			return "", nil, fmt.Errorf("%w: %s（插入锚点被删了）", ErrEditConflict, ins.After)
		}
		if ins.Hash != a.Hash {
			return "", nil, fmt.Errorf("%w: %s（插入锚点）", ErrHashMismatch, ins.After)
		}
		anchors = append(anchors, a)
	}
	if err := checkEditConflicts(edit, byNID); err != nil {
		return "", nil, err
	}

	type insertPlan struct {
		target *html.Node // 实际落点：锚点本身，或要抬出去的那层容器
		nodes  []*html.Node
	}
	plans := make([]insertPlan, 0, len(edit.Inserts))
	for i, ins := range edit.Inserts {
		target := anchors[i].node
		if p := target.Parent; p != nil {
			if liftAlways[p.Data] || (p.Data == "figure" && (anchors[i].Tag == "figcaption" || anchors[i].Tag == "caption")) {
				target = p
			}
		}
		if target.Parent == nil {
			return "", nil, fmt.Errorf("%w: %s", ErrBadAnchor, ins.After)
		}
		// 片段按「将要落进去的父容器」解析：锚在 tr 上可插 tr，锚在 td 上可插 td。
		nodes, err := parseInsertFragment(ins.HTML, target.Parent, v1)
		if err != nil {
			return "", nil, fmt.Errorf("%s: %w", ins.After, err)
		}
		plans = append(plans, insertPlan{target: target, nodes: nodes})
	}

	// ---- 应用 ----
	// changed 只记「内容被替换的块」（ops）：insert/remove 有自己的计数，调包方不该
	// 从 updated 里猜「删了哪些」——删掉的块连 nid 都不存在了。
	changed := make([]string, 0, len(edit.Ops))
	for i := range opPlans {
		applyOp(&opPlans[i])
		changed = append(changed, opPlans[i].op.NID)
	}
	// 同锚点多次插入：按数组顺序接在上一条后面（不能都插在锚点后，否则后写在前）
	tails := make(map[*html.Node]*html.Node, len(plans))
	for _, plan := range plans {
		insertAfter := plan.target
		if t, ok := tails[plan.target]; ok {
			insertAfter = t
		}
		parent := insertAfter.Parent
		if parent == nil {
			return "", nil, fmt.Errorf("%w", ErrBadAnchor)
		}
		next := insertAfter.NextSibling
		for _, n := range plan.nodes {
			parent.InsertBefore(n, next)
		}
		tails[plan.target] = plan.nodes[len(plan.nodes)-1]
	}
	for _, r := range edit.Removes {
		removeBlock(byNID[r.NID])
	}

	out, err := render(doc)
	if err != nil {
		return "", nil, err
	}
	return out, changed, nil
}

type opPlan struct {
	op       Op
	node     *html.Node
	text     *string
	image    *string
	alt      *string
	inner    []*html.Node
	hasInner bool
	outer    *html.Node
}

// prepareOp — 单条替换的全部前置校验 + 片段解析（不碰文档）。
func prepareOp(b *scanned, op Op, v1 bool) (*opPlan, error) {
	kinds := 0
	for _, set := range []bool{op.Text != nil, op.Image != nil, op.HTML != nil, op.Outer != nil} {
		if set {
			kinds++
		}
	}
	if kinds == 0 && op.Alt == nil {
		return nil, fmt.Errorf("%w: %s", ErrEmptyOp, op.NID)
	}
	if kinds > 1 {
		return nil, fmt.Errorf("%w: %s", ErrMixedOp, op.NID)
	}
	if op.Hash != b.Hash {
		return nil, fmt.Errorf("%w: %s", ErrHashMismatch, op.NID)
	}
	p := &opPlan{op: op, node: b.node}
	switch {
	case op.Text != nil:
		if b.Tag == "img" {
			return nil, fmt.Errorf("%w: %s 是图片块", ErrNotTextBlock, op.NID)
		}
		if b.container {
			return nil, fmt.Errorf("%w: %s 是容器，改内层用 html、换整个元素用 outer", ErrNotTextBlock, op.NID)
		}
		if b.Rich {
			return nil, fmt.Errorf("%w: %s", ErrRichBlock, op.NID)
		}
		if utf8.RuneCountInString(*op.Text) > MaxTextRunes {
			return nil, fmt.Errorf("%w: %s 超过 %d 字", ErrTextTooLong, op.NID, MaxTextRunes)
		}
		p.text = op.Text
	case op.Image != nil:
		if b.Tag != "img" {
			if b.container {
				return nil, fmt.Errorf("%w: %s 是容器，不能换图；改内层用 html、换整个元素用 outer", ErrNotImageBlock, op.NID)
			}
			return nil, fmt.Errorf("%w: %s 是文字块", ErrNotImageBlock, op.NID)
		}
		if !strings.HasPrefix(*op.Image, "image:") || len(*op.Image) <= len("image:") {
			return nil, fmt.Errorf("%w: %s 必须是 image:<id> 引用", ErrBadImageRef, op.NID)
		}
		if b.Legacy {
			return nil, fmt.Errorf("%w: %s 这张图是 base64 直写，不支持 image 换图；用 outer 换整个 <img> 或整页重写", ErrBadImageRef, op.NID)
		}
		p.image = op.Image
	case op.HTML != nil:
		if b.Tag == "img" {
			return nil, fmt.Errorf("%w: %s 是图片块，换图用 image，换整个 <img> 用 outer", ErrNoInner, op.NID)
		}
		nodes, err := parseInnerFragment(*op.HTML, b.node, v1)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", op.NID, err)
		}
		p.inner = nodes
		p.hasInner = true
	case op.Outer != nil:
		if b.node.Parent == nil {
			return nil, fmt.Errorf("%w: %s", ErrBadAnchor, op.NID)
		}
		node, err := parseOuterFragment(*op.Outer, b.node.Parent, v1)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", op.NID, err)
		}
		p.outer = node
	}
	if op.Alt != nil {
		if b.Tag != "img" {
			return nil, fmt.Errorf("%w: %s", ErrNotImageBlock, op.NID)
		}
		if op.Outer != nil {
			return nil, fmt.Errorf("%w: %s", ErrMixedOp, op.NID)
		}
		if utf8.RuneCountInString(*op.Alt) > MaxAltRunes {
			return nil, fmt.Errorf("%w: %s 超过 %d 字", ErrAltTooLong, op.NID, MaxAltRunes)
		}
		p.alt = op.Alt
	}
	return p, nil
}

func applyOp(p *opPlan) {
	switch {
	case p.text != nil:
		setText(p.node, *p.text)
	case p.image != nil:
		setAttr(p.node, "src", *p.image)
	case p.hasInner:
		clearChildren(p.node)
		for _, n := range p.inner {
			p.node.AppendChild(n)
		}
	case p.outer != nil:
		replaceNode(p.node, p.outer)
	}
	if p.alt != nil {
		setAttr(p.node, "alt", *p.alt)
	}
}

// checkEditConflicts — 同一批里「外层被换/删」与「里面的节点也要改」互相冲突：
// 内层 op 会落在已经脱离文档的节点上，静默不生效或改错位置。分成两次 patch。
func checkEditConflicts(edit Edit, byNID map[string]*scanned) error {
	type editRef struct {
		nid  string
		node *html.Node
		self bool // 节点本身被替换/删除
		kids bool // 节点的内层被替换（子树失效）
	}
	refs := make([]editRef, 0, len(edit.Ops)+len(edit.Inserts)+len(edit.Removes))
	for _, op := range edit.Ops {
		refs = append(refs, editRef{nid: op.NID, node: byNID[op.NID].node, self: op.Outer != nil, kids: op.HTML != nil})
	}
	for _, ins := range edit.Inserts {
		refs = append(refs, editRef{nid: ins.After, node: byNID[ins.After].node})
	}
	for _, rm := range edit.Removes {
		refs = append(refs, editRef{nid: rm.NID, node: byNID[rm.NID].node, self: true})
	}
	for i := range refs {
		d := refs[i]
		if !d.self && !d.kids {
			continue
		}
		for j := range refs {
			if i == j {
				continue
			}
			o := refs[j]
			if o.node == d.node {
				if d.self {
					return fmt.Errorf("%w: %s 和 %s 落在同一块；拆成两次 patch", ErrEditConflict, d.nid, o.nid)
				}
				continue // 内层替换不影响「插在这个元素之后」
			}
			if isDescendant(o.node, d.node) {
				return fmt.Errorf("%w: %s 在 %s 的子树里，外层替换/删除会让它失效；把外层和里面的修改分成两次 patch", ErrEditConflict, o.nid, d.nid)
			}
		}
	}
	return nil
}

func isDescendant(n, ancestor *html.Node) bool {
	for p := n.Parent; p != nil; p = p.Parent {
		if p == ancestor {
			return true
		}
	}
	return false
}

// fragmentShape — 片段源码里顶层出现的标签（解析前的样子）。
// HTML5 解析会给表格片段补 tbody/colgroup 等包装，只看解析结果会放过
// 「td 锚点插 <tr>」这类类型错的片段，所以上下文校验必须先看源码顶层标签。
type fragmentShape struct {
	topTags []string
	hasText bool
}

var voidTags = map[string]bool{
	"area": true, "base": true, "br": true, "col": true, "embed": true,
	"hr": true, "img": true, "input": true, "link": true, "meta": true,
	"param": true, "source": true, "track": true, "wbr": true,
}

func scanFragmentShape(frag string) fragmentShape {
	z := html.NewTokenizer(strings.NewReader(frag))
	depth := 0
	var shape fragmentShape
	for {
		switch tt := z.Next(); tt {
		case html.ErrorToken:
			return shape
		case html.TextToken:
			if depth == 0 && strings.TrimSpace(string(z.Text())) != "" {
				shape.hasText = true
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			name, _ := z.TagName()
			tag := strings.ToLower(string(name))
			if depth == 0 {
				shape.topTags = append(shape.topTags, tag)
			}
			if tt == html.StartTagToken && !voidTags[tag] {
				depth++
			}
		case html.EndTagToken:
			if depth > 0 {
				depth--
			}
		}
	}
}

// checkFragmentTopTags — 片段顶层标签必须符合上下文（insert / outer 用）。
func checkFragmentTopTags(shape fragmentShape, allowed map[string]bool, restricted bool, contextTag string, v1 bool) error {
	if shape.hasText {
		return fmt.Errorf("%w: 片段顶层只能有标签，不能是散文本", ErrBadFragment)
	}
	for _, tag := range shape.topTags {
		if restricted {
			if !allowed[tag] {
				return fmt.Errorf("%w: 在 <%s> 里只能放 %s，不能是 <%s>", ErrBadFragment, contextTag, tagList(allowed), tag)
			}
			continue
		}
		if !(insertTags[tag] || (v1 && insertTagsV1[tag])) {
			return fmt.Errorf("%w: 不允许插入 <%s>", ErrBadFragment, tag)
		}
	}
	return nil
}

// rejectNonPhrasing — p/h1–h6 的子树里也不能塞块级标签（解析器会把块挤出去）。
func rejectNonPhrasing(n *html.Node, v1 bool) error {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type != html.ElementNode {
			continue
		}
		if !inlineTags[c.Data] && c.Data != "br" && c.Data != "img" && !(v1 && inlineTagsV1[c.Data]) {
			return fmt.Errorf("%w: 内联内容里不能有 <%s>", ErrBadFragment, c.Data)
		}
		if err := rejectNonPhrasing(c, v1); err != nil {
			return err
		}
	}
	return nil
}

// parseInnerFragment — 替换元素内层 HTML。允许文字/内联内容（富文本行、KPI），
// 按目标元素的内容模型校验顶层标签（tr 里只能放 td/th，p 里不能放 div）。
func parseInnerFragment(frag string, target *html.Node, v1 bool) ([]*html.Node, error) {
	if len(frag) > MaxFragmentBytes {
		return nil, fmt.Errorf("%w: 超过 %d 字节", ErrBadFragment, MaxFragmentBytes)
	}
	if strings.TrimSpace(frag) == "" {
		return nil, nil
	}
	allowed, restricted := childTagsByContext[target.Data]
	phrasing := !restricted && phrasingOnlyTags[target.Data]
	if !restricted {
		if err := rejectTableParts(frag); err != nil {
			return nil, err
		}
	}
	if restricted {
		shape := scanFragmentShape(frag)
		if shape.hasText {
			return nil, fmt.Errorf("%w: 在 <%s> 里只能放 %s，不能是散文本", ErrBadFragment, target.Data, tagList(allowed))
		}
		for _, tag := range shape.topTags {
			if !allowed[tag] {
				return nil, fmt.Errorf("%w: 在 <%s> 里只能放 %s，不能是 <%s>", ErrBadFragment, target.Data, tagList(allowed), tag)
			}
		}
	}
	nodes, err := html.ParseFragment(strings.NewReader(frag), target)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBadFragment, err)
	}
	out := make([]*html.Node, 0, len(nodes))
	for _, n := range nodes {
		switch n.Type {
		case html.TextNode:
			if strings.TrimSpace(n.Data) == "" {
				continue
			}
			if restricted {
				return nil, fmt.Errorf("%w: 在 <%s> 里只能放 %s，不能是散文本", ErrBadFragment, target.Data, tagList(allowed))
			}
			out = append(out, n)
		case html.CommentNode:
			// 注释没有编辑意义，丢掉
		case html.ElementNode:
			if restricted && !allowed[n.Data] {
				return nil, fmt.Errorf("%w: 在 <%s> 里只能放 %s，不能是 <%s>", ErrBadFragment, target.Data, tagList(allowed), n.Data)
			}
			if phrasing {
				if !inlineTags[n.Data] && n.Data != "br" && n.Data != "img" && !(v1 && inlineTagsV1[n.Data]) {
					return nil, fmt.Errorf("%w: <%s> 里只能放文字/内联标签，不能是 <%s>；整块换用 outer", ErrBadFragment, target.Data, n.Data)
				}
				if err := rejectNonPhrasing(n, v1); err != nil {
					return nil, err
				}
			}
			if err := rejectBadFragmentTags(n, v1); err != nil {
				return nil, err
			}
			out = append(out, n)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: 片段为空", ErrBadFragment)
	}
	return out, nil
}

// parseInsertFragment — 插入片段按落点父容器解析：tbody 里是 tr，tr 里是 td/th，
// ul 里是 li；其它位置仍是块级标签。
func parseInsertFragment(frag string, context *html.Node, v1 bool) ([]*html.Node, error) {
	if strings.TrimSpace(frag) == "" {
		return nil, fmt.Errorf("%w: 片段为空", ErrBadFragment)
	}
	if len(frag) > MaxFragmentBytes {
		return nil, fmt.Errorf("%w: 超过 %d 字节", ErrBadFragment, MaxFragmentBytes)
	}
	allowed, restricted := childTagsByContext[context.Data]
	if !restricted {
		if err := rejectTableParts(frag); err != nil {
			return nil, err
		}
	}
	if err := checkFragmentTopTags(scanFragmentShape(frag), allowed, restricted, context.Data, v1); err != nil {
		return nil, err
	}
	nodes, err := html.ParseFragment(strings.NewReader(frag), context)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBadFragment, err)
	}
	out := make([]*html.Node, 0, len(nodes))
	for _, n := range nodes {
		switch n.Type {
		case html.TextNode:
			if strings.TrimSpace(n.Data) == "" {
				continue
			}
			return nil, fmt.Errorf("%w: 片段顶层只能是块级元素，不能是散文本", ErrBadFragment)
		case html.CommentNode:
			// 注释不插
		case html.ElementNode:
			if restricted {
				if !allowed[n.Data] {
					return nil, fmt.Errorf("%w: 在 <%s> 里只能插 %s，不能是 <%s>", ErrBadFragment, context.Data, tagList(allowed), n.Data)
				}
			} else if !(insertTags[n.Data] || (v1 && insertTagsV1[n.Data])) {
				return nil, fmt.Errorf("%w: 不允许插入 <%s>", ErrBadFragment, n.Data)
			}
			if err := rejectBadFragmentTags(n, v1); err != nil {
				return nil, err
			}
			out = append(out, n)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: 片段为空", ErrBadFragment)
	}
	return out, nil
}

// parseOuterFragment — 换掉整个元素：片段必须正好一个元素，且符合父容器的子节点规则。
func parseOuterFragment(frag string, parent *html.Node, v1 bool) (*html.Node, error) {
	if strings.TrimSpace(frag) == "" {
		return nil, fmt.Errorf("%w: 片段为空", ErrBadFragment)
	}
	if len(frag) > MaxFragmentBytes {
		return nil, fmt.Errorf("%w: 超过 %d 字节", ErrBadFragment, MaxFragmentBytes)
	}
	allowed, restricted := childTagsByContext[parent.Data]
	if !restricted {
		if err := rejectTableParts(frag); err != nil {
			return nil, err
		}
	}
	shape := scanFragmentShape(frag)
	if len(shape.topTags) != 1 {
		return nil, fmt.Errorf("%w: outer 必须正好一个元素", ErrBadFragment)
	}
	if err := checkFragmentTopTags(shape, allowed, restricted, parent.Data, v1); err != nil {
		return nil, err
	}
	nodes, err := html.ParseFragment(strings.NewReader(frag), parent)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBadFragment, err)
	}
	var out *html.Node
	for _, n := range nodes {
		switch n.Type {
		case html.TextNode:
			if strings.TrimSpace(n.Data) != "" {
				return nil, fmt.Errorf("%w: outer 必须正好一个元素，不能带散文本", ErrBadFragment)
			}
		case html.CommentNode:
			// 注释不算替换内容
		case html.ElementNode:
			if out != nil {
				return nil, fmt.Errorf("%w: outer 必须正好一个元素，收到多个", ErrBadFragment)
			}
			if restricted {
				if !allowed[n.Data] {
					return nil, fmt.Errorf("%w: 在 <%s> 里只能放 %s，不能是 <%s>", ErrBadFragment, parent.Data, tagList(allowed), n.Data)
				}
			} else if !(insertTags[n.Data] || (v1 && insertTagsV1[n.Data])) {
				return nil, fmt.Errorf("%w: 不允许用 <%s> 替换", ErrBadFragment, n.Data)
			}
			if err := rejectBadFragmentTags(n, v1); err != nil {
				return nil, err
			}
			out = n
		}
	}
	if out == nil {
		return nil, fmt.Errorf("%w: outer 必须正好一个元素", ErrBadFragment)
	}
	return out, nil
}

// insertTags — 通用流式上下文里片段顶层允许的标签（sanitize 还会再洗一遍）。
// 表格族不在这里：tr/td 只在对应的表格上下文里放行（见 childTagsByContext）。
var insertTags = map[string]bool{
	"div": true, "section": true, "article": true, "header": true, "footer": true,
	"main": true, "aside": true, "nav": true, "figure": true, "picture": true, "img": true,
	"p": true, "h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true,
	"ul": true, "ol": true, "dl": true,
	"table": true, "blockquote": true, "hr": true, "pre": true,
	"figcaption": true, "span": true, "a": true,
}

// dangerousTags — 嵌套在合法块里也会被入库清洗删掉的标签（与 htmlsanitize.dropTags
// 保持一致）。片段里出现就直接拒：否则「插入成功」实际是内容被清洗没了，模型会以为
// 插进去了。顶层同名标签本来就不在 insertTags 里。
var dangerousTags = map[string]bool{
	"script": true, "iframe": true, "object": true, "embed": true, "applet": true,
	"frame": true, "frameset": true, "link": true, "meta": true, "base": true,
	"form": true, "input": true, "button": true, "select": true, "textarea": true,
}

// dangerousTagsV1 — Profile v1 允许的内联 script 与表单控件；iframe/object/link/meta/base 等仍拒。
var dangerousTagsV1 = map[string]bool{
	"iframe": true, "object": true, "embed": true, "applet": true,
	"frame": true, "frameset": true, "link": true, "meta": true, "base": true, "form": true,
}

// insertTagsV1 — v1 额外允许作为片段顶层插入的标签（内联脚本与表单控件）。
var insertTagsV1 = map[string]bool{
	"script": true, "input": true, "button": true, "select": true, "textarea": true,
	"label": true, "audio": true, "video": true, "canvas": true, "details": true,
	"summary": true, "meter": true, "progress": true, "output": true, "dialog": true,
}

// inlineTagsV1 — v1 在 p/h1–h6 里额外允许的内联级标签（均为 HTML5 phrasing content）。
var inlineTagsV1 = map[string]bool{
	"script": true, "input": true, "button": true, "select": true, "textarea": true,
	"label": true, "audio": true, "video": true, "canvas": true, "output": true,
	"meter": true, "progress": true,
}

// fragmentDeniedTags — 清洗不会删、但不该出现在局部片段里的文档级标签。
var fragmentDeniedTags = map[string]bool{
	"style": true, "title": true, "head": true, "body": true, "html": true,
}

// rejectBadFragmentTags — 片段子树里出现危险/文档级标签就报错（顶层由各上下文拦）。
func rejectBadFragmentTags(n *html.Node, v1 bool) error {
	if n.Type == html.ElementNode {
		denied := dangerousTags[n.Data]
		if v1 {
			denied = dangerousTagsV1[n.Data]
		}
		if denied {
			return fmt.Errorf("%w: 片段里不能有 <%s>（会被安全清洗删掉）", ErrBadFragment, n.Data)
		}
		if fragmentDeniedTags[n.Data] {
			return fmt.Errorf("%w: 片段里不能有 <%s>", ErrBadFragment, n.Data)
		}
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if err := rejectBadFragmentTags(c, v1); err != nil {
			return err
		}
	}
	return nil
}

// tablePartTags — 只能活在 <table> 里的标签。在通用上下文里它们会被 HTML5
// 静默丢弃或 foster-parent，提前报清楚。
var tablePartTags = map[string]bool{
	"tr": true, "td": true, "th": true, "thead": true, "tbody": true,
	"tfoot": true, "col": true, "colgroup": true, "caption": true,
}

func rejectTableParts(frag string) error {
	z := html.NewTokenizer(strings.NewReader(frag))
	inTable := 0
	for {
		switch tt := z.Next(); tt {
		case html.ErrorToken:
			return nil
		case html.StartTagToken, html.SelfClosingTagToken:
			name, _ := z.TagName()
			tag := string(name)
			switch {
			case tag == "table":
				if tt == html.StartTagToken {
					inTable++
				}
			case tablePartTags[tag] && inTable == 0:
				return fmt.Errorf("%w: 表格行列只能插在表格结构里（<%s>）；整张 <table> 一起插，或把锚点放到表格里的元素上", ErrBadFragment, tag)
			}
		case html.EndTagToken:
			if name, _ := z.TagName(); string(name) == "table" && inTable > 0 {
				inTable--
			}
		}
	}
}

func tagList(m map[string]bool) string {
	tags := make([]string, 0, len(m))
	for tag := range m {
		tags = append(tags, "<"+tag+">")
	}
	sort.Strings(tags)
	return strings.Join(tags, " / ")
}

// removeBlock — 删掉这一块，并把因此变空的祖先容器一并收掉：
// 删照片不该留空相框 + 孤立图注，删光单元格也不该留 <table> 骨架。
func removeBlock(b *scanned) {
	parent := b.node.Parent
	dropAdjacentSpace(b.node)
	removeNode(b.node)
	if parent != nil {
		pruneEmptyAncestors(parent)
	}
}

// pruneEmptyAncestors — 从 n 起向上删掉「已经没内容」的容器（含 n 本身），停在 <body>。
func pruneEmptyAncestors(n *html.Node) {
	if n == nil || n.Type != html.ElementNode || n.Data == "body" || n.Data == "html" {
		return
	}
	if !residue(n) {
		return
	}
	top := n
	for p := n.Parent; p != nil && p.Type == html.ElementNode && p.Data != "body" && p.Data != "html" && residue(p); p = p.Parent {
		top = p
	}
	if top.Parent != nil {
		dropAdjacentSpace(top)
		top.Parent.RemoveChild(top)
	}
}

// dropAdjacentSpace — 删节点前清掉多余的空行：前后都是纯空白文本节点（或者后面没有兄弟）时，
// 丢掉前一个。源码里不留 `\n\n`，`get(full)` 读回来还是原来的缩进。
func dropAdjacentSpace(n *html.Node) {
	prev, next := n.PrevSibling, n.NextSibling
	if prev == nil || prev.Type != html.TextNode || strings.TrimSpace(prev.Data) != "" {
		return
	}
	if next == nil || (next.Type == html.TextNode && strings.TrimSpace(next.Data) == "") {
		n.Parent.RemoveChild(prev)
	}
}

// mediaTags — 有它就算「还有内容」，空容器不能删（删了画面会少东西）。
var mediaTags = map[string]bool{
	"img": true, "picture": true, "svg": true, "video": true, "audio": true,
	"canvas": true, "iframe": true, "embed": true, "object": true, "hr": true,
}

// content 是子树里「算不算内容」的两个信号。
type content struct {
	media bool // 有画面（图片/视频/装饰线）
	text  bool // 有文字（图注/说明除外）
}

func contentOf(n *html.Node) content {
	var c content
	var walk func(*html.Node, bool)
	walk = func(x *html.Node, inCaption bool) {
		for ch := x.FirstChild; ch != nil; ch = ch.NextSibling {
			switch ch.Type {
			case html.TextNode:
				if !inCaption && strings.TrimSpace(ch.Data) != "" {
					c.text = true
				}
			case html.ElementNode:
				if mediaTags[ch.Data] {
					c.media = true
					continue
				}
				// 图注里的文字跟着图走，但里面的图/视频照常算内容——
				// 不能因为「图注不算内容」把用户还要的元素一起收走。
				walk(ch, inCaption || captionLike(ch))
			}
		}
	}
	walk(n, false)
	return c
}

// captionLike — 图注/说明：`figcaption`/`caption` 标签，或 class 里带 `cap` 词根
// （`.cap`、`.caption`、`.cap-note`）。只按语义标记认，不看文字长短：这样
// 「删图时连悬空图注一起收」和「别把模型写在 div 里的正文一起收」可以同时成立。
// 只影响「文字算不算内容」，子树仍会被遍历（里面的图片/视频仍是内容）。
func captionLike(n *html.Node) bool {
	switch n.Data {
	case "figcaption", "caption":
		return true
	}
	if semanticTextTags[n.Data] {
		return false // 可寻址的语义块（p/h3/li…）由模型自己删，别替它决定
	}
	for _, tok := range strings.Fields(strings.ToLower(attr(n, "class"))) {
		if tok == "cap" || tok == "caption" || strings.HasPrefix(tok, "cap-") || strings.HasPrefix(tok, "caption-") {
			return true
		}
	}
	return false
}

// residue — 这个容器已经只剩「删完的残渣」：没画面、也没（图注以外的）文字。
func residue(n *html.Node) bool {
	c := contentOf(n)
	return !c.media && !c.text
}

func removeNode(n *html.Node) {
	if n.Parent != nil {
		n.Parent.RemoveChild(n)
	}
}

// Style 返回页面第一段 <style> 的 CSS 与它的 hash。
// 多段 <style> 只认文档序第一段（模型正常只写一段；见设计文档 §五）。
func Style(source string) (css string, hash string, err error) {
	doc, err := html.Parse(strings.NewReader(source))
	if err != nil {
		return "", "", fmt.Errorf("parse html: %w", err)
	}
	n := findStyleNode(doc)
	if n == nil {
		return "", "", nil // 没有 <style> 不是错误：patch(style=…) 会新建一段
	}
	css = rawText(n)
	return css, hashOf(css), nil
}

// ReplaceStyle 用新 CSS 替换页面第一段 <style>（必须已存在）。
// expectHash 非空时校验，防止「拿到的是旧样式」。
func ReplaceStyle(source, css, expectHash string) (string, error) {
	doc, err := html.Parse(strings.NewReader(source))
	if err != nil {
		return "", fmt.Errorf("parse html: %w", err)
	}
	n := findStyleNode(doc)
	if n == nil {
		// 页面原本没有 <style>：允许第一次写入（否则「无样式页改样式」只能整页重写）。
		// 带了 hash 说明调用方以为有旧样式，判为过期。
		if expectHash != "" {
			return "", ErrStyleHash
		}
		head := findHead(doc)
		if head == nil {
			return "", ErrNoHead
		}
		style := &html.Node{Type: html.ElementNode, Data: "style", DataAtom: atom.Style}
		style.AppendChild(&html.Node{Type: html.TextNode, Data: css})
		head.AppendChild(style)
		return render(doc)
	}
	if expectHash != "" && expectHash != hashOf(rawText(n)) {
		return "", ErrStyleHash
	}
	setRawText(n, css)
	return render(doc)
}

// ---------- 解析与遍历 ----------

func parse(source string) (*html.Node, []scanned, []scanned, error) {
	doc, err := html.Parse(strings.NewReader(source))
	if err != nil {
		return nil, nil, nil, fmt.Errorf("parse html: %w", err)
	}
	var blocks, containers []scanned
	var tCount, imgCount, eCount int
	var renderErr error
	var walk func(parent *html.Node, depth int)
	walk = func(parent *html.Node, depth int) {
		for c := parent.FirstChild; c != nil; c = c.NextSibling {
			if renderErr != nil {
				return
			}
			if c.Type != html.ElementNode {
				continue
			}
			switch c.Data {
			case "head", "script", "style", "title":
				continue
			case "img":
				imgCount++
				src := attr(c, "src")
				alt := attr(c, "alt")
				blocks = append(blocks, scanned{
					Block: Block{
						NID:    fmt.Sprintf("img%d", imgCount),
						Tag:    "img",
						Class:  attr(c, "class"),
						Image:  src,
						Alt:    alt,
						Hash:   hashOf("img", src, alt),
						Legacy: strings.HasPrefix(src, "data:"),
					},
					node: c,
				})
				continue
			}
			if isTextBlock(c) {
				tCount++
				// 文本块 hash 也要覆盖格式/属性：rich 块现在走 ops.html，
				// 只算 tag+text 时 span.dot→dot s2、<b>→<i> 都查不出来。
				outer, err := renderNode(c)
				if err != nil {
					renderErr = err
					return
				}
				text := textOf(c)
				blocks = append(blocks, scanned{
					Block: Block{
						NID:       fmt.Sprintf("t%d", tCount),
						Tag:       c.Data,
						Class:     attr(c, "class"),
						Text:      text,
						Hash:      hashOf(outer),
						Rich:      richOf(c),
						CharCount: utf8.RuneCountInString(text),
					},
					node: c,
				})
				continue
			}
			if containerTags[c.Data] {
				eCount++
				// 容器 hash 必须覆盖子树：只算 tag/class/文本时，两个只有图片不同的
				// .cell 会得到同一个 hash，outer/html 就会覆盖错元素。
				outer, err := renderNode(c)
				if err != nil {
					renderErr = err
					return
				}
				text := textOf(c)
				containers = append(containers, scanned{
					Block: Block{
						NID:       fmt.Sprintf("e%d", eCount),
						Tag:       c.Data,
						Class:     attr(c, "class"),
						Text:      text,
						Hash:      hashOf(outer),
						CharCount: utf8.RuneCountInString(text),
					},
					node:      c,
					container: true,
					depth:     depth,
				})
			}
			walk(c, depth+1)
		}
	}
	if body := findBody(doc); body != nil {
		walk(body, 1)
	} else {
		walk(doc, 1)
	}
	if renderErr != nil {
		return nil, nil, nil, renderErr
	}
	return doc, blocks, containers, nil
}

func findBody(doc *html.Node) *html.Node {
	var found *html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		for c := n.FirstChild; c != nil && found == nil; c = c.NextSibling {
			if c.Type == html.ElementNode && c.Data == "body" {
				found = c
				return
			}
			walk(c)
		}
	}
	walk(doc)
	return found
}

// findHead — 文档里的 <head>（html.Parse 总会补一个；拿不到才让 patch(style) 失败）。
func findHead(doc *html.Node) *html.Node {
	var found *html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		for c := n.FirstChild; c != nil && found == nil; c = c.NextSibling {
			if c.Type == html.ElementNode && c.Data == "head" {
				found = c
				return
			}
			walk(c)
		}
	}
	walk(doc)
	return found
}

func findStyleNode(doc *html.Node) *html.Node {
	var found *html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		for c := n.FirstChild; c != nil && found == nil; c = c.NextSibling {
			if c.Type == html.ElementNode && c.Data == "style" {
				found = c
				return
			}
			walk(c)
		}
	}
	walk(doc)
	return found
}

// isTextBlock — 叶子块级元素：子节点只有文本 / br / 内联格式。
// div 只有文字非空时才收：空布局 div（.dot/.tape）要留给容器树。
func isTextBlock(n *html.Node) bool {
	if n.Data != "div" && !semanticTextTags[n.Data] {
		return false
	}
	if n.Data == "div" && textOf(n) == "" {
		return false
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		switch c.Type {
		case html.TextNode, html.CommentNode:
			continue
		case html.ElementNode:
			if !inlineTags[c.Data] && c.Data != "br" {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func richOf(n *html.Node) bool {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && c.Data != "br" {
			return true
		}
	}
	return false
}

// textOf — 归一化文本：源码缩进/换行折叠成一个空格，<br> 保留成换行。
func textOf(n *html.Node) string {
	var sb strings.Builder
	var walk func(*html.Node)
	walk = func(x *html.Node) {
		for c := x.FirstChild; c != nil; c = c.NextSibling {
			switch c.Type {
			case html.TextNode:
				sb.WriteString(collapseSoft(c.Data))
			case html.ElementNode:
				if c.Data == "br" {
					sb.WriteString("\n")
				} else {
					walk(c)
				}
			}
		}
	}
	walk(n)
	return normalizeLines(sb.String())
}

func rawText(n *html.Node) string {
	var sb strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.TextNode {
			sb.WriteString(c.Data)
		}
	}
	return sb.String()
}

// collapseSoft — 连续空白压成一个空格，但**保留首尾各一个**：
// 文本节点之间的空格是词分隔符（`Hello <em>world</em>` 不能粘成 `Helloworld`）。
// 不能用 strings.Fields：它会丢掉首尾空白，正好把分隔符吃掉。
func collapseSoft(s string) string {
	var sb strings.Builder
	inSpace := false
	for _, r := range s {
		if unicode.IsSpace(r) {
			if !inSpace {
				sb.WriteByte(' ')
				inSpace = true
			}
			continue
		}
		sb.WriteRune(r)
		inSpace = false
	}
	return sb.String()
}

// collapse — collapseSoft + trim（行级归一化用）。
func collapse(s string) string {
	return strings.TrimSpace(collapseSoft(s))
}

func normalizeLines(s string) string {
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		out = append(out, strings.TrimSpace(collapse(line)))
	}
	// 行间保留一个换行；连续空行压成一个（与视觉一致）
	joined := strings.Join(out, "\n")
	for strings.Contains(joined, "\n\n") {
		joined = strings.ReplaceAll(joined, "\n\n", "\n")
	}
	return strings.TrimSpace(joined)
}

// ---------- 写回 ----------

func setText(n *html.Node, text string) {
	clearChildren(n)
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if i > 0 {
			n.AppendChild(&html.Node{Type: html.ElementNode, Data: "br"})
		}
		if line != "" {
			n.AppendChild(&html.Node{Type: html.TextNode, Data: line})
		}
	}
}

func clearChildren(n *html.Node) {
	for c := n.FirstChild; c != nil; {
		next := c.NextSibling
		n.RemoveChild(c)
		c = next
	}
}

// replaceNode — 用新节点换掉旧节点（outer）。
func replaceNode(old, newNode *html.Node) {
	parent := old.Parent
	if parent == nil {
		return
	}
	parent.InsertBefore(newNode, old)
	parent.RemoveChild(old)
}

func setRawText(n *html.Node, text string) {
	for c := n.FirstChild; c != nil; {
		next := c.NextSibling
		n.RemoveChild(c)
		c = next
	}
	if text != "" {
		n.AppendChild(&html.Node{Type: html.TextNode, Data: text})
	}
}

func setAttr(n *html.Node, key, value string) {
	for i := range n.Attr {
		if n.Attr[i].Key == key {
			n.Attr[i].Val = value
			return
		}
	}
	n.Attr = append(n.Attr, html.Attribute{Key: key, Val: value})
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func render(doc *html.Node) (string, error) {
	var sb strings.Builder
	if err := html.Render(&sb, doc); err != nil {
		return "", fmt.Errorf("render html: %w", err)
	}
	return sb.String(), nil
}

// renderInner — 一个元素的子节点 HTML（get(block) 的 inner）。
func renderInner(n *html.Node) (string, error) {
	var sb strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if err := html.Render(&sb, c); err != nil {
			return "", fmt.Errorf("render html: %w", err)
		}
	}
	return sb.String(), nil
}

// renderNode — 一个元素本身的 HTML（get(block) 的 outer）。
func renderNode(n *html.Node) (string, error) {
	var sb strings.Builder
	if err := html.Render(&sb, n); err != nil {
		return "", fmt.Errorf("render html: %w", err)
	}
	return sb.String(), nil
}

func hashOf(parts ...string) string {
	sum := sha1.Sum([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])[:8]
}
