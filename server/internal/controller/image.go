package controller

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"go.uber.org/zap"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/view"
)

// ImageHandler — 图床 HTTP 层：上传 / 读取 / 管理。
//
// 读取分两条路：
//   - 公开 GET /images/:file —— 无鉴权，仅服务 Visibility=public 的资源（文档配图，供分享页/PDF 用）
//   - 私有 GET /api/images/:id/file —— 鉴权 + owner 校验（聊天图片输入）
type ImageHandler struct {
	store *service.ImageStore
	refs  *service.ImageRefRepo
}

// NewImageHandler 创建 ImageHandler
func NewImageHandler(store *service.ImageStore, refs *service.ImageRefRepo) *ImageHandler {
	if store == nil {
		panic("image handler: nil store (wiring bug)")
	}
	if refs == nil {
		panic("image handler: nil image ref repo (wiring bug)")
	}
	return &ImageHandler{store: store, refs: refs}
}

// Store 暴露图床（chat 控制器解析附件时复用同一实例）
func (h *ImageHandler) Store() *service.ImageStore { return h.store }

// uploadMaxMemory — multipart 解析时内存缓冲上限，超出部分落临时文件
const uploadMaxMemory = 8 << 20

// Upload POST /api/images/upload（鉴权）
// 请求：multipart/form-data，字段 file；或裸字节（Content-Type 为图片类型时按裸字节处理）
// 返回：{image_id, url, mime, bytes}
//
// 这里只落盘 + 入库，不做 LLM 侧上传：那次上传要打外网（实测 0.5-1.4s），
// 会卡住交互式发送，让输入框清空后有一段时间什么都没有。file_id 由对话时
// resolveAttachments / AttachReplayImages 懒补，结果同样回填落库。
func (h *ImageHandler) Upload(c *gin.Context) {
	userID := c.GetString("user_id")

	// 请求体上限：单图上限 + 1MB 余量（multipart 边界/表单头开销）。在 ReadAll 之前截断，
	// 避免超大 body 被整块读进内存。超限时 io.ReadAll 返回 *http.MaxBytesError，翻译成 ErrImageTooLarge。
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, h.store.MaxBytes()+(1<<20))

	data, err := readUpload(c)
	if err != nil {
		logging.L().Error(fmt.Sprintf("[image] upload read error (user=%s)", userID), zap.Error(err))
		view.JSONError(c, 400, err.Error())
		return
	}

	asset, err := h.store.Upload(c.Request.Context(), userID, model.ImageSourceChat, model.ImageVisibilityPrivate, data)
	if err != nil {
		if errors.Is(err, service.ErrImageTooLarge) || errors.Is(err, service.ErrImageUnsupported) {
			logging.L().Warn(fmt.Sprintf("[image] upload rejected (user=%s)", userID), zap.Error(err))
			view.JSONError(c, 400, err.Error())
			return
		}
		logging.L().Error(fmt.Sprintf("[image] upload failed (user=%s, %d bytes)", userID, len(data)), zap.Error(err))
		view.JSONError(c, 500, "图片保存失败")
		return
	}

	view.JSONOK(c, gin.H{
		"image_id": asset.ID,
		"url":      "/api/images/" + asset.ID + "/file",
		"mime":     asset.Mime,
		"bytes":    asset.Bytes,
	})
}

// ServePrivate GET /api/images/:id/file（鉴权 + owner）
// `?thumb=1` 返回最长边 320/q80 的缩略图（图片库网格用）；
// `?fit=1` 返回最长边 1600/q85 的压缩副本（灵阅读路用）；不带则原图（灯箱/管理页）。
func (h *ImageHandler) ServePrivate(c *gin.Context) {
	userID := c.GetString("user_id")
	id := c.Param("id")

	if c.Query("thumb") == "1" {
		data, mime, err := h.store.ThumbBytes(c.Request.Context(), userID, id)
		if err != nil {
			logging.L().Error(fmt.Sprintf("[image] thumb %s failed (user=%s)", id, userID), zap.Error(err))
			view.JSONError(c, 404, "图片不存在")
			return
		}
		c.Header("Cache-Control", "private, max-age=86400")
		c.Header("X-Content-Type-Options", "nosniff")
		c.Data(http.StatusOK, mime, data)
		return
	}

	if c.Query("fit") == "1" {
		data, mime, err := h.store.FitBytes(c.Request.Context(), userID, id)
		if err != nil {
			logging.L().Error(fmt.Sprintf("[image] fit %s failed (user=%s)", id, userID), zap.Error(err))
			view.JSONError(c, 404, "图片不存在")
			return
		}
		c.Header("Cache-Control", "private, max-age=86400")
		c.Header("X-Content-Type-Options", "nosniff")
		c.Data(http.StatusOK, mime, data)
		return
	}

	asset, err := h.store.Repo().GetByIDAndUser(c.Request.Context(), id, userID)
	if err != nil {
		view.JSONError(c, 404, "图片不存在")
		return
	}
	h.serve(c, asset, "private, max-age=86400")
}

// ServePublic GET /images/:file（无鉴权）
// 文件名形如 <uuid>.<ext>；只有 Visibility=public 的记录可读，其余一律 404（不泄露存在性）。
func (h *ImageHandler) ServePublic(c *gin.Context) {
	name := c.Param("file")
	stem := strings.TrimSuffix(name, path.Ext(name))
	if _, err := uuid.Parse(stem); err != nil {
		c.Status(http.StatusNotFound)
		return
	}

	asset, err := h.store.Repo().GetByID(c.Request.Context(), stem)
	if err != nil || asset.Visibility != model.ImageVisibilityPublic {
		c.Status(http.StatusNotFound)
		return
	}
	h.serve(c, asset, "public, max-age=31536000, immutable")
}

// serve 输出图片字节。文件名不可变，缓存头由调用方按可见性决定。
func (h *ImageHandler) serve(c *gin.Context, asset *model.ImageAsset, cacheControl string) {
	f, err := h.store.Open(asset)
	if err != nil {
		logging.L().Error(fmt.Sprintf("[image] open %s failed", asset.ID[:8]), zap.Error(err))
		c.Status(http.StatusNotFound)
		return
	}
	defer f.Close()

	c.Header("Cache-Control", cacheControl)
	c.DataFromReader(http.StatusOK, asset.Bytes, asset.Mime, f, nil)
}

// List GET /api/images?limit=&offset=（鉴权，仅本人）
func (h *ImageHandler) List(c *gin.Context) {
	userID := c.GetString("user_id")
	limit := clampLimit(c.Query("limit"), 50, 200)
	offset, _ := strconv.Atoi(c.Query("offset"))
	if offset < 0 {
		offset = 0
	}
	source := c.Query("source")
	switch source {
	case "", model.ImageSourceGenerated, service.ImageSourceUploaded:
	default:
		view.JSONError(c, 400, "source 参数无效")
		return
	}

	items, total, err := h.store.Repo().ListByUser(c.Request.Context(), userID, source, limit, offset)
	if err != nil {
		logging.L().Error(fmt.Sprintf("[image] list error (user=%s)", userID), zap.Error(err))
		view.JSONError(c, 500, "查询图片列表失败")
		return
	}

	out := make([]gin.H, 0, len(items))
	for i := range items {
		a := &items[i]
		out = append(out, gin.H{
			"id":           a.ID,
			"url":          "/api/images/" + a.ID + "/file",
			"mime":         a.Mime,
			"bytes":        a.Bytes,
			"source":       a.Source,
			"description":  a.Description,
			"referenced":   a.Referenced,
			"has_file_id":  a.DeepSeekFileID != "",
			"last_used_at": a.LastUsedAt,
			"created_at":   a.CreatedAt,
		})
	}
	view.JSONOK(c, gin.H{"items": out, "total": total})
}

// Delete DELETE /api/images/:id（鉴权 + owner）
func (h *ImageHandler) Delete(c *gin.Context) {
	userID := c.GetString("user_id")
	id := c.Param("id")

	asset, err := h.store.Repo().GetByIDAndUser(c.Request.Context(), id, userID)
	if err != nil {
		view.JSONError(c, 404, "图片不存在")
		return
	}
	// 被灵阅页面/文档引用的图不能直接删：删了页面就是裂图。先删页面/文档（或换图）再回来。
	has, err := h.refs.HasRef(c.Request.Context(), id)
	if err != nil {
		logging.L().Error(fmt.Sprintf("[image] delete ref check %s failed", id), zap.Error(err))
		view.JSONError(c, 500, "检查图片引用失败")
		return
	}
	if has {
		view.JSONError(c, http.StatusConflict, "这张图正被灵阅页面或文档使用，先删页面/文档或换图再删")
		return
	}
	if err := h.store.Delete(c.Request.Context(), asset); err != nil {
		logging.L().Error(fmt.Sprintf("[image] delete %s failed", id), zap.Error(err))
		view.JSONError(c, 500, "删除图片失败")
		return
	}
	view.JSONOK(c, gin.H{"deleted": true})
}

// readUpload 兼容两种提交方式：multipart 的 file 字段，或裸字节 body
func readUpload(c *gin.Context) ([]byte, error) {
	ct := c.ContentType()
	if strings.HasPrefix(ct, "multipart/form-data") {
		if err := c.Request.ParseMultipartForm(uploadMaxMemory); err != nil {
			return nil, translateReadErr(err, "解析上传内容失败")
		}
		fh, err := c.FormFile("file")
		if err != nil {
			return nil, errors.New("缺少 file 字段")
		}
		f, err := fh.Open()
		if err != nil {
			return nil, errors.New("读取上传文件失败")
		}
		defer f.Close()
		return readAllLimited(f)
	}
	if ct == "" || ct == "application/octet-stream" || strings.HasPrefix(ct, "image/") {
		return readAllLimited(c.Request.Body)
	}
	return nil, errors.New("不支持的提交方式（请用 multipart 的 file 字段）")
}

// readAllLimited 读取上传字节；请求体超过 MaxBytesReader 上限时统一转成 ErrImageTooLarge（→400）。
func readAllLimited(r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, translateReadErr(err, "读取上传内容失败")
	}
	return data, nil
}

// translateReadErr 把 http.MaxBytesReader 触发的读取错误翻译成 ErrImageTooLarge，其余加语境并保留错误链。
func translateReadErr(err error, msg string) error {
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		return service.ErrImageTooLarge
	}
	return fmt.Errorf("%s: %w", msg, err)
}

// clampLimit 解析并夹取分页大小
func clampLimit(raw string, def, max int) int {
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return def
	}
	if n > max {
		return max
	}
	return n
}
