package htmlpolicy

import (
	"errors"
	"strings"
	"testing"
)

const sampleBaseline = `body{margin:0;padding:16px}`

func TestRenderStaticAndForContent(t *testing.T) {
	imgID := "123e4567-e89b-42d3-a456-426614174000"
	raw := `<html><head><title>T</title><style>p{color:red}</style></head><body onload="x()"><p onclick="y()">hi</p><script>window.__x=1</script><img src="image:` + imgID + `" alt="a"></body></html>`
	res := mustNormalize(t, raw)
	canonical := string(res.HTML)

	resolve := func(id string) (string, error) {
		if id != imgID {
			return "", errors.New("unexpected id")
		}
		return "data:image/png;base64,AAAA", nil
	}
	// 可执行内容：保留 script/CSPV1，填基线占位，内联图片，不重写 CSP meta
	out, err := RenderForContent(canonical, true, sampleBaseline, resolve)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "<script") || !strings.Contains(out, "window.__x=1") {
		t.Fatal("effectiveJS=true 应保留 script")
	}
	if !strings.Contains(out, `<style id="xh-baseline">`+sampleBaseline+`</style>`) {
		t.Fatalf("基线占位应被填充: %.300s", out)
	}
	if !strings.Contains(out, "data:image/png;base64,AAAA") || strings.Contains(out, "image:"+imgID) {
		t.Fatal("图片应内联为 data:")
	}
	if !strings.Contains(out, CSPV1) && !strings.Contains(out, "script-src &#39;unsafe-inline&#39;") {
		t.Fatal("可执行内容不应重写 CSP meta 为静态策略")
	}
	if strings.Contains(out, "script-src 'none'") || strings.Contains(out, "script-src &#39;none&#39;") {
		t.Fatal("可执行内容不应切成静态 CSP")
	}

	// kill switch / v0：静态变体（去 script/on*，CSP script-src none）
	out, err = RenderForContent(canonical, false, sampleBaseline, resolve)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "window.__x=1") || strings.Contains(out, "onclick=") || strings.Contains(out, "onload=") {
		t.Fatalf("静态变体应去 script/on*: %.400s", out)
	}
	if !strings.Contains(out, "script-src &#39;none&#39;") {
		t.Fatalf("静态变体 meta CSP 应是 script-src 'none': %.400s", out)
	}
	if !strings.Contains(out, `data-xh-policy-guard`) {
		// 静态只去主动内容；守卫脚本同样被去掉，不应残留
	}
	if strings.Contains(out, "data-xh-policy-guard") {
		t.Fatal("静态变体所有 script（含守卫）都应移除")
	}

	// RenderStatic 与 RenderForContent(effective=false) 对 canonical 结果一致（都填基线）
	staticOut, err := RenderStatic(canonical, sampleBaseline, resolve)
	if err != nil {
		t.Fatal(err)
	}
	if staticOut != out {
		t.Fatalf("RenderStatic 应与静态 RenderForContent 一致:\n%s\n---\n%s", staticOut, out)
	}
	if Fi := FillBaselinePlaceholder(canonical, sampleBaseline); !strings.Contains(Fi, `<style id="xh-baseline">`+sampleBaseline+`</style>`) {
		t.Fatal("FillBaselinePlaceholder 未填充")
	}
	if Fi := FillBaselinePlaceholder("<html>no placeholder</html>", sampleBaseline); Fi != "<html>no placeholder</html>" {
		t.Fatal("无占位应原样返回")
	}
}

func TestRenderStaticV0Page(t *testing.T) {
	// v0 老页：无占位、有旧 CSP meta、无 script；静态变体补基线 + 静态 CSP
	page := `<html><head><meta charset="utf-8"><meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'"><style>h1{color:red}</style></head><body><h1 onclick="x()">旧页</h1></body></html>`
	out, err := RenderStatic(page, sampleBaseline, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, sampleBaseline) {
		t.Fatalf("v0 静态变体应注入基线: %s", out)
	}
	if strings.Contains(out, "onclick") {
		t.Fatalf("v0 静态变体应去 on*: %s", out)
	}
	if !strings.Contains(out, "script-src &#39;none&#39;") {
		t.Fatalf("v0 静态变体应设静态 CSP: %s", out)
	}
	if !strings.Contains(out, "<style>h1{color:red}</style>") {
		t.Fatalf("用户样式应保留: %s", out)
	}
}

func TestValidateAndStripInvalidImageRefs(t *testing.T) {
	good := "123e4567-e89b-42d3-a456-426614174000"
	bad := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	raw := `<p>x</p><img src="image:` + good + `"><img src="image:` + bad + `" alt="b">`
	res := mustNormalize(t, raw)
	if err := ValidateForPolicy(string(res.HTML), PolicyV1); err != nil {
		t.Fatalf("canonical 应通过 v1 校验: %v", err)
	}
	// 篡改 canonical：插入 script src → 校验失败
	if err := ValidateForPolicy(strings.Replace(string(res.HTML), "</body>", `<script src="https://evil/x.js"></script></body>`, 1), PolicyV1); err == nil {
		t.Fatal("带外部 script 的页面不应通过 v1 校验")
	}
	// v0：script / on* 拒绝，干净老页通过
	if err := ValidateForPolicy(`<html><body><p>ok</p></body></html>`, PolicyV0); err != nil {
		t.Fatalf("干净 v0 页应通过: %v", err)
	}
	if err := ValidateForPolicy(`<html><body><script>x()</script></body></html>`, PolicyV0); err == nil {
		t.Fatal("v0 带 script 应拒绝")
	}
	if err := ValidateForPolicy(`<html><body><p onclick="x()">x</p></body></html>`, PolicyV0); err == nil {
		t.Fatal("v0 带 on* 应拒绝")
	}
	if err := ValidateForPolicy(`<html><head><meta http-equiv="refresh" content="0"></head><body>x</body></html>`, PolicyV0); err == nil {
		t.Fatal("v0 meta refresh 应拒绝")
	}

	// 剥离无权引用：只去 bad 的 src，保留 good，计数 1，仍通过 fixed point
	canon, ids, removed, err := StripInvalidImageRefs(res.HTML, map[string]bool{bad: true})
	if err != nil {
		t.Fatal(err)
	}
	if removed != 1 {
		t.Fatalf("removed = %d", removed)
	}
	if len(ids) != 1 || ids[0] != good {
		t.Fatalf("ids = %v", ids)
	}
	s := string(canon)
	if strings.Contains(s, "image:"+bad) || !strings.Contains(s, `src="image:`+good+`"`) {
		t.Fatalf("剥离结果不对: %s", s)
	}
	if !strings.Contains(s, `alt="b"`) {
		t.Fatalf("alt 应保留: %s", s)
	}
	if err := ValidateForPolicy(s, PolicyV1); err != nil {
		t.Fatalf("剥离后仍应是合法 canonical: %v", err)
	}
	// 无 invalid：原样返回
	canon2, _, removed2, err := StripInvalidImageRefs(res.HTML, nil)
	if err != nil || removed2 != 0 || canon2 != res.HTML {
		t.Fatalf("nil invalid 应原样返回: %v %d", err, removed2)
	}
}
