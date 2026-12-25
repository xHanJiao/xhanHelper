package tool

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"gorm.io/gorm"

	"go.uber.org/zap"
	"xhan-helper/internal/config"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
)

// list — 最近生成的页面（标题 + id + 时间），让模型在「改刚才那页」时能认出目标。
//
// 用户级而不是会话级：换个窗口说「改一下刚才的灵阅」时，那页是在别的会话里生成的，
// 按 conversation_id 过滤会直接查不到（这正是「工具只能写、不知道改啥」的根因）。
func (t *HTMLArtifactTool) list(ec *ExecuteContext, args json.RawMessage) *Result {
	var req struct {
		Limit   int    `json:"limit"`
		Offset  int    `json:"offset"`
		Keyword string `json:"keyword"`
		Tag     string `json:"tag"`
	}
	if err := decodeArgs(args, &req); err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	if req.Limit <= 0 {
		req.Limit = 10
	} else if req.Limit > 30 {
		req.Limit = 30 // 要 30 就给 30，别静默降到默认值
	}
	if req.Offset < 0 {
		req.Offset = 0
	}
	var tags []string
	if tag := strings.TrimSpace(req.Tag); tag != "" {
		tags = []string{tag}
	}
	rows, total, err := t.repo.ListByTags(ec.Ctx, ec.UserID, tags, strings.TrimSpace(req.Keyword), req.Limit, req.Offset)
	if err != nil {
		return &Result{Success: false, Error: fmt.Sprintf("查页面列表失败: %v", err)}
	}
	items := make([]map[string]any, 0, len(rows))
	for _, a := range rows {
		items = append(items, map[string]any{
			"artifact_id": a.ID,
			"title":       a.Title,
			"summary":     a.Summary,
			"tags":        a.Tags,
			"created_at":  a.CreatedAt.In(config.BJ).Format("2006-01-02 15:04"),
		})
	}
	out := map[string]any{"items": items, "total": total}
	// 必填规则上线前生成的老页：提醒模型改到它们时补标签（查不到不影响列表）
	if n, err := t.repo.CountUntagged(ec.Ctx, ec.UserID); err != nil {
		logging.L().Warn(fmt.Sprintf("[html] list count untagged user=%s", ec.UserID), zap.Error(err))
	} else if n > 0 {
		out["untagged"] = n
	}
	return resultJSON(out)
}

// pushHTMLCard — 把已有页面以卡片形式推到当前聊天（只读）。
func (t *HTMLArtifactTool) pushHTMLCard(ec *ExecuteContext, args json.RawMessage) *Result {
	var req struct {
		ArtifactID string `json:"artifact_id"`
	}
	if err := decodeArgs(args, &req); err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	req.ArtifactID = strings.TrimSpace(req.ArtifactID)
	if req.ArtifactID == "" {
		return &Result{Success: false, Error: "artifact_id 必填"}
	}
	a, err := t.repo.GetMeta(ec.Ctx, ec.UserID, req.ArtifactID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return &Result{Success: false, Error: "页面不存在或已被删除"}
		}
		logging.L().Error(fmt.Sprintf("[html] push_card user=%s artifact=%s", ec.UserID, req.ArtifactID), zap.Error(err))
		return &Result{Success: false, Error: "读取页面失败"}
	}
	return resultJSON(map[string]any{
		"artifact_id": a.ID,
		"type":        model.ArtifactTypeHTML,
		"title":       a.Title,
		"summary":     a.Summary,
	})
}

// listTags — 灵阅用过的标签（按次数降序），避免模型造同义词。
func (t *HTMLArtifactTool) listTags(ec *ExecuteContext, args json.RawMessage) *Result {
	if err := decodeArgs(args, &struct{}{}); err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	tags, err := t.repo.ListTags(ec.Ctx, ec.UserID)
	if err != nil {
		logging.L().Error(fmt.Sprintf("[html] list_tags user=%s", ec.UserID), zap.Error(err))
		return &Result{Success: false, Error: fmt.Sprintf("查标签失败: %v", err)}
	}
	return resultJSON(map[string]any{"tags": tags})
}

// delete — 软删（灵阅无回收站，见 design §9.7）。越权/已删 id 静默跳过，返回 missing 说清楚。
func (t *HTMLArtifactTool) delete(ec *ExecuteContext, args json.RawMessage) *Result {
	var req struct {
		ArtifactIDs []string `json:"artifact_ids"`
	}
	if err := decodeArgs(args, &req); err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	seen := make(map[string]bool, len(req.ArtifactIDs))
	ids := make([]string, 0, len(req.ArtifactIDs))
	for _, id := range req.ArtifactIDs {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return &Result{Success: false, Error: "artifact_ids 必填，至少给一个页面 id（html.list 可查）"}
	}
	if len(ids) > 100 {
		return &Result{Success: false, Error: fmt.Sprintf("一次最多删 100 页（收到 %d 个）", len(ids))}
	}
	// 先查哪些 id 真的属于该用户且还在，再把它们删掉：
	// 越权/已删的 id 只进 missing，不会被算成「删成功」。
	existing, err := t.repo.ExistingIDs(ec.Ctx, ec.UserID, ids)
	if err != nil {
		logging.L().Error(fmt.Sprintf("[html] delete existing ids user=%s", ec.UserID), zap.Error(err))
		return &Result{Success: false, Error: fmt.Sprintf("查页面失败: %v", err)}
	}
	alive := make(map[string]bool, len(existing))
	for _, id := range existing {
		alive[id] = true
	}
	missing := make([]string, 0)
	for _, id := range ids {
		if !alive[id] {
			missing = append(missing, id)
		}
	}

	n, err := t.repo.DeleteMany(ec.Ctx, ec.UserID, existing)
	if err != nil {
		logging.L().Error(fmt.Sprintf("[html] delete user=%s", ec.UserID), zap.Error(err))
		return &Result{Success: false, Error: fmt.Sprintf("删除页面失败: %v", err)}
	}
	// 灵阅无回收站：软删即终态，引用直接解绑（漏掉的由下一轮图片清理的 Prune 对账）
	if err := t.refs.Unpin(ec.Ctx, model.ImageOwnerArtifact, existing); err != nil {
		logging.L().Warn(fmt.Sprintf("[html] unpin image refs user=%s", ec.UserID), zap.Error(err))
	}
	out := map[string]any{"deleted": n}
	if len(missing) > 0 {
		out["missing"] = missing
	}
	return resultJSON(out)
}
