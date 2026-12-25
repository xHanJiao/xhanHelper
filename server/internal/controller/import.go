package controller

import (
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"go.uber.org/zap"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/util/htmlpolicy"
	"xhan-helper/internal/view"
)

// importBodySlack — multipart 边界/表单头的余量；正文本身仍按 2MB 硬限。
const importBodySlack = 256 << 10

var (
	errImportBadMultipart  = errors.New("请求不是 multipart/form-data")
	errImportNoFile        = errors.New("缺少文件字段 file")
	errImportMultipleFiles = errors.New("单次请求只能包含一个文件")
)

// importUserError — 用户可读的导入校验错误（4xx）：日志记原因，响应只回安全中文文案。
type importUserError struct {
	status int
	msg    string
	cause  error
}

func (e *importUserError) Error() string {
	if e.cause != nil {
		return e.cause.Error()
	}
	return e.msg
}

// readImportFile — 从 multipart 请求里流式读取单个 file 字段（不落临时文件），返回原始文件名与字节。
func readImportFile(c *gin.Context) (string, []byte, error) {
	ct, _, err := mime.ParseMediaType(c.GetHeader("Content-Type"))
	if err != nil || !strings.EqualFold(ct, "multipart/form-data") {
		return "", nil, errImportBadMultipart
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, htmlpolicy.MaxInputBytes+importBodySlack)
	mr, err := c.Request.MultipartReader()
	if err != nil {
		return "", nil, fmt.Errorf("%w: %v", errImportBadMultipart, err)
	}
	filename := ""
	var data []byte
	found := false
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				return "", nil, fmt.Errorf("%w（请求体过大）", htmlpolicy.ErrTooLarge)
			}
			return "", nil, &importUserError{status: http.StatusBadRequest, msg: "请求格式不正确（multipart 解析失败）", cause: fmt.Errorf("读取 multipart 失败：%w", err)}
		}
		formName := part.FormName()
		if formName != "file" {
			part.Close()
			continue
		}
		if part.FileName() == "" {
			part.Close()
			continue
		}
		if found {
			part.Close()
			return "", nil, errImportMultipleFiles
		}
		found = true
		filename = part.FileName()
		data, err = io.ReadAll(io.LimitReader(part, htmlpolicy.MaxInputBytes+1))
		part.Close()
		if err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				return "", nil, fmt.Errorf("%w（文件过大）", htmlpolicy.ErrTooLarge)
			}
			return "", nil, &importUserError{status: http.StatusBadRequest, msg: "读取上传文件失败，请重试", cause: fmt.Errorf("读取上传文件失败：%w", err)}
		}
		if len(data) > htmlpolicy.MaxInputBytes {
			return "", nil, fmt.Errorf("%w（文件 %d 字节，上限 %d）", htmlpolicy.ErrTooLarge, len(data), htmlpolicy.MaxInputBytes)
		}
	}
	if !found {
		return "", nil, errImportNoFile
	}
	return filename, data, nil
}

func importExt(filename string) string {
	base := strings.ReplaceAll(filename, "\\", "/")
	return strings.ToLower(path.Ext(base))
}

func importErrorStatus(err error) (int, string) {
	var ue *importUserError
	if errors.As(err, &ue) {
		return ue.status, ue.msg
	}
	switch {
	case errors.Is(err, htmlpolicy.ErrTooLarge):
		return http.StatusRequestEntityTooLarge, "文件过大（上限 2MB）"
	case errors.Is(err, htmlpolicy.ErrBinary):
		return http.StatusBadRequest, "看起来是二进制文件，无法导入"
	case errors.Is(err, htmlpolicy.ErrBadEncoding):
		return http.StatusBadRequest, "无法识别文本编码（Markdown 仅支持 UTF-8；HTML 可通过 meta 声明 GBK/GB18030）"
	case errors.Is(err, htmlpolicy.ErrEmpty):
		return http.StatusBadRequest, "文件内容为空"
	case errors.Is(err, htmlpolicy.ErrTooDeep), errors.Is(err, htmlpolicy.ErrTooManyNodes):
		return http.StatusBadRequest, "HTML 结构过于复杂，无法导入"
	case errors.Is(err, htmlpolicy.ErrInvalidOutput):
		return http.StatusBadRequest, "HTML 规范化失败，无法导入"
	case errors.Is(err, errImportBadMultipart):
		return http.StatusBadRequest, "请求格式不正确（需要 multipart/form-data）"
	case errors.Is(err, errImportNoFile):
		return http.StatusBadRequest, "缺少文件字段 file"
	case errors.Is(err, errImportMultipleFiles):
		return http.StatusBadRequest, "单次请求只能导入一个文件"
	default:
		return http.StatusInternalServerError, "导入失败"
	}
}

func respondImportError(c *gin.Context, kind, userID, safeName string, err error) {
	status, msg := importErrorStatus(err)
	if status >= http.StatusInternalServerError {
		logging.L().Error(fmt.Sprintf("[import] reject kind=%s user=%s file=%q", kind, userID, safeName), zap.Error(err))
	} else {
		logging.L().Warn(fmt.Sprintf("[import] reject kind=%s user=%s file=%q", kind, userID, safeName), zap.Error(err))
	}
	view.JSONError(c, status, msg)
}

// ImportDocument POST /api/documents/import — macOS 导入 Markdown（multipart file，单文件）。
func (h *DocumentHandler) ImportDocument(c *gin.Context) {
	userID := c.GetString("user_id")
	rawName, raw, err := readImportFile(c)
	safeName := htmlpolicy.SanitizeImportFilename(rawName)
	if err != nil {
		respondImportError(c, "document", userID, safeName, err)
		return
	}
	ext := importExt(rawName)
	if ext != ".md" && ext != ".markdown" {
		respondImportError(c, "document", userID, safeName, &importUserError{status: http.StatusBadRequest, msg: "仅支持 Markdown 文件（.md / .markdown）", cause: fmt.Errorf("不支持的扩展名 %q", ext)})
		return
	}
	text, err := htmlpolicy.DecodeMarkdown(raw)
	if err != nil {
		respondImportError(c, "document", userID, safeName, err)
		return
	}
	if strings.TrimSpace(text) == "" {
		respondImportError(c, "document", userID, safeName, htmlpolicy.ErrEmpty)
		return
	}
	if utf8.RuneCountInString(text) > htmlpolicy.MaxMarkdownRunes {
		respondImportError(c, "document", userID, safeName, &importUserError{status: http.StatusBadRequest, msg: fmt.Sprintf("文档正文超过 %d 字上限", htmlpolicy.MaxMarkdownRunes), cause: fmt.Errorf("文档正文 %d rune 超限", utf8.RuneCountInString(text))})
		return
	}
	cleaned, warnings := htmlpolicy.CleanMarkdown(text)
	if warnings == nil {
		warnings = []htmlpolicy.Warning{}
	}
	title := htmlpolicy.TruncateTitle(safeName, htmlpolicy.MaxDocTitleRunes)
	if title == "" {
		title = "未命名文档"
	}
	doc := &model.Document{
		ID:       uuid.NewString(),
		UserID:   userID,
		Title:    title,
		Content:  cleaned,
		Tags:     "导入",
		Audience: model.DocumentAudienceFinished,
	}
	if err := h.docRepo.Create(c.Request.Context(), doc); err != nil {
		logging.L().Error(fmt.Sprintf("[import] save document user=%s", userID), zap.Error(err))
		view.JSONError(c, http.StatusInternalServerError, "保存文档失败")
		return
	}
	view.JSONOK(c, gin.H{
		"document": gin.H{
			"id":              doc.ID,
			"title":           doc.Title,
			"tags":            doc.Tags,
			"audience":        doc.Audience,
			"status":          doc.Status,
			"conversation_id": doc.ConversationID,
			"created_at":      doc.CreatedAt,
		},
		"warnings": warnings,
	})
}

type artifactImportDTO struct {
	ID             string    `json:"id"`
	Title          string    `json:"title"`
	Summary        string    `json:"summary"`
	Tags           string    `json:"tags"`
	PolicyVersion  int       `json:"policy_version"`
	EffectiveJS    bool      `json:"effective_js"`
	ConversationID string    `json:"conversation_id"`
	CreatedAt      time.Time `json:"created_at"`
}

// ImportArtifact POST /api/artifacts/import — macOS 导入 HTML（multipart file，单文件；走 Profile v1 normalizer）。
func (h *ArtifactHandler) ImportArtifact(c *gin.Context) {
	userID := c.GetString("user_id")
	rawName, raw, err := readImportFile(c)
	safeName := htmlpolicy.SanitizeImportFilename(rawName)
	if err != nil {
		respondImportError(c, "artifact", userID, safeName, err)
		return
	}
	ext := importExt(rawName)
	if ext != ".html" && ext != ".htm" {
		respondImportError(c, "artifact", userID, safeName, &importUserError{status: http.StatusBadRequest, msg: "仅支持 HTML 文件（.html / .htm）", cause: fmt.Errorf("不支持的扩展名 %q", ext)})
		return
	}
	fallbackTitle := safeName
	res, source, err := htmlpolicy.NormalizeBytes(raw, htmlpolicy.Options{
		FallbackTitle: fallbackTitle,
		TitleMaxRunes: htmlpolicy.MaxArtTitleRunes,
	})
	if err != nil {
		respondImportError(c, "artifact", userID, safeName, err)
		return
	}
	title := res.Title
	if title == "" {
		title = htmlpolicy.TruncateTitle(fallbackTitle, htmlpolicy.MaxArtTitleRunes)
	}
	if title == "" {
		title = "未命名页面"
	}
	summary := res.Summary
	if summary == "" {
		summary = htmlpolicy.TruncateTitle(title, htmlpolicy.MaxSummaryRunes)
	}
	warnings := res.Warnings
	if warnings == nil {
		warnings = []htmlpolicy.Warning{}
	}

	// 图片引用：校验归属/文件/≤12 张；无效的从 canonical 里剥掉（src 属性）+ warning。
	ids := res.ImageIDs
	invalid := map[string]bool{}
	validIDs := make([]string, 0, len(ids))
	if len(ids) > 0 {
		assets, err := h.images.Repo().GetByIDsAndUser(c.Request.Context(), ids, userID)
		if err != nil {
			logging.L().Error(fmt.Sprintf("[import] artifact query images user=%s", userID), zap.Error(err))
			view.JSONError(c, http.StatusInternalServerError, "查询图片失败")
			return
		}
		byID := make(map[string]model.ImageAsset, len(assets))
		for i := range assets {
			byID[assets[i].ID] = assets[i]
		}
		for _, id := range ids {
			if len(validIDs) >= htmlpolicy.MaxPageImages {
				invalid[id] = true
				continue
			}
			asset, ok := byID[id]
			if !ok || !h.images.HasFile(&asset) {
				invalid[id] = true
				continue
			}
			validIDs = append(validIDs, id)
		}
	}
	canonical := res.HTML
	if len(invalid) > 0 {
		stripped, remaining, removed, err := htmlpolicy.StripInvalidImageRefs(canonical, invalid)
		if err != nil {
			respondImportError(c, "artifact", userID, safeName, err)
			return
		}
		canonical = stripped
		validIDs = remaining
		if removed > 0 {
			warnings = append(warnings, htmlpolicy.Warning{
				Code:    "removed_invalid_image_ref",
				Message: "已移除无效、无权访问或超过 12 张上限的图片引用",
				Count:   removed,
			})
		}
	}

	a := &model.Artifact{
		ID:             uuid.NewString(),
		UserID:         userID,
		ConversationID: "",
		Title:          title,
		Summary:        summary,
		Tags:           "导入",
		SourceHTML:     source,
	}
	if err := h.repo.SaveCanonical(c.Request.Context(), a, canonical); err != nil {
		logging.L().Error(fmt.Sprintf("[import] save artifact user=%s", userID), zap.Error(err))
		view.JSONError(c, http.StatusInternalServerError, "保存页面失败")
		return
	}
	// pin 图片引用：失败只降级记日志（页面已可用，图片有 MarkReferenced 的 15 天 TTL 兜底）。
	if len(validIDs) > 0 {
		if err := h.refs.Sync(c.Request.Context(), model.ImageOwnerArtifact, a.ID, validIDs); err != nil {
			logging.L().Warn(fmt.Sprintf("[import] artifact sync image refs id=%s", a.ID), zap.Error(err))
		}
		if err := h.images.Repo().MarkReferenced(c.Request.Context(), validIDs, userID); err != nil {
			logging.L().Warn(fmt.Sprintf("[import] artifact mark referenced id=%s", a.ID), zap.Error(err))
		}
	}
	view.JSONOK(c, gin.H{
		"artifact": artifactImportDTO{
			ID:             a.ID,
			Title:          a.Title,
			Summary:        a.Summary,
			Tags:           a.Tags,
			PolicyVersion:  a.PolicyVersion,
			EffectiveJS:    h.effectiveJS(a.PolicyVersion),
			ConversationID: a.ConversationID,
			CreatedAt:      a.CreatedAt,
		},
		"warnings": warnings,
	})
}
