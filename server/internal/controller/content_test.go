package controller

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"xhan-helper/internal/model"
	"xhan-helper/internal/util/htmlpolicy"
)

func seedCanonicalArtifact(t *testing.T, env *importEnv, id, title, rawHTML string) (*model.Artifact, string) {
	t.Helper()
	res, err := htmlpolicy.Normalize(rawHTML)
	if err != nil {
		t.Fatalf("normalize seed: %v", err)
	}
	a := &model.Artifact{ID: id, UserID: "u1", ConversationID: "", Title: title, Summary: "摘要", Tags: "导入", SourceHTML: rawHTML}
	if err := env.repo.SaveCanonical(context.Background(), a, res.HTML); err != nil {
		t.Fatal(err)
	}
	return a, string(res.HTML)
}

func TestRenderURLAndV1ContentEndpoint(t *testing.T) {
	env := newImportEnv(t)
	env.cfg.Artifact.AllowScripts = true
	ctx := context.Background()
	img, err := env.images.Upload(ctx, "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, uniquePNG(t, 3))
	if err != nil {
		t.Fatal(err)
	}
	raw := `<html><head><title>v1</title><style>p{color:#333}</style></head><body onload="boot()"><p onclick="tap()">可执行内容</p><img src="image:` + img.ID + `"><script>window.__ok = 1;</script></body></html>`
	a, _ := seedCanonicalArtifact(t, env, "v1a", "v1 标题", raw)
	if err := env.refs.Sync(ctx, model.ImageOwnerArtifact, a.ID, []string{img.ID}); err != nil {
		t.Fatal(err)
	}
	// 另一个用户的页面
	other := &model.Artifact{ID: "other-u2", UserID: "u2", ConversationID: "", Title: "别人的", Summary: "s", Tags: "t", SourceHTML: raw}
	res, _ := htmlpolicy.Normalize(raw)
	if err := env.repo.SaveCanonical(ctx, other, res.HTML); err != nil {
		t.Fatal(err)
	}

	// render-url：配置 origin 拼 URL（忽略 Host 头），no-store，返回字段
	c, w := newCtrlContext(http.MethodGet, "/api/artifacts/v1a/render-url", "", gin.Params{{Key: "id", Value: "v1a"}})
	c.Request.Host = "evil.example"
	env.ah.RenderArtifactURL(c)
	if w.Code != http.StatusOK {
		t.Fatalf("render-url: %d %s", w.Code, w.Body.String())
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("render-url 应 no-store: %q", w.Header().Get("Cache-Control"))
	}
	var rr struct {
		Data struct {
			URL           string   `json:"url"`
			EffectiveJS   bool     `json:"effective_js"`
			PolicyVersion int      `json:"policy_version"`
			ImageIDs      []string `json:"image_ids"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &rr); err != nil {
		t.Fatal(err)
	}
	if !rr.Data.EffectiveJS || rr.Data.PolicyVersion != 1 {
		t.Fatalf("render-url 字段不对: %+v", rr.Data)
	}
	if !strings.HasPrefix(rr.Data.URL, "https://content.test/a/v1a?t=") || strings.Contains(rr.Data.URL, "evil.example") {
		t.Fatalf("URL 必须用配置 content_origin 拼: %q", rr.Data.URL)
	}
	if len(rr.Data.ImageIDs) != 1 || rr.Data.ImageIDs[0] != img.ID {
		t.Fatalf("image_ids = %v", rr.Data.ImageIDs)
	}
	u, _ := url.Parse(rr.Data.URL)
	token := u.Query().Get("t")

	// 别人的页面 render-url 404
	c, w = newCtrlContext(http.MethodGet, "/api/artifacts/other-u2/render-url", "", gin.Params{{Key: "id", Value: "other-u2"}})
	env.ah.RenderArtifactURL(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("越权 render-url 应 404: %d", w.Code)
	}

	// 内容端点：有效 token
	serve := func(id, tok string) *httptest.ResponseRecorder {
		c, w := newCtrlContext(http.MethodGet, "/a/"+id+"?t="+url.QueryEscape(tok), "", gin.Params{{Key: "id", Value: id}})
		env.ah.ServeContent(c)
		return w
	}
	w = serve("v1a", token)
	if w.Code != http.StatusOK {
		t.Fatalf("content: %d %s", w.Code, w.Body.String())
	}
	wantCSP := "sandbox allow-scripts; frame-ancestors https://web.test; " + htmlpolicy.CSPV1
	if got := w.Header().Get("Content-Security-Policy"); got != wantCSP {
		t.Fatalf("内容 CSP 不对:\ngot  %q\nwant %q", got, wantCSP)
	}
	if w.Header().Get("Permissions-Policy") != htmlpolicy.PermissionsPolicy {
		t.Fatalf("Permissions-Policy 不对: %q", w.Header().Get("Permissions-Policy"))
	}
	if w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Referrer-Policy") != "no-referrer" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("安全头不对: %v", w.Header())
	}
	if w.Header().Get("Set-Cookie") != "" || w.Header().Get("X-Frame-Options") != "" {
		t.Fatalf("不应设 Cookie / X-Frame-Options")
	}
	body := w.Body.String()
	for _, want := range []string{"window.__ok = 1;", `onclick="tap()"`, `onload="boot()"`, "data:image/", "body{box-sizing:border-box", "script-src &#39;unsafe-inline&#39;"} {
		if !strings.Contains(body, want) {
			t.Errorf("v1 内容应包含 %q", want)
		}
	}
	if strings.Contains(body, "image:"+img.ID) || strings.Contains(body, "script-src &#39;none&#39;") {
		t.Fatal("v1 内容不应残留 image: 引用或静态 CSP")
	}

	// token 校验矩阵：篡改 / 过期 / 绑定 artifact / 绑定 uid / 缺失
	tampered := token[:len(token)-1] + "A"
	if tampered == token {
		tampered = token[:len(token)-1] + "B"
	}
	for name, tok := range map[string]string{
		"tampered":  tampered,
		"expired":   env.ah.signRenderToken("u1", "v1a", time.Now().Add(-time.Second)),
		"other uid": env.ah.signRenderToken("u2", "v1a", time.Now().Add(time.Minute)),
		"empty":     "",
	} {
		if w := serve("v1a", tok); w.Code != http.StatusNotFound {
			t.Errorf("%s token 应 404，实际 %d", name, w.Code)
		}
	}
	// token 绑定 artifact id：用 v1a 的 token 访问 other-u2 的 id → 签名不匹配
	c2, w2 := newCtrlContext(http.MethodGet, "/a/other-u2?t="+url.QueryEscape(token), "", gin.Params{{Key: "id", Value: "other-u2"}})
	env.ah.ServeContent(c2)
	if w2.Code != http.StatusNotFound {
		t.Fatalf("token 绑定 artifact 应 404: %d", w2.Code)
	}
	// 签名 key 是进程内随机：另一个 handler 签的 token 不认
	env2 := &importEnv{cfg: env.cfg, repo: env.repo, images: env.images, refs: env.refs}
	env2.ah = NewArtifactHandler(env.cfg, env.repo, env.images, env.refs)
	if w := func() *httptest.ResponseRecorder {
		c, w := newCtrlContext(http.MethodGet, "/a/v1a?t="+url.QueryEscape(token), "", gin.Params{{Key: "id", Value: "v1a"}})
		env2.ah.ServeContent(c)
		return w
	}(); w.Code != http.StatusNotFound {
		t.Fatalf("跨进程/实例 token 不应通过: %d", w.Code)
	}

	// kill switch 关闭：即使 policy_version=1 也回静态（同一 token 仍有效，内容变静态）
	env.cfg.Artifact.AllowScripts = false
	w = serve("v1a", token)
	if w.Code != http.StatusOK {
		t.Fatalf("kill switch off content: %d", w.Code)
	}
	if got := w.Header().Get("Content-Security-Policy"); got != "sandbox; frame-ancestors https://web.test; "+htmlpolicy.CSPStatic {
		t.Fatalf("关闭后 CSP 不对: %q", got)
	}
	body = w.Body.String()
	if strings.Contains(body, "window.__ok") || strings.Contains(body, "onclick=") || strings.Contains(body, `onload="boot()"`) {
		t.Fatalf("kill switch 关闭应去 script/on*: %.400s", body)
	}
	if !strings.Contains(body, "script-src &#39;none&#39;") || !strings.Contains(body, "body{box-sizing:border-box") {
		t.Fatalf("关闭后应静态 CSP + 基线: %.300s", body)
	}
	// render-url 也反映 effective_js=false
	c, w = newCtrlContext(http.MethodGet, "/api/artifacts/v1a/render-url", "", gin.Params{{Key: "id", Value: "v1a"}})
	env.ah.RenderArtifactURL(c)
	rr = struct {
		Data struct {
			URL           string   `json:"url"`
			EffectiveJS   bool     `json:"effective_js"`
			PolicyVersion int      `json:"policy_version"`
			ImageIDs      []string `json:"image_ids"`
		} `json:"data"`
	}{}
	_ = json.Unmarshal(w.Body.Bytes(), &rr)
	if rr.Data.EffectiveJS {
		t.Fatal("kill switch 关闭后 effective_js 应为 false")
	}
}

func TestServeArtifactHTMLStaticVariantsAndETag(t *testing.T) {
	env := newImportEnv(t)
	env.cfg.Artifact.AllowScripts = true
	ctx := context.Background()
	img, err := env.images.Upload(ctx, "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, uniquePNG(t, 4))
	if err != nil {
		t.Fatal(err)
	}
	raw := `<html><head><title>T</title></head><body onload="boot()"><p onclick="tap()">正文</p><img src="image:` + img.ID + `"><script>window.__x=1;</script></body></html>`
	a, _ := seedCanonicalArtifact(t, env, "html1", "标题", raw)
	if err := env.refs.Sync(ctx, model.ImageOwnerArtifact, a.ID, []string{img.ID}); err != nil {
		t.Fatal(err)
	}
	get := func(path, inm string) *httptest.ResponseRecorder {
		c, w := newCtrlContext(http.MethodGet, path, "", gin.Params{{Key: "id", Value: "html1"}})
		if inm != "" {
			c.Request.Header.Set("If-None-Match", inm)
		}
		env.ah.ServeArtifactHTML(c)
		c.Writer.WriteHeaderNow()
		return w
	}

	// 无参数：canonical（含脚本），但响应头禁脚本
	w := get("/api/artifacts/html1/html", "")
	if w.Code != http.StatusOK {
		t.Fatalf("plain html: %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "window.__x=1;") {
		t.Fatal("无参数应返回 canonical 原文")
	}
	if got := w.Header().Get("Content-Security-Policy"); got != artifactCSP || !strings.Contains(got, "script-src 'none'") {
		t.Fatalf("html 出口响应头应禁脚本: %q", got)
	}
	if w.Header().Get("X-Artifact-Policy-Version") != "1" || w.Header().Get("X-Artifact-Effective-JS") != "1" || w.Header().Get("X-Artifact-Image-IDs") != img.ID {
		t.Fatalf("html 响应头元数据不对: %v", w.Header())
	}
	etagOn := w.Header().Get("ETag")
	if etagOn == "" {
		t.Fatal("缺 ETag")
	}
	if w304 := get("/api/artifacts/html1/html", etagOn); w304.Code != http.StatusNotModified {
		t.Fatalf("ETag 命中应 304: %d etag=%q", w304.Code, etagOn)
	}

	// inline=1 / static=1：永远无脚本静态变体
	for _, q := range []string{"?inline=1", "?static=1"} {
		ws := get("/api/artifacts/html1/html"+q, "")
		if ws.Code != http.StatusOK {
			t.Fatalf("%s status=%d", q, ws.Code)
		}
		s := ws.Body.String()
		if strings.Contains(s, "<script") || strings.Contains(s, "window.__x") || strings.Contains(s, "onclick=") || strings.Contains(s, "onload=") {
			t.Fatalf("%s 应去 script/on*: %.400s", q, s)
		}
		if !strings.Contains(s, "data:image/") || strings.Contains(s, "image:"+img.ID) {
			t.Fatalf("%s 应内联图片: %.200s", q, s)
		}
		if !strings.Contains(s, "script-src &#39;none&#39;") || !strings.Contains(s, "body{box-sizing:border-box") {
			t.Fatalf("%s 应静态 CSP+基线: %.200s", q, s)
		}
		if ws.Header().Get("Content-Security-Policy") != artifactCSP {
			t.Fatalf("%s header CSP 不对", q)
		}
		etagStatic := ws.Header().Get("ETag")
		if etagStatic == etagOn {
			t.Fatalf("%s ETag 应与 canonical 不同", q)
		}
		if w304 := get("/api/artifacts/html1/html"+q, etagStatic); w304.Code != http.StatusNotModified {
			t.Fatalf("%s ETag 304 失败: %d", q, w304.Code)
		}
	}

	// kill switch 翻转：canonical 正文不变但 ETag 变（客户端缓存必须失效）
	env.cfg.Artifact.AllowScripts = false
	w = get("/api/artifacts/html1/html", "")
	if w.Header().Get("ETag") == etagOn {
		t.Fatal("effective_js 变化应改变 ETag")
	}
	if w.Header().Get("X-Artifact-Effective-JS") != "0" {
		t.Fatalf("关闭后 X-Artifact-Effective-JS 应为 0: %q", w.Header().Get("X-Artifact-Effective-JS"))
	}
	etagOff := w.Header().Get("ETag")
	if w304 := get("/api/artifacts/html1/html", etagOn); w304.Code != http.StatusOK {
		t.Fatalf("旧 ETag 不应再命中 304: %d", w304.Code)
	}
	if w304 := get("/api/artifacts/html1/html", etagOff); w304.Code != http.StatusNotModified {
		t.Fatalf("新 ETag 应 304: %d", w304.Code)
	}

	// GetArtifact JSON 字段
	env.cfg.Artifact.AllowScripts = true
	c, wg := newCtrlContext(http.MethodGet, "/api/artifacts/html1", "", gin.Params{{Key: "id", Value: "html1"}})
	env.ah.GetArtifact(c)
	if wg.Code != http.StatusOK {
		t.Fatalf("GetArtifact: %d", wg.Code)
	}
	var gr struct {
		Data struct {
			HTML          string   `json:"html"`
			PolicyVersion int      `json:"policy_version"`
			EffectiveJS   bool     `json:"effective_js"`
			ImageIDs      []string `json:"image_ids"`
		} `json:"data"`
	}
	_ = json.Unmarshal(wg.Body.Bytes(), &gr)
	if gr.Data.PolicyVersion != 1 || !gr.Data.EffectiveJS || len(gr.Data.ImageIDs) != 1 || gr.Data.ImageIDs[0] != img.ID {
		t.Fatalf("GetArtifact 字段不对: %+v", gr.Data)
	}
	if !strings.Contains(gr.Data.HTML, "window.__x=1;") {
		t.Fatal("GetArtifact 默认应返回 canonical")
	}
	c, wg = newCtrlContext(http.MethodGet, "/api/artifacts/html1?inline=1", "", gin.Params{{Key: "id", Value: "html1"}})
	env.ah.GetArtifact(c)
	gr = struct {
		Data struct {
			HTML          string   `json:"html"`
			PolicyVersion int      `json:"policy_version"`
			EffectiveJS   bool     `json:"effective_js"`
			ImageIDs      []string `json:"image_ids"`
		} `json:"data"`
	}{}
	_ = json.Unmarshal(wg.Body.Bytes(), &gr)
	if strings.Contains(gr.Data.HTML, "<script") || !strings.Contains(gr.Data.HTML, "data:image/") {
		t.Fatalf("GetArtifact inline=1 应静态+内联图: %.300s", gr.Data.HTML)
	}

	// v0 老页：有旧 HTML，policy_version=0，effective_js 永远 false
	v0HTML := `<html><head><meta charset="utf-8"></head><body><p>老页</p></body></html>`
	if err := env.db.Create(&model.Artifact{ID: "v0a", UserID: "u1", ConversationID: "c1", Title: "老", Summary: "s", Tags: "旧", HTML: v0HTML, SourceHTML: v0HTML, PolicyVersion: 0}).Error; err != nil {
		t.Fatal(err)
	}
	c, wg = newCtrlContext(http.MethodGet, "/api/artifacts/v0a", "", gin.Params{{Key: "id", Value: "v0a"}})
	env.ah.GetArtifact(c)
	gr = struct {
		Data struct {
			HTML          string   `json:"html"`
			PolicyVersion int      `json:"policy_version"`
			EffectiveJS   bool     `json:"effective_js"`
			ImageIDs      []string `json:"image_ids"`
		} `json:"data"`
	}{}
	_ = json.Unmarshal(wg.Body.Bytes(), &gr)
	if gr.Data.PolicyVersion != 0 || gr.Data.EffectiveJS || gr.Data.HTML != v0HTML {
		t.Fatalf("v0 字段不对: %+v", gr.Data)
	}
	if gr.Data.ImageIDs == nil {
		t.Fatal("image_ids 应为空数组而非 null")
	}
}

func TestShareWrapperContentAndValidation(t *testing.T) {
	env := newImportEnv(t)
	env.cfg.Artifact.AllowScripts = true
	ctx := context.Background()
	owned, err := env.images.Upload(ctx, "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, uniquePNG(t, 5))
	if err != nil {
		t.Fatal(err)
	}
	other, err := env.images.Upload(ctx, "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, uniquePNG(t, 6))
	if err != nil {
		t.Fatal(err)
	}
	raw := `<html><head><title>分享页</title></head><body><p onclick="tap()">分享正文</p><img src="image:` + owned.ID + `"><img src="image:` + other.ID + `"><script>window.__share=1;</script></body></html>`
	a, _ := seedCanonicalArtifact(t, env, "share1", `标题"><img src=x onerror=alert(1)>`, raw)
	if err := env.refs.Sync(ctx, model.ImageOwnerArtifact, a.ID, []string{owned.ID}); err != nil {
		t.Fatal(err)
	}
	token := "share-token-1"
	if _, err := env.repo.SetShareToken(ctx, "u1", a.ID, token, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	// wrapper
	c, w := newCtrlContext(http.MethodGet, "/api/share/artifacts/"+token, "", gin.Params{{Key: "token", Value: token}})
	env.ah.ViewSharedArtifact(c)
	if w.Code != http.StatusOK {
		t.Fatalf("wrapper: %d %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if !strings.Contains(body, `name="viewport"`) {
		t.Fatal("wrapper 缺 viewport")
	}
	if strings.Contains(body, "<img src=x") || strings.Contains(body, "<script") {
		t.Fatalf("wrapper 不应残留未转义标题/脚本: %s", body)
	}
	if !strings.Contains(body, "&lt;img src=x onerror=alert(1)&gt;") && !strings.Contains(body, "&#34;&gt;&lt;img src=x onerror=alert(1)&gt;") {
		t.Fatalf("标题应被严格转义: %s", body)
	}
	if !strings.Contains(body, `sandbox="allow-scripts"`) || !strings.Contains(body, `referrerpolicy="no-referrer"`) {
		t.Fatalf("iframe 沙箱参数不对: %s", body)
	}
	if !strings.Contains(body, "https://content.test/s?t="+token) {
		t.Fatalf("iframe 应指向内容域 /s?t=token: %s", body)
	}
	wantWrapperCSP := "default-src 'none'; style-src 'unsafe-inline'; frame-src https://content.test; base-uri 'none'; form-action 'none'"
	if got := w.Header().Get("Content-Security-Policy"); got != wantWrapperCSP {
		t.Fatalf("wrapper CSP 不对: %q", got)
	}
	if w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Referrer-Policy") != "no-referrer" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("wrapper 安全头不对: %v", w.Header())
	}

	// 内容端点 /s：v1 可执行 + 只内联本页 owner ref 图片
	serveShare := func(tok string) *httptest.ResponseRecorder {
		c, w := newCtrlContext(http.MethodGet, "/s?t="+url.QueryEscape(tok), "", nil)
		env.ah.ServeSharedContent(c)
		return w
	}
	w = serveShare(token)
	if w.Code != http.StatusOK {
		t.Fatalf("/s: %d %s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Content-Security-Policy"); got != "sandbox allow-scripts; frame-ancestors https://web.test; "+htmlpolicy.CSPV1 {
		t.Fatalf("/s CSP 不对: %q", got)
	}
	sbody := w.Body.String()
	if !strings.Contains(sbody, "window.__share=1;") || !strings.Contains(sbody, "data:image/") || !strings.Contains(sbody, "body{box-sizing:border-box") {
		t.Fatalf("/s 正文不对: %.400s", sbody)
	}
	if strings.Contains(sbody, "image:"+owned.ID) {
		t.Fatal("本页 owner 图应内联为 data:")
	}
	if !strings.Contains(sbody, "image:"+other.ID) {
		t.Fatal("未 pin 的图不应被内联（应保持原引用/broken）")
	}
	// 无效 / 撤销 / 过期
	if w := serveShare("nope"); w.Code != http.StatusNotFound {
		t.Fatalf("坏分享 token 内容端点应 404: %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodGet, "/api/share/artifacts/nope", "", gin.Params{{Key: "token", Value: "nope"}})
	env.ah.ViewSharedArtifact(c)
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "分享链接无效") {
		t.Fatalf("坏 token wrapper 应 404 文案页: %d", w.Code)
	}
	if _, err := env.repo.ClearShareToken(ctx, "u1", a.ID); err != nil {
		t.Fatal(err)
	}
	if w := serveShare(token); w.Code != http.StatusNotFound {
		t.Fatalf("撤销后内容端点应 404: %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodGet, "/api/share/artifacts/"+token, "", gin.Params{{Key: "token", Value: token}})
	env.ah.ViewSharedArtifact(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("撤销后 wrapper 应 404: %d", w.Code)
	}
	// 过期
	if _, err := env.repo.SetShareToken(ctx, "u1", a.ID, token, time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if w := serveShare(token); w.Code != http.StatusNotFound {
		t.Fatalf("过期后内容端点应 404: %d", w.Code)
	}

	// 分享创建校验：v1 合规通过；v1 含 script src 拒绝；v0 含 script 拒绝；v0 干净通过
	if _, err := env.repo.ClearShareToken(ctx, "u1", a.ID); err != nil {
		t.Fatal(err)
	}
	c, w = newCtrlContext(http.MethodPost, "/api/artifacts/share1/share", "", gin.Params{{Key: "id", Value: "share1"}})
	env.ah.CreateArtifactShare(c)
	if w.Code != http.StatusOK {
		t.Fatalf("合规 v1 分享应成功: %d %s", w.Code, w.Body.String())
	}

	badV1 := `<html><body><script src="https://evil/x.js"></script></body></html>`
	if err := env.db.Create(&model.Artifact{ID: "bad-v1", UserID: "u1", ConversationID: "c", Title: "坏", Summary: "s", Tags: "t", HTML: badV1, PolicyVersion: 1}).Error; err != nil {
		t.Fatal(err)
	}
	c, w = newCtrlContext(http.MethodPost, "/api/artifacts/bad-v1/share", "", gin.Params{{Key: "id", Value: "bad-v1"}})
	env.ah.CreateArtifactShare(c)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "不合规") {
		t.Fatalf("不合规 v1 分享应拒绝: %d %s", w.Code, w.Body.String())
	}
	badV0 := `<html><body><script>evil()</script></body></html>`
	if err := env.db.Create(&model.Artifact{ID: "bad-v0", UserID: "u1", ConversationID: "c", Title: "坏", Summary: "s", Tags: "t", HTML: badV0, PolicyVersion: 0}).Error; err != nil {
		t.Fatal(err)
	}
	c, w = newCtrlContext(http.MethodPost, "/api/artifacts/bad-v0/share", "", gin.Params{{Key: "id", Value: "bad-v0"}})
	env.ah.CreateArtifactShare(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("v0 含 script 分享应拒绝: %d %s", w.Code, w.Body.String())
	}
	cleanV0 := `<html><body><p>老页静态</p></body></html>`
	if err := env.db.Create(&model.Artifact{ID: "ok-v0", UserID: "u1", ConversationID: "c", Title: "老", Summary: "s", Tags: "t", HTML: cleanV0, PolicyVersion: 0}).Error; err != nil {
		t.Fatal(err)
	}
	c, w = newCtrlContext(http.MethodPost, "/api/artifacts/ok-v0/share", "", gin.Params{{Key: "id", Value: "ok-v0"}})
	env.ah.CreateArtifactShare(c)
	if w.Code != http.StatusOK {
		t.Fatalf("干净 v0 分享应成功: %d %s", w.Code, w.Body.String())
	}
	var shareResp struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &shareResp)
	if shareResp.Data.Token == "" {
		t.Fatal("缺 token")
	}
	// v0 分享内容端点即使 allow_scripts=true 也静态
	w = serveShare(shareResp.Data.Token)
	if w.Code != http.StatusOK {
		t.Fatalf("v0 share content: %d", w.Code)
	}
	if got := w.Header().Get("Content-Security-Policy"); got != "sandbox; frame-ancestors https://web.test; "+htmlpolicy.CSPStatic {
		t.Fatalf("v0 分享内容应静态 CSP: %q", got)
	}
	if !strings.Contains(w.Body.String(), "老页静态") {
		t.Fatal("v0 内容丢失")
	}
}

// 内容端点 / 分享 / render-url 的失败分支（错误处理与 8MB 闸）
func TestContentEndpointErrorBranches(t *testing.T) {
	env := newImportEnv(t)
	env.cfg.Artifact.AllowScripts = true
	ctx := context.Background()
	img, err := env.images.Upload(ctx, "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, uniquePNG(t, 7))
	if err != nil {
		t.Fatal(err)
	}
	raw := `<p>内容</p><img src="image:` + img.ID + `">`
	a, _ := seedCanonicalArtifact(t, env, "err1", "错误页", raw)
	if err := env.refs.Sync(ctx, model.ImageOwnerArtifact, a.ID, []string{img.ID}); err != nil {
		t.Fatal(err)
	}
	// 页内图文件丢失 → 内容端点渲染失败 500
	if err := os.Remove(env.images.FilePath(img)); err != nil {
		t.Fatal(err)
	}
	tok := env.ah.signRenderToken("u1", "err1", time.Now().Add(time.Minute))
	c, w := newCtrlContext(http.MethodGet, "/a/err1?t="+url.QueryEscape(tok), "", gin.Params{{Key: "id", Value: "err1"}})
	env.ah.ServeContent(c)
	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "页面渲染失败") {
		t.Fatalf("图丢失渲染应 500: %d %s", w.Code, w.Body.String())
	}
	// render-url 正常但 /html?static=1 图片失败分支
	c, w = newCtrlContext(http.MethodGet, "/api/artifacts/err1?inline=1", "", gin.Params{{Key: "id", Value: "err1"}})
	env.ah.GetArtifact(c)
	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "页面图片读取失败") {
		t.Fatalf("GetArtifact inline 图丢失应 500: %d %s", w.Code, w.Body.String())
	}

	// token 形态非法分支（长度 / exp 非数字 / uid base64 坏但签名正确）
	for _, bad := range []string{"a.b", "x.y.z", "1." + "!!" + "." + env.ah.signRenderSig("1.!!", "err1")} {
		c, w := newCtrlContext(http.MethodGet, "/a/err1?t="+url.QueryEscape(bad), "", gin.Params{{Key: "id", Value: "err1"}})
		env.ah.ServeContent(c)
		if w.Code != http.StatusNotFound {
			t.Errorf("坏 token %q 应 404: %d", bad, w.Code)
		}
	}
	// 空分享 token wrapper → 404
	c, w = newCtrlContext(http.MethodGet, "/api/share/artifacts/", "", gin.Params{{Key: "token", Value: ""}})
	env.ah.ViewSharedArtifact(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("空 token wrapper 应 404: %d", w.Code)
	}

	// 超过 8MB 的输出上限：直接种一个超大的 v0 页面（绕过写入口），走 /s 分享内容端点
	env2 := newImportEnv(t)
	bigHTML := "<html><body><p>" + strings.Repeat("a", htmlpolicy.MaxInlineBytes+1024) + "</p></body></html>"
	if err := env2.db.Create(&model.Artifact{ID: "big1", UserID: "u1", ConversationID: "c", Title: "大", Summary: "s", Tags: "t", HTML: bigHTML, PolicyVersion: 0}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := env2.repo.SetShareToken(context.Background(), "u1", "big1", "bigtok", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	c, w = newCtrlContext(http.MethodGet, "/s?t=bigtok", "", nil)
	env2.ah.ServeSharedContent(c)
	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "页面太大") {
		t.Fatalf("超过 8MB 应 500 页面太大: %d %.100s", w.Code, w.Body.String())
	}

	// DB 故障：各个读/写分支都 500（不静默吞）
	env3 := newImportEnv(t)
	sqlDB, err := env3.db.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}
	check500 := func(name string, call func(*gin.Context)) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
		c.Set("user_id", "u1")
		call(c)
		if w.Code != http.StatusInternalServerError {
			t.Errorf("%s: DB 故障应 500，实际 %d %s", name, w.Code, w.Body.String())
		}
	}
	check500("ViewSharedArtifact db", func(c *gin.Context) {
		c.Params = gin.Params{{Key: "token", Value: "tok"}}
		env3.ah.ViewSharedArtifact(c)
	})
	check500("ServeSharedContent db", func(c *gin.Context) {
		c.Request = httptest.NewRequest(http.MethodGet, "/s?t=tok", nil)
		env3.ah.ServeSharedContent(c)
	})
	check500("RenderArtifactURL db", func(c *gin.Context) {
		c.Params = gin.Params{{Key: "id", Value: "a1"}}
		env3.ah.RenderArtifactURL(c)
	})
	check500("ServeContent db", func(c *gin.Context) {
		tok := env3.ah.signRenderToken("u1", "a1", time.Now().Add(time.Minute))
		c.Request = httptest.NewRequest(http.MethodGet, "/a/a1?t="+tok, nil)
		c.Params = gin.Params{{Key: "id", Value: "a1"}}
		env3.ah.ServeContent(c)
	})
	check500("CreateShare db", func(c *gin.Context) {
		c.Params = gin.Params{{Key: "id", Value: "a1"}}
		env3.ah.CreateArtifactShare(c)
	})
	check500("DeleteShare db", func(c *gin.Context) {
		c.Params = gin.Params{{Key: "id", Value: "a1"}}
		env3.ah.DeleteArtifactShare(c)
	})
	// 内容和 static 路径的 DB 故障
	check500("ServeArtifactHTML db", func(c *gin.Context) {
		c.Params = gin.Params{{Key: "id", Value: "a1"}}
		env3.ah.ServeArtifactHTML(c)
	})
	check500("GetArtifact db", func(c *gin.Context) {
		c.Params = gin.Params{{Key: "id", Value: "a1"}}
		env3.ah.GetArtifact(c)
	})
}
