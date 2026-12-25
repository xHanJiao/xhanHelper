package tool

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"xhan-helper/internal/config"
	"xhan-helper/internal/idgen"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
)

func (t *DocumentTool) listAnnotations(ec *ExecuteContext, args json.RawMessage) *Result {
	var req struct {
		DocumentID string `json:"document_id"`
		Pending    bool   `json:"pending"`
		Limit      *int   `json:"limit"`
		Offset     *int   `json:"offset"`
	}
	if err := decodeArgs(args, &req); err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	if req.DocumentID == "" {
		return &Result{Success: false, Error: "document_id required"}
	}
	limit, offset, errMsg := resolvePaging(req.Limit, req.Offset)
	if errMsg != "" {
		return &Result{Success: false, Error: errMsg}
	}
	// 文档不存在或已在回收站时不暴露批注
	if _, err := t.docRepo.GetByID(ec.Ctx, req.DocumentID, ec.UserID); err != nil {
		return &Result{Success: false, Error: "document not found"}
	}

	var (
		list  []model.DocumentAnnotation
		total int64
		err   error
	)
	if req.Pending {
		list, total, err = t.pendingAnnotations(ec, req.DocumentID, limit, offset)
	} else {
		list, total, err = t.annoRepo.List(ec.Ctx, req.DocumentID, ec.UserID, limit, offset)
	}
	if err != nil {
		return &Result{Success: false, Error: "list annotations: " + err.Error()}
	}

	// 回复摘要 + 每条批注最近若干条回复（一次批量查，无 N+1）
	ids := make([]string, 0, len(list))
	for _, a := range list {
		ids = append(ids, a.ID)
	}
	counts, err := t.replyRepo.CountsByAnnotationIDs(ec.Ctx, ids, ec.UserID)
	if err != nil {
		return &Result{Success: false, Error: "list annotation replies: " + err.Error()}
	}
	recent, err := t.replyRepo.ListRecentByAnnotationIDs(ec.Ctx, ids, ec.UserID, annotationRepliesPreview)
	if err != nil {
		return &Result{Success: false, Error: "list annotation replies: " + err.Error()}
	}

	type replyItem struct {
		Role    string `json:"role"`
		Content string `json:"content"`
		Created string `json:"created_at"`
	}
	type item struct {
		ID               string      `json:"id"`
		Quote            string      `json:"quote"`
		Note             string      `json:"note"`
		Orphaned         bool        `json:"orphaned"`
		Created          string      `json:"created_at"`
		ReplyCount       int64       `json:"reply_count"`
		LastReplyRole    string      `json:"last_reply_role"`
		LastReplyAt      string      `json:"last_reply_at"`
		Replies          []replyItem `json:"replies"`
		RepliesTruncated bool        `json:"replies_truncated"`
	}
	items := make([]item, 0, len(list))
	for _, a := range list {
		reps := recent[a.ID]
		replyItems := make([]replyItem, 0, len(reps))
		for _, rep := range reps {
			replyItems = append(replyItems, replyItem{
				Role:    rep.Role,
				Content: rep.Content,
				Created: rep.CreatedAt.In(config.BJ).Format("2006-01-02 15:04"),
			})
		}
		// recent 按时间正序，末条即最新回复；无回复时留空
		lastRole, lastAt := "", ""
		if n := len(reps); n > 0 {
			lastRole = reps[n-1].Role
			lastAt = reps[n-1].CreatedAt.In(config.BJ).Format("2006-01-02 15:04:05")
		}
		items = append(items, item{
			ID:               a.ID,
			Quote:            a.Quote,
			Note:             a.Note,
			Orphaned:         a.Orphaned,
			Created:          a.CreatedAt.In(config.BJ).Format("2006-01-02 15:04"),
			ReplyCount:       counts[a.ID],
			LastReplyRole:    lastRole,
			LastReplyAt:      lastAt,
			Replies:          replyItems,
			RepliesTruncated: counts[a.ID] > int64(len(replyItems)),
		})
	}

	hint := "note 为空表示用户只划了线没写批注；orphaned 为 true 表示原文已被改写、这条划线已失活；replies 是该批注下已有的讨论；last_reply_role 是该批注最新一条回复的角色"
	if req.Pending {
		hint += "。pending=true 只返回「等待 AI 回复」的批注（note 非空，且没回复或最新一条回复是用户），按最近活跃倒序，用于批量回复 / 继续回应用户追问。注意：只有用户在批注抽屉里的追问会进入批注线程；在主聊天里的追问不会写入线程，因此不在此清单体现"
	}

	data, _ := json.Marshal(map[string]interface{}{
		"annotations": items,
		"total":       total,
		"hint":        hint,
	})
	return &Result{Success: true, Data: data}
}

// pendingAnnotations 返回「等待 AI 回复」的批注：note 非空，且没有回复、或最新一条回复是用户。
// 覆盖「新批注待首答」与「用户追问后待续答」两种场景；按最近活跃（最新回复时间，无回复则批注创建时间）倒序，再分页。
// ponytail: 全量扫描（受单文档批注配额 annotationScanLimit 约束）后在内存过滤，避免 MySQL/SQLite 方言相关 SQL。
func (t *DocumentTool) pendingAnnotations(ec *ExecuteContext, docID string, limit, offset int) ([]model.DocumentAnnotation, int64, error) {
	all, totalAll, err := t.annoRepo.List(ec.Ctx, docID, ec.UserID, annotationScanLimit, 0)
	if err != nil {
		return nil, 0, err
	}
	// 扫描达到上限说明批注数已越过配额（历史/导入数据，或配额被上调），待回复清单会漏项。
	// 这里是有意降级，但必须留痕，不能静默截断。
	if totalAll > int64(len(all)) {
		logging.S().Infof("pendingAnnotations: 扫描达上限 doc=%s user=%s scanned=%d total=%d，待回复清单可能漏项", docID, ec.UserID, len(all), totalAll)
	}
	ids := make([]string, 0, len(all))
	for _, a := range all {
		ids = append(ids, a.ID)
	}
	latest, err := t.replyRepo.LatestByAnnotationIDs(ec.Ctx, ids, ec.UserID)
	if err != nil {
		return nil, 0, err
	}

	activity := func(a model.DocumentAnnotation) time.Time {
		at := a.CreatedAt
		if rep, ok := latest[a.ID]; ok {
			at = rep.CreatedAt
		}
		return at
	}
	pending := make([]model.DocumentAnnotation, 0, len(all))
	for _, a := range all {
		if strings.TrimSpace(a.Note) == "" {
			continue // 纯划线不回复
		}
		if rep, ok := latest[a.ID]; ok && rep.Role != "user" {
			continue // 最新一条已是 AI 回复 → 等用户，不待回复
		}
		pending = append(pending, a)
	}
	sort.SliceStable(pending, func(i, j int) bool {
		return activity(pending[i]).After(activity(pending[j]))
	})

	total := int64(len(pending))
	if limit == 0 || offset >= len(pending) {
		return []model.DocumentAnnotation{}, total, nil
	}
	end := offset + limit
	if end > len(pending) {
		end = len(pending)
	}
	return pending[offset:end], total, nil
}

// replyAnnotation — 向某条批注写入一条 AI 回复（指令/批量路径，Source=chat）。
// 校验批注归属 / content 长度 / 回复数上限（与按钮路径同一套配额）。
func (t *DocumentTool) replyAnnotation(ec *ExecuteContext, args json.RawMessage) *Result {
	var req struct {
		AnnotationID string `json:"annotation_id"`
		Content      string `json:"content"`
	}
	if err := decodeArgs(args, &req); err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	req.Content = strings.TrimSpace(req.Content)
	if req.AnnotationID == "" || req.Content == "" {
		return &Result{Success: false, Error: "annotation_id and content required"}
	}
	if utf8.RuneCountInString(req.Content) > maxAnnotationReplyLen {
		return &Result{Success: false, Error: fmt.Sprintf("回复超长（≤%d 字）", maxAnnotationReplyLen)}
	}

	anno, err := t.annoRepo.GetByID(ec.Ctx, req.AnnotationID, ec.UserID)
	if err != nil {
		return &Result{Success: false, Error: "annotation not found"}
	}
	// ponytail: 该配额校验与按钮路径的 AnnotationReplier.tryKeyedMutex 是两套锁，不互串；
	// 「聊天工具回复 + 按钮回复」并发时最多超出上限一个并发数。量小且两端共用同一上限，先接受。
	n, err := t.replyRepo.CountByAnnotation(ec.Ctx, req.AnnotationID, ec.UserID)
	if err != nil {
		return &Result{Success: false, Error: "count replies: " + err.Error()}
	}
	if n >= maxRepliesPerAnnotation {
		return &Result{Success: false, Error: "该批注回复数量已达上限"}
	}

	rep := model.DocumentAnnotationReply{
		ID:           idgen.Next(),
		AnnotationID: req.AnnotationID,
		DocumentID:   anno.DocumentID,
		UserID:       ec.UserID,
		Role:         "assistant",
		Content:      req.Content,
		Source:       "chat",
	}
	if err := t.replyRepo.CreateBatch(ec.Ctx, []model.DocumentAnnotationReply{rep}); err != nil {
		return &Result{Success: false, Error: "save reply: " + err.Error()}
	}

	data, _ := json.Marshal(map[string]interface{}{
		"id":            rep.ID,
		"annotation_id": rep.AnnotationID,
		"created_at":    rep.CreatedAt.In(config.BJ).Format("2006-01-02 15:04:05"),
	})
	return &Result{Success: true, Data: data}
}
