package htmlsanitize

import (
	"errors"
	"strings"
	"testing"
)

const sample = `<!DOCTYPE html><html><head><title>t</title></head><body>
<h1>对比</h1><p>内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容内容</p>
</body></html>`

func TestProcessInjectsCSPWithoutBaseline(t *testing.T) {
	out, _, err := ProcessKeepingImageRefs(sample)
	if err != nil {
		t.Fatalf("Process: %v", err)
	}
	if !strings.Contains(out, "Content-Security-Policy") {
		t.Fatal("缺 CSP meta")
	}
	// 页面会被下载成文件，没有 HTTP 头时只能靠这个 meta 定编码；且必须在 prescan 的
	// 前 1024 字节内、排在 CSP 之前。
	charsetAt := strings.Index(out, `charset="utf-8"`)
	cspAt := strings.Index(out, "Content-Security-Policy")
	if charsetAt < 0 {
		t.Fatal("缺 charset meta（下载后中文会乱码）")
	}
	if charsetAt >= 1024 {
		t.Fatalf("charset meta 不在前 1024 字节内：%d", charsetAt)
	}
	if charsetAt > cspAt {
		t.Fatal("charset meta 应在 CSP 之前")
	}
	// 基线是渲染期的事（客户端注入），存进库就没法随版本更新了
	if strings.Contains(out, "-webkit-font-smoothing") || strings.Contains(out, "min(760px,100%)") {
		t.Fatal("版式基线不应写进存储的 HTML")
	}
	// 模型自己的样式必须原样保留（注入点不在这里，别顺手改了别人的样式）
	model := strings.Replace(sample, "</head>", "<style>h1{color:#c00}</style></head>", 1)
	out2, _, err := ProcessKeepingImageRefs(model)
	if err != nil {
		t.Fatalf("Process model style: %v", err)
	}
	if !strings.Contains(out2, "color:#c00") {
		t.Fatal("模型样式应保留")
	}
}

func TestProcessDropsDangerousNodes(t *testing.T) {
	raw := `<html><head></head><body>
<script>alert(1)</script>
<iframe src="file:///etc/passwd"></iframe>
<object data="x"></object>
<img src="https://evil.example/a.png" onerror="alert(1)">
<a href="javascript:alert(1)">x</a>
<a href="https://evil.example">y</a>
<a href="#ok">z</a>
<style>@import url(https://evil.example/a.css); .a{background:url(https://evil.example/b.png)}</style>
<p>正文正文正文正文正文正文正文正文正文正文正文正文正文正文正文正文正文</p>
</body></html>`
	out, _, err := ProcessKeepingImageRefs(raw)
	if err != nil {
		t.Fatalf("Process: %v", err)
	}
	for _, bad := range []string{"<script", "<iframe", "<object", "onerror", "javascript:", "evil.example", "@import"} {
		if strings.Contains(out, bad) {
			t.Errorf("应被清掉但仍存在: %q", bad)
		}
	}
	if !strings.Contains(out, `href="#ok"`) {
		t.Error("页内锚点应保留")
	}
}

// 采集必须在清洗之后：被 dropTags 删掉的节点里的图不能 pin。
func TestProcessKeepingSkipsRefsInDroppedTags(t *testing.T) {
	raw := strings.Replace(sample, "</body>",
		`<form><img src="image:in-form"></form><img src="image:kept"></body>`, 1)
	out, ids, err := ProcessKeepingImageRefs(raw)
	if err != nil {
		t.Fatalf("Process: %v", err)
	}
	if len(ids) != 1 || ids[0] != "kept" {
		t.Fatalf("只应收集最终正文里的图，实际 %v（%s）", ids, out)
	}
	if strings.Contains(out, "in-form") {
		t.Fatal("被删节点里的引用不应出现在正文")
	}
}

func TestProcessRejectsTruncated(t *testing.T) {
	if _, _, err := ProcessKeepingImageRefs(`<html><body><p>` + strings.Repeat("字", 300)); err == nil {
		t.Fatal("缺少 </html> 应报错（静默截断是这里唯一的拦截点）")
	}
}

func TestProcessRejectsTiny(t *testing.T) {
	if _, _, err := ProcessKeepingImageRefs(`<html><body>x</body></html>`); err == nil {
		t.Fatal("过短应报错")
	}
}

func TestProcessKeepsDataImage(t *testing.T) {
	raw := strings.Replace(sample, "<h1>", `<img src="data:image/png;base64,iVBORw0KGgo="><h1>`, 1)
	out, ids, err := ProcessKeepingImageRefs(raw)
	if err != nil {
		t.Fatalf("Process: %v", err)
	}
	if !strings.Contains(out, "data:image/png;base64") {
		t.Fatal("data:image 应保留（老页面自包含）")
	}
	if len(ids) != 0 {
		t.Fatalf("data: 不应算 image: 引用，实际 %v", ids)
	}
}

// CSS 背景图不支持：必须报错，不能让 cleanCSS 静默换成 none。
func TestProcessRejectsCSSBackgroundImage(t *testing.T) {
	styleBlock := strings.Replace(sample, "</head>", `<style>.hero{background-image:url(image:abc)}</style></head>`, 1)
	if _, _, err := ProcessKeepingImageRefs(styleBlock); err == nil {
		t.Fatal("style 块里的背景图引用应报错")
	}

	inlineAttr := strings.Replace(sample, "</body>", `<div style="background-image:url('image:abc')"></div></body>`, 1)
	if _, _, err := ProcessKeepingImageRefs(inlineAttr); err == nil {
		t.Fatal("style 属性里的背景图引用应报错")
	}
}

func TestTooShortIsSentinel(t *testing.T) {
	_, _, err := ProcessKeepingImageRefs(`<html><body></body></html>`)
	if !errors.Is(err, ErrTooShort) {
		t.Fatalf("短页面应能 errors.Is(ErrTooShort)，实际 %v", err)
	}
}

// 灵阅写入：保留 image:<id> 引用，不再产 base64；去重按出现顺序返回。
func TestProcessKeepingImageRefs(t *testing.T) {
	page := strings.Replace(sample, "</body>",
		`<img src="image:a" alt="一"><img src="image:b"><img src="image:a">
		 <img src="https://evil.example/x.png"><img src="javascript:alert(1)"></body>`, 1)
	out, ids, err := ProcessKeepingImageRefs(page)
	if err != nil {
		t.Fatalf("ProcessKeepingImageRefs: %v", err)
	}
	if strings.Contains(out, "data:image") {
		t.Fatal("保留引用模式不应产 base64")
	}
	if !strings.Contains(out, `src="image:a"`) || !strings.Contains(out, `src="image:b"`) {
		t.Fatalf("image: 引用应保留: %s", out)
	}
	if strings.Contains(out, "evil.example") || strings.Contains(out, "javascript:") {
		t.Fatal("外链/脚本 URL 仍应被剥掉")
	}
	if len(ids) != 2 || ids[0] != "a" || ids[1] != "b" {
		t.Fatalf("id 应去重且保持出现顺序，实际 %v", ids)
	}
	if !strings.Contains(out, "img-src data: blob: image:") {
		t.Fatalf("CSP 应放行 blob: / image:（Web/App 读路）: %s", out)
	}
}

func TestProcessKeepingImageRefsRejectsBadRef(t *testing.T) {
	empty := strings.Replace(sample, "</body>", `<img src="image:"></body>`, 1)
	if _, _, err := ProcessKeepingImageRefs(empty); err == nil {
		t.Fatal("空 id 应报错")
	}
	css := strings.Replace(sample, "</head>", `<style>.a{background:url(image:x)}</style></head>`, 1)
	if _, _, err := ProcessKeepingImageRefs(css); err == nil {
		t.Fatal("CSS 背景图引用应报错")
	}
}

// 分享/导出渲染：只换 src，不清洗；CSP 的 img-src 扩到调用方来源。
func TestRenderImageRefs(t *testing.T) {
	stored, _, err := ProcessKeepingImageRefs(strings.Replace(sample, "</body>", `<img src="image:a" alt="图"></body>`, 1))
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	out, err := RenderImageRefs(stored, func(id string) (string, error) {
		if id != "a" {
			return "", errors.New("unknown id")
		}
		return "/api/share/artifacts/tok/images/a", nil
	}, "http://example.com", "https://example.com")
	if err != nil {
		t.Fatalf("RenderImageRefs: %v", err)
	}
	if !strings.Contains(out, `src="/api/share/artifacts/tok/images/a"`) {
		t.Fatalf("src 应换成调用方地址: %s", out)
	}
	if strings.Contains(out, "image:a") {
		t.Fatal("不应残留 image: 引用")
	}
	for _, src := range []string{"http://example.com", "https://example.com", "blob:", "image:"} {
		if !strings.Contains(out, src) {
			t.Fatalf("CSP 应包含 %s: %s", src, out)
		}
	}
	// 分享页是重新解析 + 序列化的，charset 必须活着到浏览器（否则下载/预览又乱码）
	if !strings.Contains(out, `charset="utf-8"`) {
		t.Fatal("分享页丢了 charset meta")
	}
}

func TestRenderImageRefsKeepsOnEmptyAndFailsOnError(t *testing.T) {
	stored, _, err := ProcessKeepingImageRefs(strings.Replace(sample, "</body>", `<img src="image:a"></body>`, 1))
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	out, err := RenderImageRefs(stored, func(string) (string, error) { return "", nil })
	if err != nil {
		t.Fatalf("空结果不应失败: %v", err)
	}
	if !strings.Contains(out, `src="image:a"`) {
		t.Fatal("resolve 返回空串应保留原引用（降级）")
	}
	if _, err := RenderImageRefs(stored, func(string) (string, error) { return "", errors.New("gone") }); err == nil {
		t.Fatal("resolve 报错应整体失败")
	}
}

func TestCollectImageRefs(t *testing.T) {
	page := `<html><body><img src="image:a"><img src="image:b"><img src="image:a"><img src="data:image/png;base64,AA"></body></html>`
	ids, err := CollectImageRefs(page)
	if err != nil {
		t.Fatalf("CollectImageRefs: %v", err)
	}
	if len(ids) != 2 || ids[0] != "a" || ids[1] != "b" {
		t.Fatalf("实际 %v", ids)
	}
	if _, err := CollectImageRefs(`<html><body><style>.a{background:url(image:x)}</style></body></html>`); err == nil {
		t.Fatal("CSS 背景图引用应报错")
	}
}

// 大小写不同的 src/标签名也要能识别（模型手写 HTML 不保证小写）。
func TestProcessKeepingCaseInsensitive(t *testing.T) {
	page := strings.Replace(sample, "</body>", `<IMG SRC="image:Upper"></body>`, 1)
	out, ids, err := ProcessKeepingImageRefs(page)
	if err != nil {
		t.Fatalf("Process: %v", err)
	}
	if len(ids) != 1 || ids[0] != "Upper" {
		t.Fatalf("大写属性也该识别，实际 %v（%s）", ids, out)
	}
	if !strings.Contains(strings.ToLower(out), `src="image:upper"`) {
		t.Fatalf("最终正文应保留引用: %s", out)
	}
}

// 引用值两侧的空白要规范化，否则 Web 正则匹配不到、客户端拿到的 id 也带空格。
func TestProcessKeepingNormalizesRefWhitespace(t *testing.T) {
	page := strings.Replace(sample, "</body>", `<img src="  image:  spaced  "></body>`, 1)
	out, ids, err := ProcessKeepingImageRefs(page)
	if err != nil {
		t.Fatalf("Process: %v", err)
	}
	if len(ids) != 1 || ids[0] != "spaced" {
		t.Fatalf("id 应去掉两侧空白，实际 %v", ids)
	}
	if !strings.Contains(out, `src="image:spaced"`) {
		t.Fatalf("入库前应规范化引用: %s", out)
	}
}
