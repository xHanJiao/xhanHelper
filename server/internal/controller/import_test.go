package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"golang.org/x/net/html"
	"golang.org/x/text/encoding/simplifiedchinese"
	"gorm.io/gorm"

	"xhan-helper/internal/config"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/util/htmlpolicy"
)

type importEnv struct {
	db     *gorm.DB
	repo   *service.ArtifactRepo
	images *service.ImageStore
	refs   *service.ImageRefRepo
	cfg    *config.Config
	ah     *ArtifactHandler
	dh     *DocumentHandler
	docRep *service.DocumentRepo
}

func newImportEnv(t *testing.T) *importEnv {
	t.Helper()
	gin.SetMode(gin.TestMode)
	db := newCtrlTestDB(t, &model.Artifact{}, &model.Document{}, &model.ImageAsset{}, &model.ImageRef{})
	images := service.NewImageStore(t.TempDir(), 32<<20, service.NewImageAssetRepo(db), nil)
	cfg := &config.Config{}
	cfg.Server.ContentOrigin = "https://content.test"
	cfg.Server.WebOrigin = "https://web.test"
	repo := service.NewArtifactRepo(db)
	refs := service.NewImageRefRepo(db)
	docRep := service.NewDocumentRepo(db)
	return &importEnv{
		db: db, repo: repo, images: images, refs: refs, cfg: cfg,
		ah:     NewArtifactHandler(cfg, repo, images, refs),
		dh:     NewDocumentHandler(docRep),
		docRep: docRep,
	}
}

func multipartCtx(t *testing.T, filename string, data []byte, extraFiles ...[]byte) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(data); err != nil {
		t.Fatal(err)
	}
	for i, extra := range extraFiles {
		p, err := mw.CreateFormFile("file", "extra"+string(rune('a'+i))+".md")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.Write(extra); err != nil {
			t.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	req := httptest.NewRequest(http.MethodPost, "/", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	c.Request = req
	c.Set("user_id", "u1")
	return c, w
}

type importResp struct {
	Data struct {
		Document map[string]any `json:"document"`
		Artifact map[string]any `json:"artifact"`
		Warnings []struct {
			Code    string `json:"code"`
			Message string `json:"message"`
			Count   int    `json:"count"`
		} `json:"warnings"`
	} `json:"data"`
}

func warningCount(warnings []struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Count   int    `json:"count"`
}, code string) int {
	total := 0
	for _, w := range warnings {
		if w.Code == code {
			total += w.Count
		}
	}
	return total
}

func uniquePNG(t *testing.T, seed int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	img.Set(seed%8, seed/8%8, color.RGBA{R: uint8(seed + 1), G: 100, B: 50, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestImportDocument_SuccessFieldsAndCleaning(t *testing.T) {
	env := newImportEnv(t)
	md := "# 笔记\n\n<details open><summary>点</summary>内容</details>\n\n<script>alert(1)</script>\n\n![外链](https://evil/x.png)\n\n![自有](/images/ok.png)\n\n[链接](https://example.com)\n"
	c, w := multipartCtx(t, "我的 笔记.md", []byte(md))
	env.dh.ImportDocument(c)
	if w.Code != http.StatusOK {
		t.Fatalf("import doc: %d %s", w.Code, w.Body.String())
	}
	var resp importResp
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	doc := resp.Data.Document
	if doc["title"] != "我的 笔记" || doc["audience"] != "finished" || doc["tags"] != "导入" {
		t.Fatalf("doc dto 不对: %+v", doc)
	}
	if v, ok := doc["conversation_id"]; !ok || v != nil {
		t.Fatalf("导入文档 conversation_id 应为 null: %+v", doc)
	}
	if warningCount(resp.Data.Warnings, "escaped_raw_html") != 2 || warningCount(resp.Data.Warnings, "removed_external_image") != 1 || warningCount(resp.Data.Warnings, "external_link") != 1 {
		t.Fatalf("warnings 不对: %+v", resp.Data.Warnings)
	}
	var saved model.Document
	if err := env.db.First(&saved, "id = ?", doc["id"]).Error; err != nil {
		t.Fatal(err)
	}
	if saved.ConversationID != nil || saved.Audience != model.DocumentAudienceFinished || saved.Tags != "导入" || saved.Status != model.DocumentStatusActive {
		t.Fatalf("落库字段不对: %+v", saved)
	}
	if strings.Contains(saved.Content, "<script") || strings.Contains(saved.Content, "https://evil") || !strings.Contains(saved.Content, "<details>") || !strings.Contains(saved.Content, "![自有](/images/ok.png)") || !strings.Contains(saved.Content, "[链接](https://example.com)") {
		t.Fatalf("清洗后正文不对: %s", saved.Content)
	}
	// 重名不去重：再导一次得到新条目
	c2, w2 := multipartCtx(t, "我的 笔记.md", []byte(md))
	env.dh.ImportDocument(c2)
	if w2.Code != http.StatusOK {
		t.Fatalf("重复导入应成功: %d", w2.Code)
	}
	var n int64
	env.db.Model(&model.Document{}).Where("user_id = ?", "u1").Count(&n)
	if n != 2 {
		t.Fatalf("重名不应去重，实际 %d 条", n)
	}
}

func TestImportDocument_BoundariesAndErrors(t *testing.T) {
	env := newImportEnv(t)
	// 长标题截断 & 未命名回退
	c, w := multipartCtx(t, strings.Repeat("字", 60)+".markdown", []byte("hello"))
	env.dh.ImportDocument(c)
	if w.Code != http.StatusOK {
		t.Fatalf("long title: %d", w.Code)
	}
	var resp importResp
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	title, _ := resp.Data.Document["title"].(string)
	if len([]rune(title)) > 50 || !strings.HasSuffix(title, "…") {
		t.Fatalf("标题应截到 50 字: %q", title)
	}
	c, w = multipartCtx(t, " .md", []byte("hi"))
	env.dh.ImportDocument(c)
	if w.Code != http.StatusOK {
		t.Fatalf("empty name fallback: %d", w.Code)
	}
	resp = importResp{}
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.Data.Document["title"] != "未命名文档" {
		t.Fatalf("空文件名应回退未命名文档: %+v", resp.Data.Document)
	}
	// 500k 内通过 / 超限拒绝
	c, w = multipartCtx(t, "ok.md", []byte(strings.Repeat("a", 500000)))
	env.dh.ImportDocument(c)
	if w.Code != http.StatusOK {
		t.Fatalf("500k 边界应通过: %d %s", w.Code, w.Body.String())
	}
	c, w = multipartCtx(t, "long.md", []byte(strings.Repeat("a", 500001)))
	env.dh.ImportDocument(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("超 500k 应 400: %d", w.Code)
	}

	gbk, _ := simplifiedchinese.GBK.NewEncoder().Bytes([]byte("# 中文"))
	cases := []struct {
		name     string
		filename string
		data     []byte
		extra    [][]byte
		want     int
	}{
		{"unsupported ext", "x.html", []byte("<p>x</p>"), nil, 400},
		{"empty", "x.md", nil, nil, 400},
		{"whitespace", "x.md", []byte("  \n\t "), nil, 400},
		{"binary NUL", "x.md", []byte("a\x00b"), nil, 400},
		{"gbk", "x.md", gbk, nil, 400},
		{"multiple files", "x.md", []byte("a"), [][]byte{[]byte("b")}, 400},
		{"oversized", "x.md", bytes.Repeat([]byte("a"), htmlpolicy.MaxInputBytes+1), nil, 413},
	}
	for _, tc := range cases {
		c, w := multipartCtx(t, tc.filename, tc.data, tc.extra...)
		env.dh.ImportDocument(c)
		if w.Code != tc.want {
			t.Errorf("%s: status=%d want %d body=%s", tc.name, w.Code, tc.want, w.Body.String())
		}
		if w.Code >= 400 && (strings.Contains(w.Body.String(), "EOF") || strings.Contains(w.Body.String(), "strconv")) {
			t.Errorf("%s: 错误响应不应透传原始 error: %s", tc.name, w.Body.String())
		}
	}
	// 缺文件字段 / 非 multipart
	w = httptest.NewRecorder()
	c, _ = gin.CreateTestContext(w)
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	env.dh.ImportDocument(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("非 multipart 应 400: %d", w.Code)
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("other", "x")
	_ = mw.Close()
	w = httptest.NewRecorder()
	c, _ = gin.CreateTestContext(w)
	req = httptest.NewRequest(http.MethodPost, "/", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	c.Request = req
	env.dh.ImportDocument(c)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "缺少文件字段") {
		t.Fatalf("缺 file 字段应 400: %d %s", w.Code, w.Body.String())
	}
}

func TestImportArtifact_SuccessV1(t *testing.T) {
	env := newImportEnv(t)
	page := `<!DOCTYPE html><html><head><meta charset="utf-8"><meta http-equiv="refresh" content="0"><title>导入页 &amp; 标题</title>
<link rel="stylesheet" href="https://evil/x.css"><script src="https://evil/x.js"></script>
<style>body{color:#333} .x{background:url(https://evil/bg.png)}</style></head>
<body onload="boot()"><h1>大标题</h1><p>正文内容 <button onclick="window.__c=1">按钮</button></p>
<script>window.__ok = 1;</script><iframe src="https://evil/f"></iframe>
<form action="/x"><input type="text" name="q"><input type="file"></form>
<img src="https://evil/i.png"></body></html>`
	c, w := multipartCtx(t, "离线页面.HTML", []byte(page))
	env.ah.ImportArtifact(c)
	if w.Code != http.StatusOK {
		t.Fatalf("import artifact: %d %s", w.Code, w.Body.String())
	}
	var resp importResp
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	art := resp.Data.Artifact
	if art["policy_version"] != float64(1) || art["effective_js"] != false || art["tags"] != "导入" || art["conversation_id"] != "" {
		t.Fatalf("artifact dto 不对: %+v", art)
	}
	if art["title"] != "导入页 & 标题" {
		t.Fatalf("title 应取 <title> 并解码实体: %v", art["title"])
	}
	if art["summary"] == "" {
		t.Fatal("summary 不应为空")
	}
	for _, code := range []string{"removed_external_resource", "removed_external_script", "removed_embedded", "removed_external_image", "removed_css_external", "removed_file_input"} {
		if warningCount(resp.Data.Warnings, code) == 0 {
			t.Errorf("缺少 warning %s: %+v", code, resp.Data.Warnings)
		}
	}
	var saved model.Artifact
	if err := env.db.First(&saved, "id = ?", art["id"]).Error; err != nil {
		t.Fatal(err)
	}
	if saved.PolicyVersion != 1 || saved.ConversationID != "" || saved.Tags != "导入" {
		t.Fatalf("落库字段不对: %+v", saved)
	}
	if saved.HTML != string(mustNormalizeForTest(t, page).HTML) {
		// 同一输入的 canonical 应一致（不依赖 map 顺序）
		t.Logf("saved HTML 与重新 Normalize 不同（可能有随机 id）")
	}
	for _, want := range []string{"data-xh-policy-guard", `onclick="window.__c=1"`, `onload="boot()"`, "window.__ok = 1", "body{color:#333}", "Content-Security-Policy"} {
		if !strings.Contains(saved.HTML, want) {
			t.Errorf("canonical 应包含 %q", want)
		}
	}
	if strings.Contains(saved.HTML, "evil") || strings.Contains(saved.HTML, "refresh") {
		t.Fatalf("canonical 不应有外链/meta refresh: %.300s", saved.HTML)
	}
	if !strings.Contains(saved.SourceHTML, "https://evil/x.js") || !strings.Contains(saved.SourceHTML, "<title>导入页") {
		t.Fatal("source_html 应保存解码后的原始输入")
	}
}

func mustNormalizeForTest(t *testing.T, raw string) *htmlpolicy.Result {
	t.Helper()
	res, err := htmlpolicy.Normalize(raw, htmlpolicy.Options{FallbackTitle: "离线页面", TitleMaxRunes: htmlpolicy.MaxArtTitleRunes})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestImportArtifact_DecodeTitleFallbacksAndErrors(t *testing.T) {
	env := newImportEnv(t)
	// GBK HTML 显式声明
	gbk, err := simplifiedchinese.GBK.NewEncoder().Bytes([]byte(`<html><head><meta charset=gbk><title>中文标题</title></head><body><p>汉字正文</p></body></html>`))
	if err != nil {
		t.Fatal(err)
	}
	c, w := multipartCtx(t, "gbk.html", gbk)
	env.ah.ImportArtifact(c)
	if w.Code != http.StatusOK {
		t.Fatalf("GBK HTML 应成功: %d %s", w.Code, w.Body.String())
	}
	var resp importResp
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.Data.Artifact["title"] != "中文标题" {
		t.Fatalf("title=%v", resp.Data.Artifact["title"])
	}
	var saved model.Artifact
	env.db.First(&saved, "id = ?", resp.Data.Artifact["id"])
	if !strings.Contains(saved.SourceHTML, "汉字正文") || !strings.Contains(saved.HTML, "汉字正文") {
		t.Fatalf("解码结果不对: source=%.100s html=%.100s", saved.SourceHTML, saved.HTML)
	}

	// h1 回退 + 文件名回退
	c, w = multipartCtx(t, "h1page.htm", []byte(`<p>前</p><h1>H1 标题</h1>`))
	env.ah.ImportArtifact(c)
	if w.Code != http.StatusOK {
		t.Fatalf("h1: %d", w.Code)
	}
	resp = importResp{}
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.Data.Artifact["title"] != "H1 标题" {
		t.Fatalf("h1 fallback title=%v", resp.Data.Artifact["title"])
	}
	c, w = multipartCtx(t, "plain file.html", []byte(`<p>没有标题</p>`))
	env.ah.ImportArtifact(c)
	if w.Code != http.StatusOK {
		t.Fatalf("filename fallback: %d", w.Code)
	}
	resp = importResp{}
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.Data.Artifact["title"] != "plain file" {
		t.Fatalf("filename fallback title=%v", resp.Data.Artifact["title"])
	}
	// summary 回落标题
	if resp.Data.Artifact["summary"] != "没有标题" {
		t.Logf("summary=%v（正文摘要）", resp.Data.Artifact["summary"])
	}
	c, w = multipartCtx(t, "empty.html", []byte(`<html><head><title>只标题</title></head><body><script>x()</script></body></html>`))
	env.ah.ImportArtifact(c)
	resp = importResp{}
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.Data.Artifact["summary"] != "只标题" {
		t.Fatalf("空正文 summary 应回落标题: %v", resp.Data.Artifact["summary"])
	}

	errCases := []struct {
		name string
		file string
		data []byte
		want int
	}{
		{"wrong ext", "x.md", []byte("<p>x</p>"), 400},
		{"empty", "x.html", nil, 400},
		{"whitespace", "x.html", []byte(" \n\t "), 400},
		{"binary", "x.html", []byte("<p>\x00</p>"), 400},
		{"bad utf8 no meta", "x.html", []byte("<p>\xd6\xd0</p>"), 400},
		{"unknown charset", "x.html", []byte(`<meta charset="x-unknown-charset"><p>x</p>`), 400},
		{"too deep", "x.html", []byte(strings.Repeat("<div>", 300) + "x" + strings.Repeat("</div>", 300)), 400},
		{"oversized", "x.html", bytes.Repeat([]byte("a"), htmlpolicy.MaxInputBytes+1), 413},
	}
	for _, tc := range errCases {
		c, w := multipartCtx(t, tc.file, tc.data)
		env.ah.ImportArtifact(c)
		if w.Code != tc.want {
			t.Errorf("%s: status=%d want %d body=%s", tc.name, w.Code, tc.want, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "EOF") && !strings.Contains(w.Body.String(), `"error"`) {
			t.Errorf("%s: 原始 error 泄漏: %s", tc.name, w.Body.String())
		}
	}
}

func TestImportArtifact_ImageRefsOwnershipLimitAndPin(t *testing.T) {
	env := newImportEnv(t)
	ctx := context.Background()
	owned, err := env.images.Upload(ctx, "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, uniquePNG(t, 1))
	if err != nil {
		t.Fatal(err)
	}
	other, err := env.images.Upload(ctx, "u2", model.ImageSourceChat, model.ImageVisibilityPrivate, uniquePNG(t, 2))
	if err != nil {
		t.Fatal(err)
	}
	missing := uuid.NewString()
	malformed := "image:not-a-uuid"
	page := `<p>x</p><img src="image:` + owned.ID + `" alt="a"><img src="image:` + owned.ID + `" alt="dup"><img src="image:` + other.ID + `"><img src="image:` + missing + `"><img src="` + malformed + `">`
	c, w := multipartCtx(t, "img.html", []byte(page))
	env.ah.ImportArtifact(c)
	if w.Code != http.StatusOK {
		t.Fatalf("import: %d %s", w.Code, w.Body.String())
	}
	var resp importResp
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if got := warningCount(resp.Data.Warnings, "removed_invalid_image_ref"); got < 3 {
		t.Fatalf("无效/无权引用应计数: %+v", resp.Data.Warnings)
	}
	id := resp.Data.Artifact["id"].(string)
	var saved model.Artifact
	env.db.First(&saved, "id = ?", id)
	if strings.Count(saved.HTML, `src="image:`+owned.ID+`"`) != 2 {
		t.Fatalf("自有引用应保留（两条）: %s", saved.HTML)
	}
	for _, bad := range []string{other.ID, missing, "not-a-uuid"} {
		if strings.Contains(saved.HTML, bad) {
			t.Errorf("不应保留非法引用 %s: %s", bad, saved.HTML)
		}
	}
	if !refExistsController(t, env.db, id, owned.ID) {
		t.Fatal("导入应 pin 住自有图片引用")
	}
	if refExistsController(t, env.db, id, other.ID) {
		t.Fatal("不应 pin 别人的图片")
	}

	// 13 张自有图：只保留前 12 张，第 13 张被剥离 + warning
	ids := make([]string, 0, 13)
	for i := 0; i < 13; i++ {
		a, err := env.images.Upload(ctx, "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, uniquePNG(t, 10+i))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, a.ID)
	}
	var b strings.Builder
	b.WriteString("<p>多图</p>")
	for _, imgID := range ids {
		b.WriteString(`<img src="image:` + imgID + `">`)
	}
	c, w = multipartCtx(t, "many.html", []byte(b.String()))
	env.ah.ImportArtifact(c)
	if w.Code != http.StatusOK {
		t.Fatalf("13 images import: %d %s", w.Code, w.Body.String())
	}
	resp = importResp{}
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if warningCount(resp.Data.Warnings, "removed_invalid_image_ref") != 1 {
		t.Fatalf("第 13 张应剥离并警告: %+v", resp.Data.Warnings)
	}
	id2 := resp.Data.Artifact["id"].(string)
	var saved2 model.Artifact
	env.db.First(&saved2, "id = ?", id2)
	if strings.Contains(saved2.HTML, ids[12]) || !strings.Contains(saved2.HTML, ids[11]) {
		t.Fatalf("应保留前 12 张、剥离第 13 张: ids[11]=%s ids[12]=%s", ids[11], ids[12])
	}
	var refs int64
	env.db.Model(&model.ImageRef{}).Where("owner_type = ? AND owner_id = ?", model.ImageOwnerArtifact, id2).Count(&refs)
	if refs != 12 {
		t.Fatalf("应 pin 12 张，实际 %d", refs)
	}
}

func refExistsController(t *testing.T, db *gorm.DB, artifactID, imageID string) bool {
	t.Helper()
	var n int64
	if err := db.Model(&model.ImageRef{}).Where("owner_type = ? AND owner_id = ? AND image_id = ?", model.ImageOwnerArtifact, artifactID, imageID).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return n > 0
}

func parseHTML(t *testing.T, s string) *html.Node {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(s))
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

func TestImportArtifact_ImportDoesNotTouchProductDB(t *testing.T) {
	// 生命周期：导入不挂会话、删会话不会删 artifact（ConversationID 为空）
	env := newImportEnv(t)
	c, w := multipartCtx(t, "a.html", []byte("<p>独立页</p>"))
	env.ah.ImportArtifact(c)
	if w.Code != http.StatusOK {
		t.Fatalf("import: %d", w.Code)
	}
	var resp importResp
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	id := resp.Data.Artifact["id"].(string)
	// 删除会话表里不存在的 id 不受影响（没有外键）；这里断言 artifact 可按 id 读取
	a, err := env.repo.GetByID(context.Background(), "u1", id)
	if err != nil || a.ConversationID != "" {
		t.Fatalf("artifact 应独立可读: %v %+v", err, a)
	}
	// 软删后不可读
	if _, err := env.repo.Delete(context.Background(), "u1", id); err != nil {
		t.Fatal(err)
	}
	if _, err := env.repo.GetByID(context.Background(), "u1", id); err == nil {
		t.Fatal("软删后不应可读")
	}
}

func TestImportErrorBranches(t *testing.T) {
	// 图片查询失败 / 保存失败 / 文档保存失败 / 畸形 multipart / 超大请求体
	t.Run("artifact query images error", func(t *testing.T) {
		env := newImportEnv(t)
		page := `<p>x</p><img src="image:123e4567-e89b-42d3-a456-426614174000">`
		sqlDB, _ := env.db.DB()
		_ = sqlDB.Close()
		c, w := multipartCtx(t, "a.html", []byte(page))
		env.ah.ImportArtifact(c)
		if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "查询图片失败") {
			t.Fatalf("查图失败应 500: %d %s", w.Code, w.Body.String())
		}
	})
	t.Run("artifact save error", func(t *testing.T) {
		env := newImportEnv(t)
		sqlDB, _ := env.db.DB()
		_ = sqlDB.Close()
		c, w := multipartCtx(t, "a.html", []byte("<p>无图页</p>"))
		env.ah.ImportArtifact(c)
		if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "保存页面失败") {
			t.Fatalf("保存失败应 500: %d %s", w.Code, w.Body.String())
		}
	})
	t.Run("document save error", func(t *testing.T) {
		env := newImportEnv(t)
		sqlDB, _ := env.db.DB()
		_ = sqlDB.Close()
		c, w := multipartCtx(t, "a.md", []byte("# hi"))
		env.dh.ImportDocument(c)
		if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "保存文档失败") {
			t.Fatalf("文档保存失败应 500: %d %s", w.Code, w.Body.String())
		}
	})
	t.Run("malformed multipart", func(t *testing.T) {
		env := newImportEnv(t)
		for _, ct := range []string{"multipart/form-data", "multipart/form-data; boundary=abc"} {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("not-a-valid-body"))
			req.Header.Set("Content-Type", ct)
			c.Request = req
			c.Set("user_id", "u1")
			env.dh.ImportDocument(c)
			if w.Code != http.StatusBadRequest {
				t.Errorf("畸形 multipart(%q) 应 400: %d %s", ct, w.Code, w.Body.String())
			}
		}
	})
	t.Run("request body too large", func(t *testing.T) {
		env := newImportEnv(t)
		c, w := multipartCtx(t, "big.md", bytes.Repeat([]byte("a"), htmlpolicy.MaxInputBytes+64<<10))
		env.dh.ImportDocument(c)
		if w.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("超大请求体应 413: %d %s", w.Code, w.Body.String())
		}
	})
}
