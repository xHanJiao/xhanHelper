package htmlpatch

import (
	"errors"
	"strings"
	"testing"

	"xhan-helper/internal/util/htmlpolicy"
)

const policyPage = `<html><head><style>p{color:#333}</style></head><body><p>第一段</p><p>第二段</p><ul><li>甲</li><li>乙</li></ul></body></html>`

func scanText(t *testing.T, src, text string) Block {
	t.Helper()
	blocks, err := Scan(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range blocks {
		if b.Tag != "img" && strings.Contains(b.Text, text) {
			return b
		}
	}
	t.Fatalf("找不到文本块 %q", text)
	return Block{}
}

func TestApplyEditPolicyV0VsV1(t *testing.T) {
	p := scanText(t, policyPage, "第一段")
	li := scanText(t, policyPage, "甲")

	// 顶层 insert：v0 拒 <script>/<input>/<button>；v1 允许
	frag := `<script>window.__x=1</script><label><input type="text" name="q"><button>按钮</button></label>`
	edit := Edit{Inserts: []InsertOp{{After: li.NID, Hash: li.Hash, HTML: `<li>新项 <button type="button" onclick="x()">B</button></li>`}}}
	// 注意：v1 insert 顶层标签列表含 script/input/button/label，但 li 锚点会被 liftAlways 抬到 ul 后面（顶层流式上下文）
	if _, _, err := ApplyEditWithPolicy(policyPage, edit, htmlpolicy.PolicyV0); !errors.Is(err, ErrBadFragment) {
		t.Fatalf("v0 插入带 button 的 li 片段应在片段内部（li 是 insertTags 允许）… 实际 err=%v", err)
	}
	// v0 顶层 insert script 被拒
	if _, _, err := ApplyEditWithPolicy(policyPage, Edit{Inserts: []InsertOp{{After: p.NID, Hash: p.Hash, HTML: `<script>alert(1)</script>`}}}, htmlpolicy.PolicyV0); !errors.Is(err, ErrBadFragment) {
		t.Fatalf("v0 顶层插入 script 应 ErrBadFragment，实际 %v", err)
	}
	out, _, err := ApplyEditWithPolicy(policyPage, Edit{Inserts: []InsertOp{{After: p.NID, Hash: p.Hash, HTML: frag}}}, htmlpolicy.PolicyV1)
	if err != nil {
		t.Fatalf("v1 顶层插入 script/input/button 应成功: %v", err)
	}
	if !strings.Contains(out, "<script>window.__x=1</script>") || !strings.Contains(out, `type="text"`) || !strings.Contains(out, "<button>按钮</button>") {
		t.Fatalf("v1 插入内容丢失: %s", out)
	}
	// v1 仍拒 iframe
	if _, _, err := ApplyEditWithPolicy(policyPage, Edit{Inserts: []InsertOp{{After: p.NID, Hash: p.Hash, HTML: `<iframe src="https://evil"></iframe>`}}}, htmlpolicy.PolicyV1); !errors.Is(err, ErrBadFragment) {
		t.Fatalf("v1 插入 iframe 应拒绝，实际 %v", err)
	}

	// ops.html：p 块内 v0 拒 <button>/<input>/<script>，v1 允许
	inner := `<button type="button" onclick="y()">点</button><input type="text"><script>z()</script>`
	if _, _, err := ApplyEditWithPolicy(policyPage, Edit{Ops: []Op{{NID: p.NID, Hash: p.Hash, HTML: &inner}}}, htmlpolicy.PolicyV0); !errors.Is(err, ErrBadFragment) {
		t.Fatalf("v0 p 内插 button 应拒绝，实际 %v", err)
	}
	out, _, err = ApplyEditWithPolicy(policyPage, Edit{Ops: []Op{{NID: p.NID, Hash: p.Hash, HTML: &inner}}}, htmlpolicy.PolicyV1)
	if err != nil {
		t.Fatalf("v1 p 内插 phrasing 控件应成功: %v", err)
	}
	if !strings.Contains(out, "onclick=\"y()\"") || !strings.Contains(out, "<script>z()</script>") {
		t.Fatalf("v1 内层内容丢失: %s", out)
	}

	// ops.outer：v0 拒 <input> 顶层；v1 允许
	outer := `<input type="text" name="n">`
	if _, _, err := ApplyEditWithPolicy(policyPage, Edit{Ops: []Op{{NID: p.NID, Hash: p.Hash, Outer: &outer}}}, htmlpolicy.PolicyV0); !errors.Is(err, ErrBadFragment) {
		t.Fatalf("v0 outer input 应拒绝，实际 %v", err)
	}
	out, _, err = ApplyEditWithPolicy(policyPage, Edit{Ops: []Op{{NID: p.NID, Hash: p.Hash, Outer: &outer}}}, htmlpolicy.PolicyV1)
	if err != nil || !strings.Contains(out, `<input type="text" name="n"/>`) && !strings.Contains(out, `<input type="text" name="n">`) {
		t.Fatalf("v1 outer input 失败: %v %s", err, out)
	}

	// 上下文 childTags 不变：tr 里仍只能放 td/th，v1 也不能塞 script
	table := `<html><head></head><body><table><tbody><tr><td>格</td></tr></tbody></table></body></html>`
	td := scanText(t, `<!doctype html>`+table, "格")
	if _, _, err := ApplyEditWithPolicy(table, Edit{Inserts: []InsertOp{{After: td.NID, Hash: td.Hash, HTML: `<tr><td>x</td></tr>`}}}, htmlpolicy.PolicyV1); err == nil {
		t.Fatal("v1 在 td 上插 tr 仍应被上下文规则拒绝")
	}
}

func TestApplyEditV1NestedScriptInP(t *testing.T) {
	// v1 允许 p 内联 script（phrasing content）
	p := scanText(t, policyPage, "第二段")
	inner := `文字<script>document.title='x'</script>`
	out, _, err := ApplyEditWithPolicy(policyPage, Edit{Ops: []Op{{NID: p.NID, Hash: p.Hash, HTML: &inner}}}, htmlpolicy.PolicyV1)
	if err != nil || !strings.Contains(out, `<script>document.title='x'</script>`) {
		t.Fatalf("v1 p 内联 script 应成功: %v %s", err, out)
	}
	// 但 v1 仍拒绝 p 内块级 div
	div := `<div>block</div>`
	if _, _, err := ApplyEditWithPolicy(policyPage, Edit{Ops: []Op{{NID: p.NID, Hash: p.Hash, HTML: &div}}}, htmlpolicy.PolicyV1); err == nil {
		t.Fatal("v1 p 内 div 仍应拒绝")
	}
	// v1 片段拒绝文档级标签 style/title/head/body
	for _, frag := range []string{`<style>p{color:red}</style>`, `<title>x</title>`, `<body>x</body>`} {
		if _, _, err := ApplyEditWithPolicy(policyPage, Edit{Inserts: []InsertOp{{After: p.NID, Hash: p.Hash, HTML: frag}}}, htmlpolicy.PolicyV1); err == nil {
			t.Errorf("v1 片段仍应拒 %s", frag)
		}
	}
}

// 默认 ApplyEdit 仍走 v0 语义（旧调用方不变）。
func TestApplyEditDefaultStillV0(t *testing.T) {
	p := scanText(t, policyPage, "第一段")
	htmlFrag := `<input type="text">`
	if _, _, err := ApplyEdit(policyPage, Edit{Ops: []Op{{NID: p.NID, Hash: p.Hash, HTML: &htmlFrag}}}); !errors.Is(err, ErrBadFragment) {
		t.Fatalf("ApplyEdit 默认应保持 v0 拒绝，实际 %v", err)
	}
}
