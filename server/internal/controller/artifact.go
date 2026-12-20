package controller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"

	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/util/htmlsanitize"
	"xhan-helper/internal/view"
)

// maxBatchDelete — 单次批量删除上限。灵阅一页 30 条，100 足够，同时挡住"误传整表"。
const maxBatchDelete = 100

// ArtifactHandler — HTML 产物的唯一正文出口。
type ArtifactHandler struct {
	repo   *service.ArtifactRepo
	images *service.ImageStore
	refs   *service.ImageRefRepo
}

func NewArtifactHandler(repo *service.ArtifactRepo, images *service.ImageStore, refs *service.ImageRefRepo) *ArtifactHandler {
	if repo == nil {
		panic("artifact handler: nil repo (wiring bug)")
	}
	if images == nil {
		panic("artifact handler: nil image store (wiring bug)")
	}
	if refs == nil {
		panic("artifact handler: nil image ref repo (wiring bug)")
	}
	return &ArtifactHandler{repo: repo, images: images, refs: refs}
}

// GetArtifact GET /api/artifacts/:id — 返回单条（含正文，JSON）。
// 消息列表永远不带正文；裸 HTML + ETag 的出口见 ServeArtifactHTML（§4.1 / §9.8）。
func (h *ArtifactHandler) GetArtifact(c *gin.Context) {
	userID := c.GetString("user_id")
	a, err := h.repo.GetByID(c.Request.Context(), userID, c.Param("id"))
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			view.JSONError(c, http.StatusNotFound, "artifact not found")
			return
		}
		log.Printf("[artifact] GetArtifact id=%s user=%s: %v", c.Param("id"), userID, err)
		view.JSONError(c, http.StatusInternalServerError, "query artifact failed")
		return
	}
	htmlOut := a.HTML
	if c.Query("inline") == "1" {
		htmlOut, err = h.renderInline(c.Request.Context(), userID, a.HTML)
		if err != nil {
			log.Printf("[artifact] GetArtifact inline id=%s user=%s: %v", c.Param("id"), userID, err)
			view.JSONError(c, http.StatusInternalServerError, "页面图片读取失败")
			return
		}
	}
	view.JSONOK(c, gin.H{
		"id":         a.ID,
		"title":      a.Title,
		"summary":    a.Summary,
		"tags":       a.Tags,
		"html":       htmlOut,
		"created_at": a.CreatedAt,
	})
}

// artifactCSP — 产物页的兜底 CSP（裸 HTML 出口用）。
// sandbox 把页面放进不透明源；图片放行 data:/blob:/image:（导出内联、Web、App 三条读路），
// 分享页的 origin 由 shareCSP 按请求另算。
const artifactCSP = "sandbox; default-src 'none'; img-src data: blob: image:; style-src 'unsafe-inline'; font-src data:"

// shareCSP — 分享页响应头。sandbox 下页面是不透明源，'self' 匹配不到，显式放行请求 origin。
func shareCSP(origins []string) string {
	img := "data:"
	if len(origins) > 0 {
		img += " " + strings.Join(origins, " ")
	}
	return "sandbox; default-src 'none'; img-src " + img + "; style-src 'unsafe-inline'; font-src data:"
}

// requestOrigins — 分享图允许的来源。反代可能不带 X-Forwarded-Proto，http/https 都给。
// Host 优先取 X-Forwarded-Host（nginx 常见配置会把外部 Host 放在这里）；都没有才用 Request.Host。
func requestOrigins(c *gin.Context) []string {
	host := strings.TrimSpace(c.Request.Header.Get("X-Forwarded-Host"))
	if i := strings.IndexByte(host, ','); i >= 0 {
		host = strings.TrimSpace(host[:i])
	}
	if host == "" {
		host = strings.TrimSpace(c.Request.Host)
	}
	if host == "" {
		return nil
	}
	return []string{"http://" + host, "https://" + host}
}

// renderInline — 下载 / PDF 用：把 image:<id> 现算成 data: URI（沿用 1600/q85 压缩缓存）。
func (h *ArtifactHandler) renderInline(ctx context.Context, userID, page string) (string, error) {
	out, err := htmlsanitize.RenderImageRefs(page, func(id string) (string, error) {
		return h.images.DataURI(ctx, userID, id)
	})
	if err != nil {
		return "", err
	}
	if len(out) > htmlsanitize.MaxInlineBytes {
		return "", fmt.Errorf("页面内联图片后太大（%d 字节，上限 %d）", len(out), htmlsanitize.MaxInlineBytes)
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
		log.Printf("[artifact] write html bytes=%d: %v", len(html), err)
	}
}

// ServeArtifactHTML GET /api/artifacts/:id/html — 裸 HTML 出口，给客户端正文缓存用（§9.8）。
//
// 与 GetArtifact 的区别：不包 JSON、带 ETag。客户端带 If-None-Match 命中时回 304，
// 避免每次重开都拉整页（带图页面能到几 MB）。no-store 是不让 URLSession/代理再存一份；
// 缓存由客户端自己按 ETag 管。
func (h *ArtifactHandler) ServeArtifactHTML(c *gin.Context) {
	userID := c.GetString("user_id")
	id := c.Param("id")
	a, err := h.repo.GetHTML(c.Request.Context(), userID, id)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			view.JSONError(c, http.StatusNotFound, "artifact not found")
			return
		}
		log.Printf("[artifact] ServeHTML id=%s user=%s: %v", id, userID, err)
		view.JSONError(c, http.StatusInternalServerError, "query artifact failed")
		return
	}

	htmlOut := a.HTML
	if c.Query("inline") == "1" {
		htmlOut, err = h.renderInline(c.Request.Context(), userID, a.HTML)
		if err != nil {
			log.Printf("[artifact] ServeHTML inline id=%s user=%s: %v", id, userID, err)
			view.JSONError(c, http.StatusInternalServerError, "页面图片读取失败")
			return
		}
	}

	etag := artifactETag(htmlOut)
	c.Header("ETag", etag)
	c.Header("Cache-Control", "private, no-store")
	c.Header("X-Content-Type-Options", "nosniff")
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
// 直接返回 model.Artifact：HTML 字段是 json:"-"、DeletedAt 也不序列化，
// 所以这里不需要再定义一个 DTO 去防漏（见 docs/design/html-artifact §9.5）。
// limit 默认 30 与客户端 ArtifactViewModel.pageSize 一致；limit=0 表示只取 total（词云「查看 N 篇」用）。
// tags 是逗号分隔的标签名，多个按**交集**过滤（与文档的标签筛选同口径）。
func (h *ArtifactHandler) ListArtifacts(c *gin.Context) {
	userID := c.GetString("user_id")
	// limit=0 是「只取总数」的哨兵；参数非法一律 400，不能把 Atoi 的失败当成 0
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
		log.Printf("[artifact] ListArtifacts user=%s: %v", userID, err)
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
		log.Printf("[artifact] ListArtifactTags user=%s: %v", userID, err)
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
// 分享 token 在同一行，删掉即失效。
func (h *ArtifactHandler) DeleteArtifact(c *gin.Context) {
	userID := c.GetString("user_id")
	id := c.Param("id")
	rows, err := h.repo.Delete(c.Request.Context(), userID, id)
	if err != nil {
		log.Printf("[artifact] DeleteArtifact id=%s user=%s: %v", id, userID, err)
		view.JSONError(c, http.StatusInternalServerError, "delete artifact failed")
		return
	}
	if rows == 0 {
		view.JSONError(c, http.StatusNotFound, "artifact not found")
		return
	}
	// 软删即终态：图片引用直接解绑（漏掉的由下一轮图片清理的 Prune 对账）
	if err := h.refs.Unpin(c.Request.Context(), model.ImageOwnerArtifact, []string{id}); err != nil {
		log.Printf("[artifact] DeleteArtifact unpin id=%s: %v", id, err)
	}
	view.JSONOK(c, gin.H{"deleted": true})
}

// BatchDeleteArtifacts POST /api/artifacts/batch-delete — 灵阅多选删除（软删，见 design §9.7）。
// 只删属于当前用户的；越权 id 静默跳过（返回实际删除行数），不报 404——
// 批量删除里一条失效 id 不该让整次操作失败。
func (h *ArtifactHandler) BatchDeleteArtifacts(c *gin.Context) {
	userID := c.GetString("user_id")
	var req struct {
		IDs []string `json:"ids"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		view.JSONError(c, http.StatusBadRequest, "invalid body")
		return
	}
	// 去重 + 上限：一次误传整个列表不该把库里所有页面删光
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
	// 只解绑真正属于该用户、且确实删掉的那些（越权 id 不能拿来清别人的引用）
	owned, err := h.repo.ExistingIDs(c.Request.Context(), userID, ids)
	if err != nil {
		log.Printf("[artifact] BatchDelete existing user=%s: %v", userID, err)
		view.JSONError(c, http.StatusInternalServerError, "delete artifacts failed")
		return
	}
	rows, err := h.repo.DeleteMany(c.Request.Context(), userID, owned)
	if err != nil {
		log.Printf("[artifact] BatchDelete user=%s n=%d: %v", userID, len(ids), err)
		view.JSONError(c, http.StatusInternalServerError, "delete artifacts failed")
		return
	}
	if err := h.refs.Unpin(c.Request.Context(), model.ImageOwnerArtifact, owned); err != nil {
		log.Printf("[artifact] BatchDelete unpin user=%s n=%d: %v", userID, len(owned), err)
	}
	view.JSONOK(c, gin.H{"deleted": rows})
}

// CreateArtifactShare POST /api/artifacts/:id/share — 生成或复用分享 token（幂等）。
// 幂等是必须的：重复点「复制链接」不能把已经发出去的旧链接作废（见 design §9.6）。
func (h *ArtifactHandler) CreateArtifactShare(c *gin.Context) {
	userID := c.GetString("user_id")
	id := c.Param("id")

	token, expiresAt, err := h.repo.GetShareState(c.Request.Context(), userID, id)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			view.JSONError(c, http.StatusNotFound, "artifact not found")
			return
		}
		log.Printf("[artifact] CreateShare get id=%s user=%s: %v", id, userID, err)
		view.JSONError(c, http.StatusInternalServerError, "query artifact failed")
		return
	}
	if token == "" || service.ShareTokenExpired(expiresAt, time.Now()) {
		token = uuid.NewString()
		rows, err := h.repo.SetShareToken(c.Request.Context(), userID, id, token, time.Now().Add(service.ShareTokenTTL))
		if err != nil {
			log.Printf("[artifact] CreateShare set id=%s user=%s: %v", id, userID, err)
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

	// 先确认行存在：Update 影响 0 行既可能是「本来就没分享」也可能是「不存在」，得区分。
	token, _, err := h.repo.GetShareState(c.Request.Context(), userID, id)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			view.JSONError(c, http.StatusNotFound, "artifact not found")
			return
		}
		log.Printf("[artifact] RevokeShare get id=%s user=%s: %v", id, userID, err)
		view.JSONError(c, http.StatusInternalServerError, "query artifact failed")
		return
	}
	if _, err := h.repo.ClearShareToken(c.Request.Context(), userID, id); err != nil {
		log.Printf("[artifact] RevokeShare clear id=%s user=%s: %v", id, userID, err)
		view.JSONError(c, http.StatusInternalServerError, "revoke share failed")
		return
	}
	// revoked=false：本来就没分享。客户端据此换文案，别让「已撤销」成了假话。
	view.JSONOK(c, gin.H{"shared": false, "revoked": token != ""})
}

// ViewSharedArtifact GET /api/share/artifacts/:token — 公开只读，直接吐 HTML（见 design §9.6）。
//
// 安全靠两层：入库时已清洗（script/iframe/on* 全删、图片内联 data:），这里再用响应头压一层。
// `sandbox` 把页面放进不透明源 —— 万一清洗漏了，脚本也摸不到同域 Web 端 localStorage 里的 token。
// `no-store` 是「可撤销」的前提：允许缓存就等于撤销不彻底。
func (h *ArtifactHandler) ViewSharedArtifact(c *gin.Context) {
	token := c.Param("token")
	if token == "" {
		view.JSONError(c, http.StatusNotFound, "分享链接无效")
		return
	}
	a, err := h.repo.GetByShareToken(c.Request.Context(), token)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			view.JSONError(c, http.StatusNotFound, "分享链接无效、已过期或已撤销")
			return
		}
		log.Printf("[artifact] ViewShared token=%s: %v", token, err)
		view.JSONError(c, http.StatusInternalServerError, "query artifact failed")
		return
	}
	origins := requestOrigins(c)
	page, err := htmlsanitize.RenderImageRefs(a.HTML, func(id string) (string, error) {
		// id 来自入库的正文；非法 id 留给 broken image，不拼进 URL
		if _, err := uuid.Parse(id); err != nil {
			return "", nil
		}
		return "/api/share/artifacts/" + token + "/images/" + id, nil
	}, origins...)
	if err != nil {
		log.Printf("[artifact] ViewShared render token=%s: %v", token, err)
		view.JSONError(c, http.StatusInternalServerError, "分享页渲染失败")
		return
	}
	c.Header("Content-Security-Policy", shareCSP(origins))
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Referrer-Policy", "no-referrer")
	c.Header("Cache-Control", "no-store")
	writeHTML(c, page)
}

// ServeShareImage GET /api/share/artifacts/:token/images/:id — 分享页的图片。
//
// token 即能力，但只能取「这一页自己引用过」的图（HasOwnerRef）：否则一个分享 token
// 会变成该用户全部私有图的读取器。撤销分享 = token 失效，图片一起失效。
func (h *ArtifactHandler) ServeShareImage(c *gin.Context) {
	token := c.Param("token")
	id := c.Param("id")
	a, err := h.repo.GetByShareToken(c.Request.Context(), token)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.Status(http.StatusNotFound)
			return
		}
		log.Printf("[artifact] ServeShareImage token=%s: %v", token, err)
		c.Status(http.StatusInternalServerError)
		return
	}
	ok, err := h.refs.HasOwnerRef(c.Request.Context(), model.ImageOwnerArtifact, a.ID, id)
	if err != nil {
		log.Printf("[artifact] ServeShareImage ref token=%s id=%s: %v", token, id, err)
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
			log.Printf("[artifact] ServeShareImage asset token=%s id=%s: %v", token, id, err)
			c.Status(http.StatusInternalServerError)
			return
		}
		c.Status(http.StatusNotFound)
		return
	}
	data, mime, err := h.images.FitBytes(c.Request.Context(), a.UserID, asset.ID)
	if err != nil {
		log.Printf("[artifact] ServeShareImage fit token=%s id=%s: %v", token, id, err)
		c.Status(http.StatusNotFound)
		return
	}

	c.Header("Cache-Control", "private, max-age=3600")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Data(http.StatusOK, mime, data)
}
