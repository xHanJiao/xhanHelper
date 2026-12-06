package htmlpatch

import (
	"errors"
	"strings"
	"testing"
)

const samplePage = `<html><head><style>
  body{background:#fff}
  .tag{color:#a08a6c}
</style></head><body>
  <h1>标题</h1>
  <p>第一段
     有缩进。</p>
  <p>含<span class="tag">标签</span>的段</p>
  <figure><img src="image:abc-1" alt="菜单"><figcaption>图注</figcaption></figure>
  <ul><li>条目一</li><li>条目二</li></ul>
  <table><tr><td>单元格</td></tr></table>
</body></html>`

func findBlock(t *testing.T, blocks []Block, nid string) Block {
	t.Helper()
	for _, b := range blocks {
		if b.NID == nid {
			return b
		}
	}
	t.Fatalf("没有 %s（现有：%+v）", nid, blocks)
	return Block{}
}

func blockText(blocks []Block, nid string) string {
	for _, b := range blocks {
		if b.NID == nid {
			return b.Text
		}
	}
	return ""
}

func mustScan(t *testing.T, source string) []Block {
	t.Helper()
	blocks, err := Scan(source)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	return blocks
}

func mustTree(t *testing.T, source string) []Node {
	t.Helper()
	nodes, err := ScanTree(source)
	if err != nil {
		t.Fatalf("scan tree: %v", err)
	}
	return nodes
}

func findTree(t *testing.T, nodes []Node, match func(Node) bool) Node {
	t.Helper()
	for _, n := range nodes {
		if match(n) {
			return n
		}
	}
	t.Fatalf("tree 里没有匹配的容器: %+v", nodes)
	return Node{}
}

func TestScanBlocksInDocumentOrder(t *testing.T) {
	blocks := mustScan(t, samplePage)
	want := []string{"t1", "t2", "t3", "img1", "t4", "t5", "t6", "t7"}
	var got []string
	for _, b := range blocks {
		got = append(got, b.NID)
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("块顺序不对\n got: %v\nwant: %v", got, want)
	}
	if b := findBlock(t, blocks, "t1"); b.Tag != "h1" || b.Text != "标题" {
		t.Fatalf("t1: %+v", b)
	}
	// 源码缩进折叠成一个空格，不变成换行
	if b := findBlock(t, blocks, "t2"); b.Text != "第一段 有缩进。" {
		t.Fatalf("t2 文本归一化不对: %q", b.Text)
	}
	// 含 span → rich
	if b := findBlock(t, blocks, "t3"); !b.Rich {
		t.Fatalf("t3 应标 rich: %+v", b)
	}
	if b := findBlock(t, blocks, "img1"); b.Tag != "img" || b.Image != "image:abc-1" || b.Alt != "菜单" {
		t.Fatalf("img1: %+v", b)
	}
	if b := findBlock(t, blocks, "t7"); b.Tag != "td" || b.Text != "单元格" {
		t.Fatalf("t7: %+v", b)
	}
	// 图注前后的结构不该把 figure 当成可编辑块
	if b := findBlock(t, blocks, "t4"); b.Tag != "figcaption" || b.Text != "图注" {
		t.Fatalf("t4: %+v", b)
	}
}

func TestScanIsStable(t *testing.T) {
	a := mustScan(t, samplePage)
	b := mustScan(t, samplePage)
	if len(a) != len(b) {
		t.Fatalf("两次扫描块数不同: %d vs %d", len(a), len(b))
	}
	for i := range a {
		if a[i].NID != b[i].NID || a[i].Hash != b[i].Hash {
			t.Fatalf("第 %d 块不稳定: %+v vs %+v", i, a[i], b[i])
		}
	}
}

func TestApplyText(t *testing.T) {
	blocks := mustScan(t, samplePage)
	target := findBlock(t, blocks, "t2")
	newText := "改过的第一段"
	out, changed, err := ApplyEdit(samplePage, Edit{Ops: []Op{{NID: "t2", Hash: target.Hash, Text: &newText}}})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if len(changed) != 1 || changed[0] != "t2" {
		t.Fatalf("changed: %v", changed)
	}
	after := mustScan(t, out)
	if got := blockText(after, "t2"); got != newText {
		t.Fatalf("t2 没改成: %q", got)
	}
	// 其他块文字不变
	if got := blockText(after, "t1"); got != "标题" {
		t.Fatalf("t1 被误改: %q", got)
	}
}

func TestApplyTextKeepsLineBreaks(t *testing.T) {
	blocks := mustScan(t, samplePage)
	target := findBlock(t, blocks, "t1")
	newText := "第一行\n第二行"
	out, _, err := ApplyEdit(samplePage, Edit{Ops: []Op{{NID: "t1", Hash: target.Hash, Text: &newText}}})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if got := blockText(mustScan(t, out), "t1"); got != newText {
		t.Fatalf("换行没保住: %q", got)
	}
	if !strings.Contains(out, "<br") {
		t.Fatal("换行应写成 <br>")
	}
}

func TestApplyImage(t *testing.T) {
	blocks := mustScan(t, samplePage)
	target := findBlock(t, blocks, "img1")
	img := "image:new-2"
	alt := "新菜单"
	out, _, err := ApplyEdit(samplePage, Edit{Ops: []Op{{NID: "img1", Hash: target.Hash, Image: &img, Alt: &alt}}})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	b := findBlock(t, mustScan(t, out), "img1")
	if b.Image != img || b.Alt != alt {
		t.Fatalf("图片没换: %+v", b)
	}
}

func TestApplyRejectsStaleHash(t *testing.T) {
	blocks := mustScan(t, samplePage)
	target := findBlock(t, blocks, "t2")
	text := "x"
	_, _, err := ApplyEdit(samplePage, Edit{Ops: []Op{{NID: "t2", Hash: "deadbeef", Text: &text}}})
	if !errors.Is(err, ErrHashMismatch) {
		t.Fatalf("hash 不符应拒绝，实际 %v（目标 %+v）", err, target)
	}
}

func TestApplyRejectsRichBlock(t *testing.T) {
	blocks := mustScan(t, samplePage)
	target := findBlock(t, blocks, "t3")
	text := "x"
	if _, _, err := ApplyEdit(samplePage, Edit{Ops: []Op{{NID: "t3", Hash: target.Hash, Text: &text}}}); !errors.Is(err, ErrRichBlock) {
		t.Fatalf("rich 块应拒绝，实际 %v", err)
	}
}

func TestApplyRejectsTypeMismatch(t *testing.T) {
	blocks := mustScan(t, samplePage)
	text := "x"
	img := "image:x"
	if _, _, err := ApplyEdit(samplePage, Edit{Ops: []Op{{NID: "img1", Hash: findBlock(t, blocks, "img1").Hash, Text: &text}}}); !errors.Is(err, ErrNotTextBlock) {
		t.Fatalf("给图片写 text 应拒绝，实际 %v", err)
	}
	if _, _, err := ApplyEdit(samplePage, Edit{Ops: []Op{{NID: "t1", Hash: findBlock(t, blocks, "t1").Hash, Image: &img}}}); !errors.Is(err, ErrNotImageBlock) {
		t.Fatalf("给文本块换图应拒绝，实际 %v", err)
	}
}

func TestApplyRejectsDuplicateAndUnknownNID(t *testing.T) {
	blocks := mustScan(t, samplePage)
	h := findBlock(t, blocks, "t1").Hash
	text := "a"
	if _, _, err := ApplyEdit(samplePage, Edit{Ops: []Op{
		{NID: "t1", Hash: h, Text: &text},
		{NID: "t1", Hash: h, Text: &text},
	}}); !errors.Is(err, ErrDuplicateNID) {
		t.Fatalf("重复 nid 应拒绝，实际 %v", err)
	}
	if _, _, err := ApplyEdit(samplePage, Edit{Ops: []Op{{NID: "t99", Hash: h, Text: &text}}}); !errors.Is(err, ErrNoSuchBlock) {
		t.Fatalf("不存在的 nid 应拒绝，实际 %v", err)
	}
}

func TestApplyRejectsInlineImage(t *testing.T) {
	legacy := strings.Replace(samplePage, `src="image:abc-1"`, `src="data:image/png;base64,AAA"`, 1)
	blocks := mustScan(t, legacy)
	b := findBlock(t, blocks, "img1")
	if !b.Legacy {
		t.Fatalf("data: 图应标 legacy: %+v", b)
	}
	img := "image:new"
	if _, _, err := ApplyEdit(legacy, Edit{Ops: []Op{{NID: "img1", Hash: b.Hash, Image: &img}}}); !errors.Is(err, ErrBadImageRef) {
		t.Fatalf("早期 base64 图应拒绝，实际 %v", err)
	}
}

func TestStyleReadAndReplace(t *testing.T) {
	css, hash, err := Style(samplePage)
	if err != nil {
		t.Fatalf("style: %v", err)
	}
	if !strings.Contains(css, "background:#fff") || hash == "" {
		t.Fatalf("样式提取不对: %q / %q", css, hash)
	}

	newCSS := "body{background:#111;color:#eee}"
	out, err := ReplaceStyle(samplePage, newCSS, hash)
	if err != nil {
		t.Fatalf("replace style: %v", err)
	}
	got, _, err := Style(out)
	if err != nil {
		t.Fatalf("style after: %v", err)
	}
	if got != newCSS {
		t.Fatalf("样式没换: %q", got)
	}
	// 正文块不受影响
	if blocks := mustScan(t, out); blockText(blocks, "t1") != "标题" {
		t.Fatal("换样式不该动正文")
	}
}

func TestStyleRejectsStaleHash(t *testing.T) {
	if _, err := ReplaceStyle(samplePage, "body{}", "deadbeef"); !errors.Is(err, ErrStyleHash) {
		t.Fatalf("样式 hash 不符应拒绝，实际 %v", err)
	}
}

// 没有 <style> 不算错误：get(style) 回空，patch(style) 新建一段。
func TestStyleMissingIsCreatable(t *testing.T) {
	noStyle := `<html><head></head><body><p>x</p></body></html>`
	css, hash, err := Style(noStyle)
	if err != nil || css != "" || hash != "" {
		t.Fatalf("没有 style 应回空: %q / %q / %v", css, hash, err)
	}
	out, err := ReplaceStyle(noStyle, "body{color:#111}", "")
	if err != nil {
		t.Fatalf("首次写样式: %v", err)
	}
	got, newHash, err := Style(out)
	if err != nil || got != "body{color:#111}" || newHash == "" {
		t.Fatalf("新建的样式读不回来: %q / %q / %v", got, newHash, err)
	}
	// 已有样式时，hash 不符仍要拒绝
	if _, err := ReplaceStyle(out, "body{}", "deadbeef"); !errors.Is(err, ErrStyleHash) {
		t.Fatalf("旧样式 hash 不符应拒绝，实际 %v", err)
	}
}

// 删图时：裸文字 div 算内容（保住），class 带 cap 的 div 算图注（跟图一起收）。
func TestRemoveImageKeepsPlainTextDiv(t *testing.T) {
	page := `<html><body><p>正文够长够长够长</p>` +
		`<figure><img src="image:a" alt="x"><figcaption>图注</figcaption><div>图里还有一句正文</div></figure></body></html>`
	blocks := mustScan(t, page)
	out, _, err := ApplyEdit(page, Edit{Removes: []RemoveOp{{NID: "img1", Hash: findBlock(t, blocks, "img1").Hash}}})
	if err != nil {
		t.Fatalf("remove: %v", err)
	}
	if !strings.Contains(out, "图里还有一句正文") {
		t.Fatalf("非图注的 div 文字不该被收走: %s", out)
	}
}

func TestApplyTextTooLong(t *testing.T) {
	blocks := mustScan(t, samplePage)
	h := findBlock(t, blocks, "t1").Hash
	long := strings.Repeat("字", MaxTextRunes+1)
	if _, _, err := ApplyEdit(samplePage, Edit{Ops: []Op{{NID: "t1", Hash: h, Text: &long}}}); !errors.Is(err, ErrTextTooLong) {
		t.Fatalf("超长文本应拒绝，实际 %v", err)
	}
}

func TestTextOfKeepsWordSeparator(t *testing.T) {
	page := `<html><body><p>Hello <em>world</em> again</p></body></html>`
	blocks := mustScan(t, page)
	if len(blocks) != 1 {
		t.Fatalf("应只有 1 块: %+v", blocks)
	}
	if blocks[0].Text != "Hello world again" {
		t.Fatalf("内联元素之间不能粘字: %q", blocks[0].Text)
	}
}

func TestApplyRejectsLongAlt(t *testing.T) {
	blocks := mustScan(t, samplePage)
	img := findBlock(t, blocks, "img1")
	alt := strings.Repeat("字", MaxAltRunes+1)
	if _, _, err := ApplyEdit(samplePage, Edit{Ops: []Op{{NID: "img1", Hash: img.Hash, Alt: &alt}}}); !errors.Is(err, ErrAltTooLong) {
		t.Fatalf("超长 alt 应拒绝，实际 %v", err)
	}
}

func TestApplyRejectsEmptyOp(t *testing.T) {
	blocks := mustScan(t, samplePage)
	h := findBlock(t, blocks, "t1").Hash
	if _, _, err := ApplyEdit(samplePage, Edit{Ops: []Op{{NID: "t1", Hash: h}}}); !errors.Is(err, ErrEmptyOp) {
		t.Fatalf("空 op 应报 ErrEmptyOp，实际 %v", err)
	}
}

// pre 里的缩进是内容，归一化会压平，所以 pre 刻意不进可编辑块。
func TestPreIsNotEditable(t *testing.T) {
	page := `<html><body><pre>func main() {
    fmt.Println("hi")
}</pre></body></html>`
	for _, b := range mustScan(t, page) {
		if b.Tag == "pre" {
			t.Fatalf("pre 不该出现: %+v", b)
		}
	}
}

// ---------- insert / remove ----------

func TestInsertAfterAnchor(t *testing.T) {
	blocks := mustScan(t, samplePage)
	h := findBlock(t, blocks, "t1").Hash
	frag := `<figure class="photo"><img src="image:new-9" alt="新图"><figcaption>新图注</figcaption></figure>`
	out, _, err := ApplyEdit(samplePage, Edit{
		Inserts: []InsertOp{{After: "t1", Hash: h, HTML: frag}},
	})
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	after := mustScan(t, out)
	// h1 之后应立刻是新的图片块
	if len(after) < 2 || after[0].NID != "t1" || after[1].Tag != "img" || after[1].Image != "image:new-9" {
		t.Fatalf("插入位置不对: %+v", after)
	}
}

func TestInsertSameAnchorKeepsOrder(t *testing.T) {
	blocks := mustScan(t, samplePage)
	h := findBlock(t, blocks, "t1").Hash
	out, _, err := ApplyEdit(samplePage, Edit{
		Inserts: []InsertOp{
			{After: "t1", Hash: h, HTML: `<p>第一段新内容</p>`},
			{After: "t1", Hash: h, HTML: `<p>第二段新内容</p>`},
		},
	})
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	texts := make([]string, 0, 3)
	for _, b := range mustScan(t, out) {
		if b.Tag == "p" && strings.Contains(b.Text, "新内容") {
			texts = append(texts, b.Text)
		}
	}
	if len(texts) != 2 || texts[0] != "第一段新内容" || texts[1] != "第二段新内容" {
		t.Fatalf("同锚点顺序应与数组一致，实际 %v", texts)
	}
}

func TestInsertRejectsBadFragment(t *testing.T) {
	blocks := mustScan(t, samplePage)
	h := findBlock(t, blocks, "t1").Hash
	for _, frag := range []string{
		`<script>alert(1)</script>`,
		`<style>body{}</style>`,
		`<iframe src="x"></iframe>`,
		`散文本`,
		`   `,
	} {
		if _, _, err := ApplyEdit(samplePage, Edit{
			Inserts: []InsertOp{{After: "t1", Hash: h, HTML: frag}},
		}); !errors.Is(err, ErrBadFragment) {
			t.Fatalf("片段 %q 应拒绝，实际 %v", frag, err)
		}
	}
}

func TestInsertRejectsStaleAnchor(t *testing.T) {
	if _, _, err := ApplyEdit(samplePage, Edit{
		Inserts: []InsertOp{{After: "t1", Hash: "deadbeef", HTML: `<p>x</p>`}},
	}); !errors.Is(err, ErrHashMismatch) {
		t.Fatalf("锚点 hash 不符应拒绝，实际 %v", err)
	}
	if _, _, err := ApplyEdit(samplePage, Edit{
		Inserts: []InsertOp{{After: "t99", Hash: "x", HTML: `<p>x</p>`}},
	}); !errors.Is(err, ErrNoSuchBlock) {
		t.Fatalf("锚点不存在应拒绝，实际 %v", err)
	}
}

// 表格上下文：锚在 tr 上可以插行，锚在 td 上可以插格；插错内容才拒绝。
func TestInsertTableContext(t *testing.T) {
	page := `<html><body><p>正文</p><table><caption>表题</caption>` +
		`<thead><tr><th>项目</th></tr></thead><tbody><tr><td>甲</td><td>乙</td></tr></tbody></table><p>尾</p></body></html>`
	blocks := mustScan(t, page)
	trees := mustTree(t, page)
	lastRow := findTree(t, trees, func(n Node) bool { return n.Tag == "tr" && strings.Contains(n.Text, "甲乙") })
	out, _, err := ApplyEdit(page, Edit{
		Inserts: []InsertOp{{After: lastRow.NID, Hash: lastRow.Hash, HTML: `<tr><td>丙</td><td>丁</td></tr>`}},
	})
	if err != nil {
		t.Fatalf("插行: %v", err)
	}
	if !strings.Contains(out, `<td>乙</td></tr><tr><td>丙</td><td>丁</td></tr></tbody>`) {
		t.Fatalf("新行应落在表格末尾: %s", out)
	}

	var td Block
	for _, b := range blocks {
		if b.Tag == "td" && b.Text == "乙" {
			td = b
		}
	}
	if td.NID == "" {
		t.Fatalf("没找到「乙」单元格: %+v", blocks)
	}
	out, _, err = ApplyEdit(page, Edit{
		Inserts: []InsertOp{{After: td.NID, Hash: td.Hash, HTML: `<td>丙</td>`}},
	})
	if err != nil {
		t.Fatalf("插格: %v", err)
	}
	if !strings.Contains(out, `<td>乙</td><td>丙</td></tr>`) {
		t.Fatalf("新格应落在单元格之后: %s", out)
	}

	// 在 tr 里插段落仍要拒绝：浏览器会把内容挤出表格，位置静默错位。
	if _, _, err := ApplyEdit(page, Edit{
		Inserts: []InsertOp{{After: td.NID, Hash: td.Hash, HTML: `<p class="lead">插入</p>`}},
	}); !errors.Is(err, ErrBadFragment) || !strings.Contains(err.Error(), "只能") {
		t.Fatalf("tr 里插段落应明确拒绝，实际 %v", err)
	}
	// 源码顶层是 tr、落点是 tr 的子节点：不能靠 HTML5 包一层混过去，必须拒绝。
	if _, _, err := ApplyEdit(page, Edit{
		Inserts: []InsertOp{{After: td.NID, Hash: td.Hash, HTML: `<tr><td>错</td></tr>`}},
	}); !errors.Is(err, ErrBadFragment) {
		t.Fatalf("td 后插 tr 应拒绝，实际 %v", err)
	}
	// tbody 里只能插 tr；整张 table 也不行。
	if _, _, err := ApplyEdit(page, Edit{
		Inserts: []InsertOp{{After: lastRow.NID, Hash: lastRow.Hash, HTML: `<table><tr><td>错</td></tr></table>`}},
	}); !errors.Is(err, ErrBadFragment) {
		t.Fatalf("tr 后插整张表应拒绝，实际 %v", err)
	}

	// 表格本身有 eN，可以当锚点往后加块（以前「表格是最后一个块」只能整页重写）。
	table := findTree(t, trees, func(n Node) bool { return n.Tag == "table" })
	out, _, err = ApplyEdit(page, Edit{
		Inserts: []InsertOp{{After: table.NID, Hash: table.Hash, HTML: `<p class="lead">表后新增</p>`}},
	})
	if err != nil {
		t.Fatalf("表格后插块: %v", err)
	}
	if !strings.Contains(out, `</table><p class="lead">表后新增</p><p>尾</p>`) {
		t.Fatalf("新块应落在表格之后: %s", out)
	}
}

// div 叶子文字并入 tN：空布局 div 仍是容器；带块级子元素的 div 也是容器。
func TestScanTextDivAndContainers(t *testing.T) {
	page := `<html><body><div class="kpi"><div class="kval">42</div><div class="dot"></div></div>` +
		`<div class="cell">乙</div></body></html>`
	blocks := mustScan(t, page)
	if len(blocks) != 2 {
		t.Fatalf("应只有两个文字块（.kval / .cell），实际 %+v", blocks)
	}
	if blocks[0].Tag != "div" || blocks[0].Text != "42" || blocks[0].Class != "kval" {
		t.Fatalf("div 文字块不对: %+v", blocks[0])
	}
	if blocks[1].Text != "乙" {
		t.Fatalf("div.cell 不对: %+v", blocks[1])
	}
	trees := mustTree(t, page)
	kpi := findTree(t, trees, func(n Node) bool { return n.Class == "kpi" })
	if kpi.Tag != "div" || kpi.Depth != 1 || kpi.Text != "42" {
		t.Fatalf("外层 .kpi 应是容器: %+v", kpi)
	}
	findTree(t, trees, func(n Node) bool { return n.Class == "dot" }) // 空 div 也必须可定位

	d, err := Lookup(page, blocks[0].NID)
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	if d.Inner != "42" || d.Outer != `<div class="kval">42</div>` {
		t.Fatalf("block inner/outer 不对: inner=%q outer=%q", d.Inner, d.Outer)
	}
}

// 富文本/整行/整格用 html / outer 局部替换。
func TestApplyHTMLAndOuter(t *testing.T) {
	page := `<html><body><p>前</p><div class="row"><span class="dot"></span><b>50</b></div>` +
		`<table><tr><td>甲</td></tr></table></body></html>`
	blocks := mustScan(t, page)
	row := findBlock(t, blocks, "t2")
	inner := `<span class="dot s2"></span>已回款 <b>50</b>`
	out, changed, err := ApplyEdit(page, Edit{Ops: []Op{{NID: row.NID, Hash: row.Hash, HTML: &inner}}})
	if err != nil {
		t.Fatalf("html: %v", err)
	}
	if !strings.Contains(out, `<div class="row"><span class="dot s2"></span>已回款 <b>50</b></div>`) {
		t.Fatalf("内层替换丢了外层 class 或内容: %s", out)
	}
	if len(changed) != 1 || changed[0] != row.NID {
		t.Fatalf("changed: %v", changed)
	}

	trees := mustTree(t, out)
	tr := findTree(t, trees, func(n Node) bool { return n.Tag == "tr" })
	outer := `<tr class="night"><td>乙</td></tr>`
	out2, _, err := ApplyEdit(out, Edit{Ops: []Op{{NID: tr.NID, Hash: tr.Hash, Outer: &outer}}})
	if err != nil {
		t.Fatalf("outer: %v", err)
	}
	if !strings.Contains(out2, `<tr class="night"><td>乙</td></tr>`) || strings.Contains(out2, "<td>甲</td>") {
		t.Fatalf("整行替换不对: %s", out2)
	}

	// outer 也必须符合父容器的子节点规则：tr 里不能换成 <p>。
	var td Block
	for _, b := range blocks {
		if b.Tag == "td" {
			td = b
		}
	}
	badOuter := `<p>不是单元格</p>`
	if _, _, err := ApplyEdit(page, Edit{Ops: []Op{{NID: td.NID, Hash: td.Hash, Outer: &badOuter}}}); !errors.Is(err, ErrBadFragment) {
		t.Fatalf("tr 里 outer 换成 p 应拒绝，实际 %v", err)
	}
}

// p 是 phrasing content：html 里塞 div 会让浏览器重解析时把 p 截断，必须拒绝；
// 嵌套在内联标签里的块同样要拒绝（只看顶层会漏）。
func TestApplyHTMLRejectsBlockInPhrasing(t *testing.T) {
	page := `<html><body><p>正文</p></body></html>`
	blocks := mustScan(t, page)
	h := findBlock(t, blocks, "t1").Hash
	for _, frag := range []string{`<div>块</div>`, `<span><div>块</div></span>`, `<a><span><p>块</p></span></a>`} {
		if _, _, err := ApplyEdit(page, Edit{Ops: []Op{{NID: "t1", Hash: h, HTML: &frag}}}); !errors.Is(err, ErrBadFragment) {
			t.Fatalf("p 里放 %q 应拒绝，实际 %v", frag, err)
		}
	}
	ok := `<span><b>内联</b>内容</span>`
	if _, _, err := ApplyEdit(page, Edit{Ops: []Op{{NID: "t1", Hash: h, HTML: &ok}}}); err != nil {
		t.Fatalf("纯内联内容应允许: %v", err)
	}
}

// 表格/列表容器的 html 按内容模型走；源码顶层标签错就拒绝，不让 HTML5 包一层混过去。
func TestApplyHTMLRestrictedContexts(t *testing.T) {
	page := `<html><body><table><tbody><tr><td>甲</td></tr></tbody></table><ul><li>一</li></ul></body></html>`
	trees := mustTree(t, page)
	tr := findTree(t, trees, func(n Node) bool { return n.Tag == "tr" })
	tbody := findTree(t, trees, func(n Node) bool { return n.Tag == "tbody" })
	ul := findTree(t, trees, func(n Node) bool { return n.Tag == "ul" })
	table := findTree(t, trees, func(n Node) bool { return n.Tag == "table" })

	cells := `<td>新甲</td><td>新乙</td>`
	out, _, err := ApplyEdit(page, Edit{Ops: []Op{{NID: tr.NID, Hash: tr.Hash, HTML: &cells}}})
	if err != nil {
		t.Fatalf("tr 换单元格: %v", err)
	}
	if !strings.Contains(out, `<tr><td>新甲</td><td>新乙</td></tr>`) {
		t.Fatalf("tr 内层替换不对: %s", out)
	}
	badRow := `<tr><td>错</td></tr>`
	if _, _, err := ApplyEdit(page, Edit{Ops: []Op{{NID: tr.NID, Hash: tr.Hash, HTML: &badRow}}}); !errors.Is(err, ErrBadFragment) {
		t.Fatalf("tr 里放 tr 应拒绝，实际 %v", err)
	}
	row := `<tr><td>丙</td></tr>`
	out, _, err = ApplyEdit(page, Edit{Ops: []Op{{NID: tbody.NID, Hash: tbody.Hash, HTML: &row}}})
	if err != nil {
		t.Fatalf("tbody 换行: %v", err)
	}
	if !strings.Contains(out, `<tbody><tr><td>丙</td></tr></tbody>`) {
		t.Fatalf("新行应落进 tbody: %s", out)
	}
	badCell := `<td>错</td>`
	if _, _, err := ApplyEdit(page, Edit{Ops: []Op{{NID: tbody.NID, Hash: tbody.Hash, HTML: &badCell}}}); !errors.Is(err, ErrBadFragment) {
		t.Fatalf("tbody 里放 td 应拒绝，实际 %v", err)
	}
	item := `<li>新项</li>`
	out, _, err = ApplyEdit(page, Edit{Ops: []Op{{NID: ul.NID, Hash: ul.Hash, HTML: &item}}})
	if err != nil {
		t.Fatalf("ul 换列表项: %v", err)
	}
	if !strings.Contains(out, `<ul><li>新项</li></ul>`) {
		t.Fatalf("新项应落进 ul: %s", out)
	}
	badItem := `<p>不是列表项</p>`
	if _, _, err := ApplyEdit(page, Edit{Ops: []Op{{NID: ul.NID, Hash: ul.Hash, HTML: &badItem}}}); !errors.Is(err, ErrBadFragment) {
		t.Fatalf("ul 里放 p 应拒绝，实际 %v", err)
	}
	tableBody := `<tbody><tr><td>丁</td></tr></tbody>`
	out, _, err = ApplyEdit(page, Edit{Ops: []Op{{NID: table.NID, Hash: table.Hash, HTML: &tableBody}}})
	if err != nil {
		t.Fatalf("table 换 tbody: %v", err)
	}
	if !strings.Contains(out, `<table><tbody><tr><td>丁</td></tr></tbody></table>`) {
		t.Fatalf("新 tbody 应落进 table: %s", out)
	}
	badTable := `<div>错</div>`
	if _, _, err := ApplyEdit(page, Edit{Ops: []Op{{NID: table.NID, Hash: table.Hash, HTML: &badTable}}}); !errors.Is(err, ErrBadFragment) {
		t.Fatalf("table 里放 div 应拒绝，实际 %v", err)
	}
}

// 容器 hash 必须覆盖子树：只有图片不同的两个 .cell 不能同 hash，换子图后 hash 必须变。
func TestContainerHashCoversSubtree(t *testing.T) {
	page := `<html><body><div class="cell"><img src="image:a"></div><div class="cell"><img src="image:b"></div></body></html>`
	trees := mustTree(t, page)
	var cells []Node
	for _, n := range trees {
		if n.Class == "cell" {
			cells = append(cells, n)
		}
	}
	if len(cells) != 2 || cells[0].Hash == cells[1].Hash {
		t.Fatalf("不同子图的容器 hash 必须不同: %+v", cells)
	}
	blocks := mustScan(t, page)
	img := findBlock(t, blocks, "img1")
	next := "image:c"
	out, _, err := ApplyEdit(page, Edit{Ops: []Op{{NID: img.NID, Hash: img.Hash, Image: &next}}})
	if err != nil {
		t.Fatalf("换图: %v", err)
	}
	newCells := mustTree(t, out)
	var newFirst Node
	for _, n := range newCells {
		if n.Class == "cell" {
			newFirst = n
			break
		}
	}
	if newFirst.Hash == cells[0].Hash {
		t.Fatalf("换子图后容器 hash 应变化: before=%s after=%s", cells[0].Hash, newFirst.Hash)
	}
}

// 文本块 hash 同样要覆盖格式：rich 块走 ops.html，只看 tag+text 会放过「格式变了」的旧副本。
func TestTextBlockHashCoversFormatting(t *testing.T) {
	page := `<html><body><p>同一句<span class="dot"></span></p><p>同一句<span class="dot s2"></span></p></body></html>`
	blocks := mustScan(t, page)
	if len(blocks) != 2 || blocks[0].Text != blocks[1].Text {
		t.Fatalf("两段文字应相同: %+v", blocks)
	}
	if blocks[0].Hash == blocks[1].Hash {
		t.Fatalf("格式不同的同文字块 hash 必须不同: %s", blocks[0].Hash)
	}
	first := blocks[0]
	next := `<span class="dot s2"></span>`
	out, _, err := ApplyEdit(page, Edit{Ops: []Op{{NID: first.NID, Hash: first.Hash, HTML: &next}}})
	if err != nil {
		t.Fatalf("改格式: %v", err)
	}
	after := mustScan(t, out)
	if after[0].Hash == first.Hash {
		t.Fatalf("只改格式后 hash 应变化: before=%s after=%s", first.Hash, after[0].Hash)
	}
}

// 删容器（eN）也要走通，不能只支持文本块/图片。
func TestRemoveContainer(t *testing.T) {
	page := `<html><body><div class="card"><p>甲</p></div><p>乙</p></body></html>`
	trees := mustTree(t, page)
	card := findTree(t, trees, func(n Node) bool { return n.Class == "card" })
	out, _, err := ApplyEdit(page, Edit{Removes: []RemoveOp{{NID: card.NID, Hash: card.Hash}}})
	if err != nil {
		t.Fatalf("remove 容器: %v", err)
	}
	if strings.Contains(out, `class="card"`) || strings.Contains(out, "甲") {
		t.Fatalf("整张卡应删掉: %s", out)
	}
	if !strings.Contains(out, "乙") {
		t.Fatal("兄弟内容不该受影响")
	}
}

// 同一批里外层替换/删除与内层修改冲突：内层会落到脱离文档的节点上。
func TestEditConflictAncestorDescendant(t *testing.T) {
	page := `<html><body><div class="card"><p>甲</p><p>乙</p></div></body></html>`
	blocks := mustScan(t, page)
	trees := mustTree(t, page)
	card := findTree(t, trees, func(n Node) bool { return n.Class == "card" })
	p1 := findBlock(t, blocks, "t1")
	text := "改"
	outer := `<div class="card"><p>整卡换掉</p></div>`

	if _, _, err := ApplyEdit(page, Edit{
		Ops: []Op{{NID: card.NID, Hash: card.Hash, Outer: &outer}, {NID: p1.NID, Hash: p1.Hash, Text: &text}},
	}); !errors.Is(err, ErrEditConflict) {
		t.Fatalf("outer 外层 + 内层改动应拒绝，实际 %v", err)
	}
	inner := `<p>新</p>`
	if _, _, err := ApplyEdit(page, Edit{
		Ops:     []Op{{NID: card.NID, Hash: card.Hash, HTML: &inner}},
		Removes: []RemoveOp{{NID: p1.NID, Hash: p1.Hash}},
	}); !errors.Is(err, ErrEditConflict) {
		t.Fatalf("html 外层 + 删除内层应拒绝，实际 %v", err)
	}
	if _, _, err := ApplyEdit(page, Edit{
		Ops:     []Op{{NID: card.NID, Hash: card.Hash, HTML: &inner}},
		Inserts: []InsertOp{{After: p1.NID, Hash: p1.Hash, HTML: `<p>x</p>`}},
	}); !errors.Is(err, ErrEditConflict) {
		t.Fatalf("html 外层 + 内层锚点插入应拒绝，实际 %v", err)
	}

	// 插在外层元素自己后面是安全的（内层替换不影响元素本身）。
	okInner := `<p>新</p>`
	if _, _, err := ApplyEdit(page, Edit{
		Ops:     []Op{{NID: card.NID, Hash: card.Hash, HTML: &okInner}},
		Inserts: []InsertOp{{After: card.NID, Hash: card.Hash, HTML: `<p>后面</p>`}},
	}); err != nil {
		t.Fatalf("内层替换 + 插在自己后面应允许: %v", err)
	}
}

func TestRemoveTextBlock(t *testing.T) {
	blocks := mustScan(t, samplePage)
	out, changed, err := ApplyEdit(samplePage, Edit{
		Removes: []RemoveOp{{NID: "t2", Hash: findBlock(t, blocks, "t2").Hash}},
	})
	if err != nil {
		t.Fatalf("remove: %v", err)
	}
	if len(changed) != 0 {
		t.Fatalf("删除不该混进 updated（那是「内容被替换」的清单）: %v", changed)
	}
	if strings.Contains(out, "第一段") {
		t.Fatal("被删的段落还在")
	}
	if _, ok := findBlockOK(mustScan(t, out), "t2"); ok {
		// 编号会顺移，只要没有原文即可
		t.Log("块编号重排是预期的（nid 现场生成）")
	}
}

// 删 figure 里的图：连 figure 与图注一起删，不留空相框。
func TestRemoveImageRemovesFigure(t *testing.T) {
	blocks := mustScan(t, samplePage)
	out, _, err := ApplyEdit(samplePage, Edit{
		Removes: []RemoveOp{{NID: "img1", Hash: findBlock(t, blocks, "img1").Hash}},
	})
	if err != nil {
		t.Fatalf("remove: %v", err)
	}
	if strings.Contains(out, "<figure") || strings.Contains(out, "图注") {
		t.Fatalf("figure 与图注应一起删: %s", out)
	}
}

func TestRemoveImageWithoutFigure(t *testing.T) {
	page := `<html><body><p>正文够长够长够长</p><img src="image:a" alt="裸图"></body></html>`
	blocks := mustScan(t, page)
	out, _, err := ApplyEdit(page, Edit{
		Removes: []RemoveOp{{NID: "img1", Hash: findBlock(t, blocks, "img1").Hash}},
	})
	if err != nil {
		t.Fatalf("remove: %v", err)
	}
	if strings.Contains(out, "<img") {
		t.Fatal("裸图应被删")
	}
	if !strings.Contains(out, "正文够长够长够长") {
		t.Fatal("别的内容不该动")
	}
}

func TestRemoveRejectsStaleHash(t *testing.T) {
	if _, _, err := ApplyEdit(samplePage, Edit{
		Removes: []RemoveOp{{NID: "t1", Hash: "deadbeef"}},
	}); !errors.Is(err, ErrHashMismatch) {
		t.Fatalf("hash 不符应拒绝，实际 %v", err)
	}
}

func TestEditConflicts(t *testing.T) {
	blocks := mustScan(t, samplePage)
	h := findBlock(t, blocks, "t1").Hash
	text := "x"
	if _, _, err := ApplyEdit(samplePage, Edit{
		Ops:     []Op{{NID: "t1", Hash: h, Text: &text}},
		Removes: []RemoveOp{{NID: "t1", Hash: h}},
	}); !errors.Is(err, ErrEditConflict) {
		t.Fatalf("同一块既改又删应拒绝，实际 %v", err)
	}
	if _, _, err := ApplyEdit(samplePage, Edit{
		Inserts: []InsertOp{{After: "t1", Hash: h, HTML: `<p>x</p>`}},
		Removes: []RemoveOp{{NID: "t1", Hash: h}},
	}); !errors.Is(err, ErrEditConflict) {
		t.Fatalf("插入锚点被删应拒绝，实际 %v", err)
	}
}

func TestApplyEditEmpty(t *testing.T) {
	if _, _, err := ApplyEdit(samplePage, Edit{}); err == nil {
		t.Fatal("空编辑应拒绝")
	}
}

// findBlockOK — 找块（不 fatal），删块测试用。
func findBlockOK(blocks []Block, nid string) (Block, bool) {
	for _, b := range blocks {
		if b.NID == nid {
			return b, true
		}
	}
	return Block{}, false
}

// ---------- 删块后的空容器收缩 ----------

// 同一个 figure 里两张图：删一张不能把另一张带走（复审 P1）。
func TestRemoveImageKeepsSiblingImage(t *testing.T) {
	page := `<html><body><p>正文够长够长够长</p>` +
		`<figure><img src="image:a" alt="A"><img src="image:b" alt="B"><figcaption>两张</figcaption></figure></body></html>`
	blocks := mustScan(t, page)
	out, _, err := ApplyEdit(page, Edit{Removes: []RemoveOp{{NID: "img1", Hash: findBlock(t, blocks, "img1").Hash}}})
	if err != nil {
		t.Fatalf("remove: %v", err)
	}
	if strings.Contains(out, "image:a") {
		t.Fatalf("被删的图还在: %s", out)
	}
	if !strings.Contains(out, "image:b") || !strings.Contains(out, "figcaption") {
		t.Fatalf("另一张图和图注都该留着: %s", out)
	}
}

// 同一张图包在 div.grid 里也一样。
func TestRemoveImageKeepsSiblingInNestedGrid(t *testing.T) {
	page := `<html><body><p>正文够长够长够长</p>` +
		`<figure><div class="grid"><img src="image:a"><img src="image:b"></div><figcaption>两张</figcaption></figure></body></html>`
	blocks := mustScan(t, page)
	out, _, err := ApplyEdit(page, Edit{Removes: []RemoveOp{{NID: "img1", Hash: findBlock(t, blocks, "img1").Hash}}})
	if err != nil {
		t.Fatalf("remove: %v", err)
	}
	if !strings.Contains(out, "image:b") {
		t.Fatalf("嵌套里的另一张图不该被删: %s", out)
	}
}

// div 相框 + 图注：删图后整块收掉，不留空相框（真机反馈）。
func TestRemoveImageDropsDivFrame(t *testing.T) {
	page := `<html><body><p>正文够长够长够长</p>` +
		`<div class="frame"><img src="image:a" alt="A"><figcaption>说明</figcaption></div></body></html>`
	blocks := mustScan(t, page)
	out, _, err := ApplyEdit(page, Edit{Removes: []RemoveOp{{NID: "img1", Hash: findBlock(t, blocks, "img1").Hash}}})
	if err != nil {
		t.Fatalf("remove: %v", err)
	}
	if strings.Contains(out, "class=\"frame\"") || strings.Contains(out, "说明") {
		t.Fatalf("空相框和图注都该收掉: %s", out)
	}
	if !strings.Contains(out, "正文够长够长够长") {
		t.Fatal("别的内容不该动")
	}
}

// 删掉一个段落，但兄弟段落还有文字：容器不能动。
func TestRemoveBlockKeepsNonEmptyAncestor(t *testing.T) {
	page := `<html><body><section><p>第一段文字</p><p>第二段文字</p></section></body></html>`
	blocks := mustScan(t, page)
	out, _, err := ApplyEdit(page, Edit{Removes: []RemoveOp{{NID: "t1", Hash: findBlock(t, blocks, "t1").Hash}}})
	if err != nil {
		t.Fatalf("remove: %v", err)
	}
	if !strings.Contains(out, "<section>") || !strings.Contains(out, "第二段文字") {
		t.Fatalf("还有内容的容器不该删: %s", out)
	}
}

// 删掉最后一条列表项：空 <ul> 一起走。
func TestRemoveLastListItemDropsList(t *testing.T) {
	page := `<html><body><p>正文够长够长够长</p><ul><li>唯一一条</li></ul></body></html>`
	blocks := mustScan(t, page)
	out, _, err := ApplyEdit(page, Edit{Removes: []RemoveOp{{NID: "t2", Hash: findBlock(t, blocks, "t2").Hash}}})
	if err != nil {
		t.Fatalf("remove: %v", err)
	}
	if strings.Contains(out, "<ul") {
		t.Fatalf("空列表该一起删: %s", out)
	}
}

// 单元格全删光：<table> 骨架不留（真机反馈）。
func TestRemoveAllCellsDropsTableSkeleton(t *testing.T) {
	page := `<html><body><p>正文够长够长够长</p>` +
		`<table><thead><tr><th>项目</th></tr></thead><tbody><tr><td>甲</td><td>乙</td></tr></tbody></table></body></html>`
	blocks := mustScan(t, page)
	removes := make([]RemoveOp, 0, 3)
	for _, b := range blocks {
		if b.Tag == "th" || b.Tag == "td" {
			removes = append(removes, RemoveOp{NID: b.NID, Hash: b.Hash})
		}
	}
	if len(removes) != 3 {
		t.Fatalf("应有 3 个单元格: %+v", blocks)
	}
	out, _, err := ApplyEdit(page, Edit{Removes: removes})
	if err != nil {
		t.Fatalf("remove: %v", err)
	}
	if strings.Contains(out, "<table") || strings.Contains(out, "<tr") {
		t.Fatalf("空表格骨架该一起删: %s", out)
	}
	if !strings.Contains(out, "正文够长够长够长") {
		t.Fatal("别的内容不该动")
	}
}

// ---------- 插入片段的表格族 ----------

func TestInsertRejectsTableParts(t *testing.T) {
	blocks := mustScan(t, samplePage)
	h := findBlock(t, blocks, "t5").Hash
	for _, frag := range []string{`<tr><td>y</td></tr>`, `<td>y</td>`, `<tbody><tr><td>y</td></tr></tbody>`} {
		_, _, err := ApplyEdit(samplePage, Edit{
			Inserts: []InsertOp{{After: "t5", Hash: h, HTML: frag}},
		})
		if !errors.Is(err, ErrBadFragment) || !strings.Contains(err.Error(), "表格行列") {
			t.Fatalf("片段 %q 应明确拒绝表格行列，实际 %v", frag, err)
		}
	}
}

func TestInsertWholeTable(t *testing.T) {
	blocks := mustScan(t, samplePage)
	h := findBlock(t, blocks, "t5").Hash
	out, _, err := ApplyEdit(samplePage, Edit{
		Inserts: []InsertOp{{After: "t5", Hash: h, HTML: `<table><tr><td>新格</td></tr></table>`}},
	})
	if err != nil {
		t.Fatalf("整张 table 应能插: %v", err)
	}
	if strings.Count(out, "<table") != 2 {
		t.Fatalf("应多出一张表: %s", out)
	}
	found := false
	for _, b := range mustScan(t, out) {
		if b.Tag == "td" && b.Text == "新格" {
			found = true
		}
	}
	if !found {
		t.Fatal("插入的单元格里应能扫出块，后续才能 patch")
	}
}

// 删掉唯一一块也不能把 <body> 摘掉（复审 8.2）。
func TestRemoveLastBlockKeepsBody(t *testing.T) {
	page := `<html><head><style>body{margin:0}</style></head><body><p>唯一正文</p></body></html>`
	blocks := mustScan(t, page)
	out, _, err := ApplyEdit(page, Edit{Removes: []RemoveOp{{NID: "t1", Hash: findBlock(t, blocks, "t1").Hash}}})
	if err != nil {
		t.Fatalf("remove: %v", err)
	}
	if !strings.Contains(out, "<body") {
		t.Fatalf("body 不能被摘掉: %s", out)
	}
}

// 单元格里唯一的段落被删 → 这一格跟着消失（已知行为，先钉住）。
func TestRemoveUniqueParagraphDropsCell(t *testing.T) {
	page := `<html><body><p>正文够长够长够长</p><table><tr><td><p>甲</p></td><td>乙</td></tr></table></body></html>`
	blocks := mustScan(t, page)
	var p Block
	for _, b := range blocks {
		if b.Tag == "p" && b.Text == "甲" {
			p = b
		}
	}
	if p.NID == "" {
		t.Fatalf("没找到「甲」: %+v", blocks)
	}
	out, _, err := ApplyEdit(page, Edit{Removes: []RemoveOp{{NID: p.NID, Hash: p.Hash}}})
	if err != nil {
		t.Fatalf("remove: %v", err)
	}
	if strings.Contains(out, "甲") || strings.Contains(out, "<td></td>") {
		t.Fatalf("空单元格应被收掉（不是留个空壳）: %s", out)
	}
	if !strings.Contains(out, "乙") {
		t.Fatal("另一格不该受影响")
	}
}

// div 拼的卡片网格同理：删掉卡里唯一的内容，整张卡消失。
func TestRemoveUniqueParagraphDropsCard(t *testing.T) {
	page := `<html><body><p>正文够长够长够长</p><div class="row"><div class="cell"><p>甲</p></div><div class="cell">乙</div></div></body></html>`
	blocks := mustScan(t, page)
	out, _, err := ApplyEdit(page, Edit{Removes: []RemoveOp{{NID: "t2", Hash: findBlock(t, blocks, "t2").Hash}}})
	if err != nil {
		t.Fatalf("remove: %v", err)
	}
	if strings.Contains(out, ">甲<") || strings.Contains(out, "class=\"cell\"></div><div") {
		t.Fatalf("空卡片应被收掉: %s", out)
	}
	if !strings.Contains(out, "乙") {
		t.Fatal("另一张卡不该受影响")
	}
}

// 真机结构：内层 .frame 收掉后，外层 .fig（胶带 + div 写的图注）也要一起走（复审 §九）。
func TestRemoveImageDropsFigFrameWithDivCaption(t *testing.T) {
	page := `<html><body><p>正文够长够长够长</p>` +
		`<div class="fig"><div class="tape"></div><div class="frame"><img src="image:a" alt="照片"></div>` +
		`<div class="cap">这张图的文件名是 a</div></div></body></html>`
	blocks := mustScan(t, page)
	out, _, err := ApplyEdit(page, Edit{Removes: []RemoveOp{{NID: "img1", Hash: findBlock(t, blocks, "img1").Hash}}})
	if err != nil {
		t.Fatalf("remove: %v", err)
	}
	if strings.Contains(out, "class=\"fig\"") || strings.Contains(out, "这张图的文件名") {
		t.Fatalf("外层相框与悬空图注都该收掉: %s", out)
	}
	if !strings.Contains(out, "正文够长够长够长") {
		t.Fatal("别的内容不该动")
	}
}

// 放宽后的安全边界：卡片里还有可寻址的标题/正文 → 卡片留着。
func TestRemoveImageKeepsCardWithTextBlocks(t *testing.T) {
	page := `<html><body><div class="card"><img src="image:a"><h3>标题</h3><p>正文文字</p></div></body></html>`
	blocks := mustScan(t, page)
	out, _, err := ApplyEdit(page, Edit{Removes: []RemoveOp{{NID: "img1", Hash: findBlock(t, blocks, "img1").Hash}}})
	if err != nil {
		t.Fatalf("remove: %v", err)
	}
	if !strings.Contains(out, "class=\"card\"") || !strings.Contains(out, "标题") || !strings.Contains(out, "正文文字") {
		t.Fatalf("有可寻址文本的卡片不该被收: %s", out)
	}
}

// 图注写成 <p> 时：p 有 nid，模型能自己删，所以相框先留着。
func TestRemoveImageKeepsFrameWhenCaptionIsParagraph(t *testing.T) {
	page := `<html><body><div class="fig"><img src="image:a"><p class="cap">说明</p></div></body></html>`
	blocks := mustScan(t, page)
	out, _, err := ApplyEdit(page, Edit{Removes: []RemoveOp{{NID: "img1", Hash: findBlock(t, blocks, "img1").Hash}}})
	if err != nil {
		t.Fatalf("remove: %v", err)
	}
	if !strings.Contains(out, "class=\"fig\"") || !strings.Contains(out, "说明") {
		t.Fatalf("图注是 <p> 时相框保留、由模型自己删: %s", out)
	}
}

// 嵌套在 div 里的 tr 也必须被拦（复审 8.4.1）。
func TestInsertRejectsNestedTablePart(t *testing.T) {
	blocks := mustScan(t, samplePage)
	h := findBlock(t, blocks, "t5").Hash
	_, _, err := ApplyEdit(samplePage, Edit{
		Inserts: []InsertOp{{After: "t5", Hash: h, HTML: `<div class="row"><tr><td>格</td></tr></div>`}},
	})
	if !errors.Is(err, ErrBadFragment) || !strings.Contains(err.Error(), "表格行列") {
		t.Fatalf("div 里套 tr 也应拒绝，实际 %v", err)
	}
}

// 图片嵌在段落里：删图不能把整段文字带走（段落是有 nid 的块，模型自己能处理）。
func TestRemoveInlineImageKeepsSurroundingText(t *testing.T) {
	page := `<html><body><section><p>看看这张图 <img src="image:a" alt="图"></p></section></body></html>`
	blocks := mustScan(t, page)
	out, _, err := ApplyEdit(page, Edit{Removes: []RemoveOp{{NID: "img1", Hash: findBlock(t, blocks, "img1").Hash}}})
	if err != nil {
		t.Fatalf("remove: %v", err)
	}
	if !strings.Contains(out, "看看这张图") {
		t.Fatalf("段落文字不该被一起删: %s", out)
	}
}

// 块要带 class：模型插新块时照抄它，间距/配色才不会丢。
func TestScanCarriesClass(t *testing.T) {
	page := `<html><body><p class="sec lead">甲</p><img class="photo" src="image:a"></body></html>`
	blocks := mustScan(t, page)
	if got := findBlock(t, blocks, "t1").Class; got != "sec lead" {
		t.Fatalf("文本块 class: %q", got)
	}
	if got := findBlock(t, blocks, "img1").Class; got != "photo" {
		t.Fatalf("图片块 class: %q", got)
	}
}

// 删块不能留下空白行（源码里那行只是缩进，但会攒起来、也让 get(full) 难读）。
func TestRemoveBlockLeavesNoBlankLine(t *testing.T) {
	page := "<html><body>\n<section>\n  <p>甲</p>\n  <p>乙</p>\n</section>\n</body></html>"
	blocks := mustScan(t, page)
	out, _, err := ApplyEdit(page, Edit{Removes: []RemoveOp{{NID: "t1", Hash: findBlock(t, blocks, "t1").Hash}}})
	if err != nil {
		t.Fatalf("remove: %v", err)
	}
	for i, line := range strings.Split(out, "\n") {
		if line != "" && strings.TrimSpace(line) == "" {
			t.Fatalf("第 %d 行是空白行: %q\n%s", i+1, line, out)
		}
	}
	if !strings.Contains(out, "乙") || strings.Contains(out, "甲") {
		t.Fatalf("删错了: %s", out)
	}
}

// 收缩整块容器时同理（删图连相框一起走，不留空行）。
func TestPruneLeavesNoBlankLine(t *testing.T) {
	page := "<html><body>\n<section>\n  <p>正文够长够长够长</p>\n  <figure>\n    <img src=\"image:a\">\n  </figure>\n  <p>尾巴</p>\n</section>\n</body></html>"
	blocks := mustScan(t, page)
	out, _, err := ApplyEdit(page, Edit{Removes: []RemoveOp{{NID: "img1", Hash: findBlock(t, blocks, "img1").Hash}}})
	if err != nil {
		t.Fatalf("remove: %v", err)
	}
	for i, line := range strings.Split(out, "\n") {
		if line != "" && strings.TrimSpace(line) == "" {
			t.Fatalf("第 %d 行是空白行: %q\n%s", i+1, line, out)
		}
	}
	if strings.Contains(out, "<figure") {
		t.Fatalf("空相框该收掉: %s", out)
	}
}

// 锚在图注上：段落落到整个 figure 之后，不能并进图里（真机回归第五轮）。
func TestInsertAfterFigcaptionLandsAfterFigure(t *testing.T) {
	page := `<html><body><p>正文</p><figure><img src="image:a" alt="x"><figcaption>图注</figcaption></figure><p>页脚</p></body></html>`
	blocks := mustScan(t, page)
	out, _, err := ApplyEdit(page, Edit{
		Inserts: []InsertOp{{After: "t2", Hash: findBlock(t, blocks, "t2").Hash, HTML: `<p class="lead">新增</p>`}},
	})
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	if !strings.Contains(out, "</figure><p class=\"lead\">新增</p>") {
		t.Fatalf("段落应在 figure 之后（容器兄弟层级）: %s", out)
	}
}

// 锚在列表项上：段落落到整个列表之后，不产出 <ul><p>。
func TestInsertAfterListItemLandsAfterList(t *testing.T) {
	page := `<html><body><ul><li>一</li><li>二</li></ul><p>尾</p></body></html>`
	blocks := mustScan(t, page)
	out, _, err := ApplyEdit(page, Edit{
		Inserts: []InsertOp{{After: "t2", Hash: findBlock(t, blocks, "t2").Hash, HTML: `<p>新增</p>`}},
	})
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	if !strings.Contains(out, "</ul><p>新增</p>") {
		t.Fatalf("段落应在列表之后: %s", out)
	}
}

// 列表项本身不能当「插列表项」的上下文：liftAlways 会把落点抬到整个列表之后，
// 再插 <li> 就是列表外的孤儿。现在顶层 li 不在 insertTags 里，直接拒绝。
func TestInsertRejectsOrphanListItem(t *testing.T) {
	page := `<html><body><ul><li>一</li><li>二</li></ul></body></html>`
	blocks := mustScan(t, page)
	last := findBlock(t, blocks, "t2")
	if _, _, err := ApplyEdit(page, Edit{
		Inserts: []InsertOp{{After: last.NID, Hash: last.Hash, HTML: `<li>三</li>`}},
	}); !errors.Is(err, ErrBadFragment) {
		t.Fatalf("列表项应拒绝（会落到列表外）: %v", err)
	}
}

// 锚在 <footer> 内部的块上：落在页脚内末尾（所以推荐锚在页脚之前那块）。
func TestInsertInsideFooterStaysInside(t *testing.T) {
	page := `<html><body><p>正文</p><footer><p>页脚</p></footer></body></html>`
	blocks := mustScan(t, page)
	out, _, err := ApplyEdit(page, Edit{
		Inserts: []InsertOp{{After: "t2", Hash: findBlock(t, blocks, "t2").Hash, HTML: `<p>新增</p>`}},
	})
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	if !strings.Contains(out, "页脚</p><p>新增</p></footer>") {
		t.Fatalf("锚在页脚内的块上会插进页脚: %s", out)
	}
}

// 推荐路径：锚在页脚之前那块 → 新内容落在页脚外、正文之后。
func TestInsertBeforeFooterLandsOutside(t *testing.T) {
	page := `<html><body><p>正文</p><footer><p>页脚</p></footer></body></html>`
	blocks := mustScan(t, page)
	out, _, err := ApplyEdit(page, Edit{
		Inserts: []InsertOp{{After: "t1", Hash: findBlock(t, blocks, "t1").Hash, HTML: `<p>新增</p>`}},
	})
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	if !strings.Contains(out, "<p>新增</p><footer>") {
		t.Fatalf("应落在页脚之前: %s", out)
	}
}

// 先在图注后插一段装饰，再删掉同一张 figure 的图：装饰块现在落在 figure 之外，
// 不该跟着「删图收缩空相框」一起消失（真机回归里「插入的 div 莫名没了」）。
func TestInsertedBlockSurvivesFigurePrune(t *testing.T) {
	page := `<html><body><div class="wrap"><figure><img src="image:a" alt="x"><figcaption>图注</figcaption></figure><p>页脚</p></div></body></html>`
	blocks := mustScan(t, page)
	figcap := findBlock(t, blocks, "t1")
	out, _, err := ApplyEdit(page, Edit{
		Inserts: []InsertOp{{After: "t1", Hash: figcap.Hash, HTML: `<div class="tape"></div>`}},
	})
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	if !strings.Contains(out, "</figure><div class=\"tape\"></div>") {
		t.Fatalf("装饰块应在 figure 之后: %s", out)
	}

	blocks = mustScan(t, out)
	img := findBlock(t, blocks, "img1")
	out2, _, err := ApplyEdit(out, Edit{Removes: []RemoveOp{{NID: "img1", Hash: img.Hash}}})
	if err != nil {
		t.Fatalf("remove img: %v", err)
	}
	if strings.Contains(out2, "<figure") {
		t.Fatalf("空 figure 应被收缩: %s", out2)
	}
	if !strings.Contains(out2, `class="tape"`) {
		t.Fatalf("之前插入的装饰块不该被收缩卷走: %s", out2)
	}
}

// 图注里还有一张图：删主图不能把图注里的图一起收走（审查 §七 P2-1）。
func TestRemoveImageKeepsMediaInsideCaption(t *testing.T) {
	page := `<html><body><p>正文</p><figure><img src="image:a" alt="主图">` +
		`<figcaption>图注 <img src="image:icon" alt="小图"></figcaption></figure></body></html>`
	blocks := mustScan(t, page)
	out, _, err := ApplyEdit(page, Edit{Removes: []RemoveOp{{NID: "img1", Hash: findBlock(t, blocks, "img1").Hash}}})
	if err != nil {
		t.Fatalf("remove: %v", err)
	}
	if !strings.Contains(out, "image:icon") {
		t.Fatalf("图注里的图不该被连带删: %s", out)
	}
}

// 锚在照片上：说明要留在 figure 里（figure 允许 flow content），别抬出去丢样式。
func TestInsertAfterFigureImageStaysInside(t *testing.T) {
	page := `<html><body><p>正文</p><figure class="fig"><img src="image:a" alt="照片"><figcaption>图注</figcaption></figure></body></html>`
	blocks := mustScan(t, page)
	out, _, err := ApplyEdit(page, Edit{
		Inserts: []InsertOp{{After: "img1", Hash: findBlock(t, blocks, "img1").Hash, HTML: `<p class="cap">新说明</p>`}},
	})
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	if !strings.Contains(out, `<p class="cap">新说明</p><figcaption>`) {
		t.Fatalf("说明应留在 figure 内、图注之前: %s", out)
	}
}

// 片段里嵌套会被安全清洗删掉的标签：直接拒，别「插入成功」但内容没了。
func TestInsertRejectsNestedDangerousTag(t *testing.T) {
	blocks := mustScan(t, samplePage)
	h := findBlock(t, blocks, "t1").Hash
	for _, frag := range []string{
		`<div><iframe src="x"></iframe></div>`,
		`<div><script>alert(1)</script></div>`,
		`<section><img src="image:a"><form></form></section>`,
	} {
		_, _, err := ApplyEdit(samplePage, Edit{
			Inserts: []InsertOp{{After: "t1", Hash: h, HTML: frag}},
		})
		if !errors.Is(err, ErrBadFragment) || !strings.Contains(err.Error(), "安全清洗") {
			t.Fatalf("片段 %q 应拒绝，实际 %v", frag, err)
		}
	}
}
