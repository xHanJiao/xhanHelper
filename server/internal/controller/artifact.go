package controller

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"

	"go.uber.org/zap"
	"xhan-helper/internal/config"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/util/htmlpolicy"
	"xhan-helper/internal/view"
)

// maxBatchDelete — 单次批量删除上限。灵阅一页 30 条，100 足够，同时挡住"误传整表"。
const maxBatchDelete = 100

// renderTokenTTL — render-url 短时 token 有效期（设计 D11：60s）。
const renderTokenTTL = 60 * time.Second

// artifactBaselineCSS — 灵阅版式基线。不进库：内容端点 / 静态变体渲染时填进 <style id="xh-baseline"> 占位，
// 与 Swift 客户端 injectingBaseline 的 CSS 保持一致（改基线对 v1 全量回溯）。
const artifactBaselineCSS = `html,body{margin:0;padding:0;background:#fff}
html{min-height:100%}
body{box-sizing:border-box;min-height:100vh;padding:24px 20px;line-height:1.6;font-size:16px;font-family:-apple-system,"PingFang SC",sans-serif;overflow-x:hidden;word-break:break-word;-webkit-font-smoothing:antialiased}
body > *{max-width:min(760px,100%);margin-left:auto;margin-right:auto}
img{max-width:100%;height:auto}
table{max-width:100%;border-collapse:collapse}
pre,code{white-space:pre-wrap;word-break:break-word}`

// ArtifactHandler — HTML 产物的唯一正文出口。
type ArtifactHandler struct {
	cfg    *config.Config
	repo   *service.ArtifactRepo
	images *service.ImageStore
	refs   *service.ImageRefRepo
	// renderKey — 进程内随机 HMAC key（重启即失效）；render-url 短时 token 签发/校验。
	renderKey []byte
}

func NewArtifactHandler(cfg *config.Config, repo *service.ArtifactRepo, images *service.ImageStore, refs *service.ImageRefRepo) *ArtifactHandler {
	if cfg == nil {
		panic("artifact handler: nil config (wiring bug)")
	}
	if repo == nil {
		panic("artifact handler: nil repo (wiring bug)")
	}
	if images == nil {
		panic("artifact handler: nil image store (wiring bug)")
	}
	if refs == nil {
		panic("artifact handler: nil image ref repo (wiring bug)")
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		panic("artifact handler: generate render key: " + err.Error())
	}
	return &ArtifactHandler{cfg: cfg, repo: repo, images: images, refs: refs, renderKey: key}
}

func (h *ArtifactHandler) effectiveJS(policyVersion int) bool {
	return h.cfg.Artifact.EffectiveJS(policyVersion)
}

func (h *ArtifactHandler) imageIDsOf(page string) []string {
	ids := htmlpolicy.CollectImageRefs(page)
	if ids == nil {
		ids = []string{}
	}
	return ids
}

// GetArtifact GET /api/artifacts/:id — 返回单条（含正文，JSON）。
// inline=1 / static=1 返回无脚本静态变体（旧客户端下载/PDF）；正文为静态清洗 + 内联图片。
func (h *ArtifactHandler) GetArtifact(c *gin.Context) {
	userID := c.GetString("user_id")
	a, err := h.repo.GetByID(c.Request.Context(), userID, c.Param("id"))
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			view.JSONError(c, http.StatusNotFound, "artifact not found")
			return
		}
		logging.L().Error(fmt.Sprintf("[artifact] GetArtifact id=%s user=%s", c.Param("id"), userID), zap.Error(err))
		view.JSONError(c, http.StatusInternalServerError, "query artifact failed")
		return
	}
	htmlOut := a.HTML
	if c.Query("inline") == "1" || c.Query("static") == "1" {
		htmlOut, err = h.renderStatic(c.Request.Context(), userID, a.HTML)
		if err != nil {
			logging.L().Error(fmt.Sprintf("[artifact] GetArtifact static id=%s user=%s", c.Param("id"), userID), zap.Error(err))
			view.JSONError(c, http.StatusInternalServerError, "页面图片读取失败")
			return
		}
	}
	view.JSONOK(c, gin.H{
		"id":             a.ID,
		"title":          a.Title,
		"summary":        a.Summary,
		"tags":           a.Tags,
		"html":           htmlOut,
		"policy_version": a.PolicyVersion,
		"effective_js":   h.effectiveJS(a.PolicyVersion),
		"image_ids":      h.imageIDsOf(a.HTML),
		"created_at":     a.CreatedAt,
	})
}

// artifactCSP — 裸 HTML / 静态出口的响应头 CSP：sandbox 不透明源 + 无脚本。
const artifactCSP = "sandbox; " + htmlpolicy.CSPStatic

// renderStatic — 下载 / PDF / inline=1 / static=1：无脚本静态变体（去 script/on* + 填基线 + 内联图片 + 静态 CSP）。
func (h *ArtifactHandler) renderStatic(ctx context.Context, userID, page string) (string, error) {
	out, err := htmlpolicy.RenderStatic(page, artifactBaselineCSS, func(id string) (string, error) {
		if _, err := uuid.Parse(id); err != nil {
			return "", nil
		}
		return h.images.DataURI(ctx, userID, id)
	})
	if err != nil {
		return "", err
	}
	if len(out) > htmlpolicy.MaxInlineBytes {
		return "", fmt.Errorf("页面内联图片后太大（%d 字节，上限 %d）", len(out), htmlpolicy.MaxInlineBytes)
	}
	return out, nil
}

// writeHTML — 直接写字符串，避免 c.Data 把整页再复制一份（8MB 级）。
// 写失败（客户端断开）只记日志：响应已经发出去了，没有能补救的动作。
func writeHTML(c *gin.Context, html string) {
	c.Header("Content-Type", "text/html; charset=utf-8")
	c.Header("Content-Length", strconv.Itoa(len(html)))
	c.Status(http.StatusOK)
	if _, err := c.Writer.WriteString(html); err != nil {
		logging.L().Warn(fmt.Sprintf("[artifact] write html bytes=%d", len(html)), zap.Error(err))
	}
}

// ServeArtifactHTML GET /api/artifacts/:id/html — 裸 HTML 出口，给客户端正文缓存用。
//
// 无参数：返回入库的 canonical / v0 HTML（客户端按 effective_js 决定是否开 JS；响应头禁脚本）。
// inline=1 / static=1：永远返回无脚本静态变体（旧客户端下载/PDF / 新端静态导出）。
// ETag 纳入 effective_js（kill switch 翻转后缓存失效）与 static 变体。
func (h *ArtifactHandler) ServeArtifactHTML(c *gin.Context) {
	userID := c.GetString("user_id")
	id := c.Param("id")
	a, err := h.repo.GetHTML(c.Request.Context(), userID, id)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			view.JSONError(c, http.StatusNotFound, "artifact not found")
			return
		}
		logging.L().Error(fmt.Sprintf("[artifact] ServeHTML id=%s user=%s", id, userID), zap.Error(err))
		view.JSONError(c, http.StatusInternalServerError, "query artifact failed")
		return
	}
	effective := h.effectiveJS(a.PolicyVersion)
	static := c.Query("inline") == "1" || c.Query("static") == "1"
	htmlOut := a.HTML
	if static {
		htmlOut, err = h.renderStatic(c.Request.Context(), userID, a.HTML)
		if err != nil {
			logging.L().Error(fmt.Sprintf("[artifact] ServeHTML static id=%s user=%s", id, userID), zap.Error(err))
			view.JSONError(c, http.StatusInternalServerError, "页面图片读取失败")
			return
		}
	}

	etag := artifactETag(htmlOut + "\x00js=" + strconv.FormatBool(effective) + "\x00static=" + strconv.FormatBool(static))
	c.Header("ETag", etag)
	c.Header("X-Artifact-Policy-Version", strconv.Itoa(a.PolicyVersion))
	if effective {
		c.Header("X-Artifact-Effective-JS", "1")
	} else {
		c.Header("X-Artifact-Effective-JS", "0")
	}
	c.Header("X-Artifact-Image-IDs", strings.Join(h.imageIDsOf(a.HTML), ","))
	c.Header("Cache-Control", "private, no-store")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Referrer-Policy", "no-referrer")
	c.Header("Content-Security-Policy", artifactCSP)
	if etagMatches(c.GetHeader("If-None-Match"), etag) {
		c.Status(http.StatusNotModified)
		return
	}
	writeHTML(c, htmlOut)
}

// artifactETag — 正文哈希。artifacts 会原地覆盖（改版不换 id），所以不能用 id 当版本。
func artifactETag(html string) string {
	sum := sha256.Sum256([]byte(html))
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}

// etagMatches — 按 RFC 的列表形式逐项比较（`"a", W/"b"`），不做子串匹配：
// 误判 304 会让客户端一直停在旧页。If-None-Match 用弱比较，所以去掉 W/ 前缀再比。
func etagMatches(header, etag string) bool {
	if header == "*" {
		return true
	}
	for _, part := range strings.Split(header, ",") {
		candidate := strings.TrimSpace(part)
		if strings.TrimPrefix(candidate, "W/") == etag {
			return true
		}
	}
	return false
}

// ListArtifacts GET /api/artifacts?limit=30&offset=0&tags=a,b&keyword= — 灵阅列表（按时间倒序，不含正文）。
func (h *ArtifactHandler) ListArtifacts(c *gin.Context) {
	userID := c.GetString("user_id")
	limit := 30
	if raw := c.Query("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 || n > 100 {
			view.JSONError(c, http.StatusBadRequest, "invalid limit")
			return
		}
		limit = n
	}
	offset := 0
	if raw := c.Query("offset"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			view.JSONError(c, http.StatusBadRequest, "invalid offset")
			return
		}
		offset = n
	}
	tags := parseTagQuery(c.Query("tags"))
	if len(tags) > 10 {
		view.JSONError(c, http.StatusBadRequest, "too many tags")
		return
	}

	items, total, err := h.repo.ListByTags(c.Request.Context(), userID, tags, strings.TrimSpace(c.Query("keyword")), limit, offset)
	if err != nil {
		logging.L().Error(fmt.Sprintf("[artifact] ListArtifacts user=%s", userID), zap.Error(err))
		view.JSONError(c, http.StatusInternalServerError, "query artifacts failed")
		return
	}
	view.JSONOK(c, gin.H{"items": items, "total": total})
}

// parseTagQuery — 逗号分隔的标签参数 → 去空去重的切片。
func parseTagQuery(raw string) []string {
	seen := make(map[string]bool)
	out := make([]string, 0, 4)
	for _, t := range strings.Split(raw, ",") {
		t = strings.TrimSpace(t)
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, t)
	}
	return out
}

// ListArtifactTags GET /api/artifacts/tags — 词云用的标签频次 + 共现边（与文档 /documents/tags 同构）。
func (h *ArtifactHandler) ListArtifactTags(c *gin.Context) {
	userID := c.GetString("user_id")
	tags, edges, err := h.repo.TagGraph(c.Request.Context(), userID)
	if err != nil {
		logging.L().Error(fmt.Sprintf("[artifact] ListArtifactTags user=%s", userID), zap.Error(err))
		view.JSONError(c, http.StatusInternalServerError, "query artifact tags failed")
		return
	}
	if tags == nil {
		tags = []service.TagCount{}
	}
	if edges == nil {
		edges = []service.TagEdge{}
	}
	view.JSONOK(c, gin.H{"tags": tags, "edges": edges})
}

// DeleteArtifact DELETE /api/artifacts/:id — 软删（无回收站，见 design §9.7）。
func (h *ArtifactHandler) DeleteArtifact(c *gin.Context) {
	userID := c.GetString("user_id")
	id := c.Param("id")
	rows, err := h.repo.Delete(c.Request.Context(), userID, id)
	if err != nil {
		logging.L().Error(fmt.Sprintf("[artifact] DeleteArtifact id=%s user=%s", id, userID), zap.Error(err))
		view.JSONError(c, http.StatusInternalServerError, "delete artifact failed")
		return
	}
	if rows == 0 {
		view.JSONError(c, http.StatusNotFound, "artifact not found")
		return
	}
	if err := h.refs.Unpin(c.Request.Context(), model.ImageOwnerArtifact, []string{id}); err != nil {
		logging.L().Warn(fmt.Sprintf("[artifact] DeleteArtifact unpin id=%s", id), zap.Error(err))
	}
	view.JSONOK(c, gin.H{"deleted": true})
}

// BatchDeleteArtifacts POST /api/artifacts/batch-delete — 灵阅多选删除（软删）。
func (h *ArtifactHandler) BatchDeleteArtifacts(c *gin.Context) {
	userID := c.GetString("user_id")
	var req struct {
		IDs []string `json:"ids"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		view.JSONError(c, http.StatusBadRequest, "invalid body")
		return
	}
	seen := make(map[string]struct{}, len(req.IDs))
	ids := make([]string, 0, len(req.IDs))
	for _, id := range req.IDs {
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		view.JSONError(c, http.StatusBadRequest, "ids is empty")
		return
	}
	if len(ids) > maxBatchDelete {
		view.JSONError(c, http.StatusBadRequest, "too many ids")
		return
	}
	owned, err := h.repo.ExistingIDs(c.Request.Context(), userID, ids)
	if err != nil {
		logging.L().Error(fmt.Sprintf("[artifact] BatchDelete existing user=%s", userID), zap.Error(err))
		view.JSONError(c, http.StatusInternalServerError, "delete artifacts failed")
		return
	}
	rows, err := h.repo.DeleteMany(c.Request.Context(), userID, owned)
	if err != nil {
		logging.L().Error(fmt.Sprintf("[artifact] BatchDelete user=%s n=%d", userID, len(ids)), zap.Error(err))
		view.JSONError(c, http.StatusInternalServerError, "delete artifacts failed")
		return
	}
	if err := h.refs.Unpin(c.Request.Context(), model.ImageOwnerArtifact, owned); err != nil {
		logging.L().Warn(fmt.Sprintf("[artifact] BatchDelete unpin user=%s n=%d", userID, len(owned)), zap.Error(err))
	}
	view.JSONOK(c, gin.H{"deleted": rows})
}

// CreateArtifactShare POST /api/artifacts/:id/share — 生成或复用分享 token（幂等）。
// 分享前按页面版本校验不变量（v1 canonical / v0 老静态页），不合规拒绝。
func (h *ArtifactHandler) CreateArtifactShare(c *gin.Context) {
	userID := c.GetString("user_id")
	id := c.Param("id")

	a, err := h.repo.GetHTML(c.Request.Context(), userID, id)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			view.JSONError(c, http.StatusNotFound, "artifact not found")
			return
		}
		logging.L().Error(fmt.Sprintf("[artifact] CreateShare load id=%s user=%s", id, userID), zap.Error(err))
		view.JSONError(c, http.StatusInternalServerError, "query artifact failed")
		return
	}
	if err := htmlpolicy.ValidateForPolicy(a.HTML, htmlpolicy.PolicyVersion(a.PolicyVersion)); err != nil {
		logging.L().Warn(fmt.Sprintf("[artifact] CreateShare validate id=%s user=%s pv=%d", id, userID, a.PolicyVersion), zap.Error(err))
		view.JSONError(c, http.StatusBadRequest, "页面内容不合规，无法分享")
		return
	}

	token, expiresAt, err := h.repo.GetShareState(c.Request.Context(), userID, id)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			view.JSONError(c, http.StatusNotFound, "artifact not found")
			return
		}
		logging.L().Error(fmt.Sprintf("[artifact] CreateShare get id=%s user=%s", id, userID), zap.Error(err))
		view.JSONError(c, http.StatusInternalServerError, "query artifact failed")
		return
	}
	if token == "" || service.ShareTokenExpired(expiresAt, time.Now()) {
		token = uuid.NewString()
		rows, err := h.repo.SetShareToken(c.Request.Context(), userID, id, token, time.Now().Add(service.ShareTokenTTL))
		if err != nil {
			logging.L().Error(fmt.Sprintf("[artifact] CreateShare set id=%s user=%s", id, userID), zap.Error(err))
			view.JSONError(c, http.StatusInternalServerError, "share artifact failed")
			return
		}
		if rows == 0 {
			view.JSONError(c, http.StatusNotFound, "artifact not found")
			return
		}
	}
	view.JSONOK(c, gin.H{"token": token, "url": "/api/share/artifacts/" + token})
}

// DeleteArtifactShare DELETE /api/artifacts/:id/share — 撤销分享，旧链接立即 404。
func (h *ArtifactHandler) DeleteArtifactShare(c *gin.Context) {
	userID := c.GetString("user_id")
	id := c.Param("id")

	token, _, err := h.repo.GetShareState(c.Request.Context(), userID, id)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			view.JSONError(c, http.StatusNotFound, "artifact not found")
			return
		}
		logging.L().Error(fmt.Sprintf("[artifact] RevokeShare get id=%s user=%s", id, userID), zap.Error(err))
		view.JSONError(c, http.StatusInternalServerError, "query artifact failed")
		return
	}
	if _, err := h.repo.ClearShareToken(c.Request.Context(), userID, id); err != nil {
		logging.L().Error(fmt.Sprintf("[artifact] RevokeShare clear id=%s user=%s", id, userID), zap.Error(err))
		view.JSONError(c, http.StatusInternalServerError, "revoke share failed")
		return
	}
	view.JSONOK(c, gin.H{"shared": false, "revoked": token != ""})
}

// ---------- render-url 短时 token ----------

func (h *ArtifactHandler) signRenderSig(payload, artifactID string) string {
	mac := hmac.New(sha256.New, h.renderKey)
	mac.Write([]byte(payload + "." + artifactID))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// signRenderToken — token = <expUnix>.<base64url(uid)>.<HMAC(uid, artifactID, exp)>；绑定 uid/artifact/exp。
func (h *ArtifactHandler) signRenderToken(userID, artifactID string, exp time.Time) string {
	payload := strconv.FormatInt(exp.Unix(), 10) + "." + base64.RawURLEncoding.EncodeToString([]byte(userID))
	return payload + "." + h.signRenderSig(payload, artifactID)
}

// verifyRenderToken — 校验签名、绑定 artifact 与过期时间（hmac.Equal 常量时间比较）。
func (h *ArtifactHandler) verifyRenderToken(token, artifactID string) (string, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return "", false
	}
	exp, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return "", false
	}
	payload := parts[0] + "." + parts[1]
	if !hmac.Equal([]byte(parts[2]), []byte(h.signRenderSig(payload, artifactID))) {
		return "", false
	}
	if time.Now().Unix() >= exp {
		return "", false
	}
	uid, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || len(uid) == 0 {
		return "", false
	}
	return string(uid), true
}

// RenderArtifactURL GET /api/artifacts/:id/render-url — Web 登录态内嵌 iframe 的内容 URL（短时 token，60s）。
// URL 只从配置 content_origin 拼（绝不用请求 Host）；响应 no-store。
func (h *ArtifactHandler) RenderArtifactURL(c *gin.Context) {
	userID := c.GetString("user_id")
	id := c.Param("id")
	a, err := h.repo.GetHTML(c.Request.Context(), userID, id)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			view.JSONError(c, http.StatusNotFound, "artifact not found")
			return
		}
		logging.L().Error(fmt.Sprintf("[artifact] RenderURL id=%s user=%s", id, userID), zap.Error(err))
		view.JSONError(c, http.StatusInternalServerError, "query artifact failed")
		return
	}
	token := h.signRenderToken(userID, id, time.Now().Add(renderTokenTTL))
	u := h.cfg.Server.ContentOrigin + "/a/" + id + "?t=" + url.QueryEscape(token)
	c.Header("Cache-Control", "no-store")
	view.JSONOK(c, gin.H{
		"url":            u,
		"effective_js":   h.effectiveJS(a.PolicyVersion),
		"policy_version": a.PolicyVersion,
		"image_ids":      h.imageIDsOf(a.HTML),
	})
}

// ---------- 内容域端点（/a/<id>?t=<HMAC> 与 /s?t=<shareToken>） ----------

func (h *ArtifactHandler) writeContentHeaders(c *gin.Context, effective bool) {
	csp := htmlpolicy.CSPStatic
	sandbox := "sandbox"
	if effective {
		csp = htmlpolicy.CSPV1
		sandbox = "sandbox allow-scripts"
	}
	full := sandbox + "; frame-ancestors " + h.cfg.Server.WebOrigin + "; " + csp
	c.Header("Content-Security-Policy", full)
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Referrer-Policy", "no-referrer")
	c.Header("Permissions-Policy", htmlpolicy.PermissionsPolicy)
	c.Header("Cache-Control", "no-store")
}

// makeContentImageResolver — 只内联「本页自己引用过」的图（owner ref 白名单），其余保留原样（broken）。
func (h *ArtifactHandler) makeContentImageResolver(ctx context.Context, a *model.Artifact) htmlpolicy.ResolveImage {
	return func(id string) (string, error) {
		if _, err := uuid.Parse(id); err != nil {
			return "", nil
		}
		ok, err := h.refs.HasOwnerRef(ctx, model.ImageOwnerArtifact, a.ID, id)
		if err != nil {
			return "", fmt.Errorf("check image ref: %w", err)
		}
		if !ok {
			return "", nil
		}
		return h.images.DataURI(ctx, a.UserID, id)
	}
}

func (h *ArtifactHandler) serveArtifactContent(c *gin.Context, a *model.Artifact) {
	effective := h.effectiveJS(a.PolicyVersion)
	resolve := h.makeContentImageResolver(c.Request.Context(), a)
	page, err := htmlpolicy.RenderForContent(a.HTML, effective, artifactBaselineCSS, resolve)
	if err != nil {
		logging.L().Error(fmt.Sprintf("[artifact] content render id=%s pv=%d", a.ID, a.PolicyVersion), zap.Error(err))
		c.Header("Cache-Control", "no-store")
		c.String(http.StatusInternalServerError, "页面渲染失败")
		return
	}
	if len(page) > htmlpolicy.MaxInlineBytes {
		logging.S().Infof("[artifact] content too large id=%s bytes=%d", a.ID, len(page))
		c.Header("Cache-Control", "no-store")
		c.String(http.StatusInternalServerError, "页面太大")
		return
	}
	h.writeContentHeaders(c, effective)
	writeHTML(c, page)
}

func contentNotFound(c *gin.Context) {
	c.Header("Content-Type", "text/html; charset=utf-8")
	c.Header("Cache-Control", "no-store")
	c.Header("X-Content-Type-Options", "nosniff")
	c.String(http.StatusNotFound, "<!doctype html><meta charset=\"utf-8\"><title>链接无效</title><p>链接无效或已过期</p>")
}

// ServeContent GET /a/:id?t=<token> — 内容域登录态入口（token 绑定 uid/artifact/exp，60s）。
func (h *ArtifactHandler) ServeContent(c *gin.Context) {
	id := c.Param("id")
	userID, ok := h.verifyRenderToken(c.Query("t"), id)
	if !ok {
		contentNotFound(c)
		return
	}
	a, err := h.repo.GetByID(c.Request.Context(), userID, id)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			contentNotFound(c)
			return
		}
		logging.L().Error(fmt.Sprintf("[artifact] content load id=%s user=%s", id, userID), zap.Error(err))
		c.Header("Cache-Control", "no-store")
		c.String(http.StatusInternalServerError, "页面加载失败")
		return
	}
	h.serveArtifactContent(c, a)
}

// ServeSharedContent GET /s?t=<shareToken> — 内容域公开分享入口（token 只放 query，不写日志）。
func (h *ArtifactHandler) ServeSharedContent(c *gin.Context) {
	token := c.Query("t")
	if token == "" {
		contentNotFound(c)
		return
	}
	a, err := h.repo.GetByShareToken(c.Request.Context(), token)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			contentNotFound(c)
			return
		}
		logging.L().Error("[artifact] share content load", zap.Error(err))
		c.Header("Cache-Control", "no-store")
		c.String(http.StatusInternalServerError, "页面加载失败")
		return
	}
	h.serveArtifactContent(c, a)
}

// ---------- 公开分享 wrapper ----------

type shareWrapperData struct {
	Title    string
	FrameURL string
}

var shareWrapperTpl = template.Must(template.New("share-wrapper").Parse(`<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}} · 灵阅分享</title>
<style>
html,body{margin:0;padding:0;height:100%;background:#f5f3ef;color:#2b2b2b;font-family:-apple-system,"PingFang SC",sans-serif}
body{display:flex;flex-direction:column;height:100vh}
header{display:flex;align-items:center;gap:8px;padding:10px 16px;border-bottom:1px solid rgba(0,0,0,.08);font-size:14px;flex:0 0 auto}
.brand{font-weight:600;color:#2F7D63}
header h1{margin:0;font-size:14px;font-weight:500;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
main{flex:1 1 auto;position:relative;min-height:0}
iframe{border:0;width:100%;height:100%;display:block;background:#fff}
</style>
</head>
<body>
<header><span class="brand">灵阅</span><h1>{{.Title}}</h1></header>
<main><iframe src="{{.FrameURL}}" sandbox="allow-scripts" referrerpolicy="no-referrer" title="{{.Title}}"></iframe></main>
</body>
</html>`))

const shareNotFoundHTML = `<!doctype html>
<html lang="zh-CN">
<head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>分享链接无效</title>
<style>body{margin:0;padding:48px 24px;font-family:-apple-system,"PingFang SC",sans-serif;color:#2b2b2b;background:#f5f3ef;text-align:center}p{font-size:15px}</style>
</head><body><p>分享链接无效、已过期或已撤销</p></body></html>`

func (h *ArtifactHandler) renderShareNotFound(c *gin.Context) {
	c.Header("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Referrer-Policy", "no-referrer")
	c.Header("Cache-Control", "no-store")
	c.Data(http.StatusNotFound, "text/html; charset=utf-8", []byte(shareNotFoundHTML))
}

// ViewSharedArtifact GET /api/share/artifacts/:token — 公开分享 wrapper（iframe 指向内容域 /s?t=token）。
// 标题用 html/template 严格转义；token 只在 query；wrapper 自身无脚本。
func (h *ArtifactHandler) ViewSharedArtifact(c *gin.Context) {
	token := c.Param("token")
	if token == "" {
		h.renderShareNotFound(c)
		return
	}
	a, err := h.repo.GetByShareToken(c.Request.Context(), token)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			h.renderShareNotFound(c)
			return
		}
		logging.L().Error("[artifact] ViewShared load", zap.Error(err))
		c.Header("Cache-Control", "no-store")
		c.String(http.StatusInternalServerError, "分享页加载失败")
		return
	}
	frameURL := h.cfg.Server.ContentOrigin + "/s?t=" + url.QueryEscape(token)
	var buf strings.Builder
	if err := shareWrapperTpl.Execute(&buf, shareWrapperData{Title: a.Title, FrameURL: frameURL}); err != nil {
		logging.L().Error("[artifact] ViewShared render", zap.Error(err))
		c.Header("Cache-Control", "no-store")
		c.String(http.StatusInternalServerError, "分享页渲染失败")
		return
	}
	c.Header("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-src "+h.cfg.Server.ContentOrigin+"; base-uri 'none'; form-action 'none'")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Referrer-Policy", "no-referrer")
	c.Header("Cache-Control", "no-store")
	c.Data(http.StatusOK, "text/html; charset=utf-8", []byte(buf.String()))
}

// ServeShareImage GET /api/share/artifacts/:token/images/:id — 旧分享图片端点（兼容保留；新分享页内联 data:）。
func (h *ArtifactHandler) ServeShareImage(c *gin.Context) {
	token := c.Param("token")
	id := c.Param("id")
	a, err := h.repo.GetByShareToken(c.Request.Context(), token)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.Status(http.StatusNotFound)
			return
		}
		logging.L().Error("[artifact] ServeShareImage load", zap.Error(err))
		c.Status(http.StatusInternalServerError)
		return
	}
	ok, err := h.refs.HasOwnerRef(c.Request.Context(), model.ImageOwnerArtifact, a.ID, id)
	if err != nil {
		logging.L().Error(fmt.Sprintf("[artifact] ServeShareImage ref artifact=%s id=%s", a.ID, id), zap.Error(err))
		c.Status(http.StatusInternalServerError)
		return
	}
	if !ok {
		c.Status(http.StatusNotFound)
		return
	}
	asset, err := h.images.Repo().GetByIDAndUser(c.Request.Context(), id, a.UserID)
	if err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			logging.L().Error(fmt.Sprintf("[artifact] ServeShareImage asset artifact=%s id=%s", a.ID, id), zap.Error(err))
			c.Status(http.StatusInternalServerError)
			return
		}
		c.Status(http.StatusNotFound)
		return
	}
	data, mime, err := h.images.FitBytes(c.Request.Context(), a.UserID, asset.ID)
	if err != nil {
		logging.L().Warn(fmt.Sprintf("[artifact] ServeShareImage fit artifact=%s id=%s", a.ID, id), zap.Error(err))
		c.Status(http.StatusNotFound)
		return
	}

	c.Header("Cache-Control", "private, max-age=3600")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Data(http.StatusOK, mime, data)
}
