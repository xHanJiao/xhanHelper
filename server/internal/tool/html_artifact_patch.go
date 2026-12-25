package tool

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"gorm.io/gorm"

	"go.uber.org/zap"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/util/htmlpatch"
	"xhan-helper/internal/util/htmlpolicy"
	"xhan-helper/internal/util/htmlsanitize"
)

// patch — 按块或样式做局部修改，不重传整页（docs/design/html-artifact/fine-grained-edit.md）。
func (t *HTMLArtifactTool) patch(ec *ExecuteContext, args json.RawMessage) *Result {
	var req struct {
		ArtifactID string `json:"artifact_id"`
		Ops        []struct {
			NID   string  `json:"nid"`
			Hash  string  `json:"hash"`
			Text  *string `json:"text"`
			Image *string `json:"image"`
			HTML  *string `json:"html"`
			Outer *string `json:"outer"`
			Alt   *string `json:"alt"`
		} `json:"ops"`
		Insert []struct {
			After string `json:"after"`
			Hash  string `json:"hash"`
			HTML  string `json:"html"`
		} `json:"insert"`
		Remove []struct {
			NID  string `json:"nid"`
			Hash string `json:"hash"`
		} `json:"remove"`
		Style     *string `json:"style"`
		StyleHash string  `json:"style_hash"`
		Title     *string `json:"title"`
		Summary   *string `json:"summary"`
		Tags      *string `json:"tags"`
	}
	if err := decodeArgs(args, &req); err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	id := strings.TrimSpace(req.ArtifactID)
	if id == "" {
		return &Result{Success: false, Error: "artifact_id 必填（先用 html.list 查）"}
	}
	if len(req.Ops) == 0 && len(req.Insert) == 0 && len(req.Remove) == 0 && req.Style == nil && req.Title == nil && req.Summary == nil && req.Tags == nil {
		return &Result{Success: false, Error: "ops / insert / remove / style / title / summary / tags 至少给一个"}
	}
	if len(req.Ops) > maxPatchOps {
		return &Result{Success: false, Error: fmt.Sprintf("一次最多改 %d 个块（收到 %d 个）", maxPatchOps, len(req.Ops))}
	}
	if len(req.Insert) > htmlpatch.MaxInsertOps {
		return &Result{Success: false, Error: fmt.Sprintf("一次最多插入 %d 段（收到 %d 段）", htmlpatch.MaxInsertOps, len(req.Insert))}
	}
	if len(req.Remove) > htmlpatch.MaxRemoveOps {
		return &Result{Success: false, Error: fmt.Sprintf("一次最多删 %d 块（收到 %d 块）", htmlpatch.MaxRemoveOps, len(req.Remove))}
	}
	if req.Style != nil && len(*req.Style) > maxStyleBytes {
		return &Result{Success: false, Error: fmt.Sprintf("样式太长（%d 字节，上限 %d）", len(*req.Style), maxStyleBytes)}
	}
	// 标题/摘要：不传＝沿用旧页；传空串不算「清空」（两列都不允许空），直接拒绝。
	var titleParam, summaryParam *string
	if req.Title != nil {
		v := strings.TrimSpace(*req.Title)
		if v == "" {
			return &Result{Success: false, Error: "title 不能为空；不想改标题就别传 title"}
		}
		if utf8.RuneCountInString(v) > maxArtifactTitleLen {
			return &Result{Success: false, Error: fmt.Sprintf("title 超过 %d 字", maxArtifactTitleLen)}
		}
		titleParam = &v
	}
	if req.Summary != nil {
		v := strings.TrimSpace(*req.Summary)
		if v == "" {
			return &Result{Success: false, Error: "summary 不能为空；不想改摘要就别传 summary"}
		}
		if utf8.RuneCountInString(v) > maxArtifactSumLen {
			return &Result{Success: false, Error: fmt.Sprintf("summary 超过 %d 字", maxArtifactSumLen)}
		}
		summaryParam = &v
	}

	a, err := t.repo.GetForRead(ec.Ctx, ec.UserID, id)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return &Result{Success: false, Error: fmt.Sprintf("读不到页面 %s（可能已被删除）；先用 html.list 看看还有哪些", id)}
		}
		logging.L().Error(fmt.Sprintf("[html] patch id=%s user=%s", id, ec.UserID), zap.Error(err))
		return &Result{Success: false, Error: fmt.Sprintf("读页面失败: %v", err)}
	}
	src := a.SourceHTML
	hasStructure := len(req.Ops) > 0 || len(req.Insert) > 0 || len(req.Remove) > 0
	if src == "" && (hasStructure || req.Style != nil) {
		// 只有改元数据（title/summary/tags）不需要原文；改内容只能整页重建（create 带 artifact_id）
		return &Result{Success: false, Error: "这页是早期格式（没有原文），没法按块改；改标签/标题/摘要可以直接传，改内容请整页重建"}
	}
	if req.Style != nil && strings.TrimSpace(req.StyleHash) == "" {
		// 页面本来没有 <style> 时允许新建；有旧样式就必须带 hash，否则并发改会互相覆盖
		_, hash, err := htmlpatch.Style(src)
		if err != nil {
			return &Result{Success: false, Error: fmt.Sprintf("读取样式失败: %v", err)}
		}
		if hash != "" {
			return &Result{Success: false, Error: "改样式必须带 style_hash；先 html.get(view=\"style\") 拿 CSS 和 hash"}
		}
	}

	newSrc := src
	var changed []string
	if hasStructure {
		edit := htmlpatch.Edit{
			Ops:     make([]htmlpatch.Op, 0, len(req.Ops)),
			Inserts: make([]htmlpatch.InsertOp, 0, len(req.Insert)),
			Removes: make([]htmlpatch.RemoveOp, 0, len(req.Remove)),
		}
		for _, o := range req.Ops {
			edit.Ops = append(edit.Ops, htmlpatch.Op{
				NID:   strings.TrimSpace(o.NID),
				Hash:  strings.TrimSpace(o.Hash),
				Text:  o.Text,
				Image: o.Image,
				HTML:  o.HTML,
				Outer: o.Outer,
				Alt:   o.Alt,
			})
		}
		for _, ins := range req.Insert {
			edit.Inserts = append(edit.Inserts, htmlpatch.InsertOp{
				After: strings.TrimSpace(ins.After),
				Hash:  strings.TrimSpace(ins.Hash),
				HTML:  ins.HTML,
			})
		}
		for _, rm := range req.Remove {
			edit.Removes = append(edit.Removes, htmlpatch.RemoveOp{
				NID:  strings.TrimSpace(rm.NID),
				Hash: strings.TrimSpace(rm.Hash),
			})
		}
		newSrc, changed, err = htmlpatch.ApplyEditWithPolicy(newSrc, edit, htmlpolicy.PolicyVersion(a.PolicyVersion))
		if err != nil {
			return &Result{Success: false, Error: patchErrorMessage(err)}
		}
	}
	if req.Style != nil {
		newSrc, err = htmlpatch.ReplaceStyle(newSrc, *req.Style, strings.TrimSpace(req.StyleHash))
		if err != nil {
			return &Result{Success: false, Error: patchErrorMessage(err)}
		}
	}
	// 两处返回同一组字段（没有 tip 的幂等分支也不例外）；title/summary 取本次新值，
	// 让客户端卡片就地更新。
	titleOut, summaryOut := a.Title, a.Summary
	if titleParam != nil {
		titleOut = *titleParam
	}
	if summaryParam != nil {
		summaryOut = *summaryParam
	}
	patchResult := func(tagsOut string, pageBytes int, changedNow bool, tip string) *Result {
		inserted, removed := len(req.Insert), len(req.Remove)
		updated := changed
		if !changedNow {
			inserted, removed, updated = 0, 0, nil // 幂等重放：这一轮什么都没做
		}
		out := map[string]any{
			"artifact_id":   id,
			"title":         titleOut,
			"summary":       summaryOut,
			"tags":          tagsOut,
			"updated":       updated,
			"inserted":      inserted,
			"removed":       removed,
			"style_updated": req.Style != nil,
			"page_bytes":    pageBytes,
		}
		if tip != "" {
			out["tip"] = tip
		}
		return resultJSON(out)
	}

	// 标签先校验：必填 1–5 个，传空串＝想清空，直接拒绝（每页至少一个标签）。
	tagsOut := a.Tags
	tagsChanged := false
	if req.Tags != nil {
		v, msg := validateArtifactTags(*req.Tags)
		if msg != "" {
			return &Result{Success: false, Error: msg}
		}
		tagsOut = v
		tagsChanged = v != a.Tags
	}
	// 只有显式传了才写这一列；不传就完全不碰，避免把并发改的结果静默写回旧值。
	var tagsArg *string
	if req.Tags != nil {
		tagsArg = &tagsOut
	}

	if newSrc == src {
		if !tagsChanged && titleParam == nil && summaryParam == nil {
			// 幂等重放（同一个 patch 又来一次）：内容没变，直接当成功
			return patchResult(a.Tags, len(src), false, "")
		}
		ok, err := t.repo.SetMeta(ec.Ctx, ec.UserID, id, titleParam, summaryParam, tagsArg)
		if err != nil {
			logging.L().Error(fmt.Sprintf("[html] patch meta id=%s user=%s", id, ec.UserID), zap.Error(err))
			return &Result{Success: false, Error: fmt.Sprintf("保存标题/摘要/标签失败: %v", err)}
		}
		if !ok {
			return &Result{Success: false, Error: "页面已变（另一处删除了它），请重新 html.list 确认"}
		}
		// tip 按实际改了什么拼，别让同一次里的标签变更在提示语里消失
		changedParts := make([]string, 0, 3)
		if titleParam != nil {
			changedParts = append(changedParts, "标题")
		}
		if summaryParam != nil {
			changedParts = append(changedParts, "摘要")
		}
		if tagsChanged {
			changedParts = append(changedParts, "标签")
		}
		tip := "已更新" + strings.Join(changedParts, "、")
		if titleParam != nil || summaryParam != nil {
			tip += "；正文不用重传"
		}
		return patchResult(tagsOut, len(src), false, tip)
	}

	// 重新清洗（保留 image:<id> 引用）：patch 改的是原文，成品也要跟着重算；v0 老页保持 v0 清洗。
	clean, imageIDs, err := t.preparePageForPolicy(ec, newSrc, htmlpolicy.PolicyVersion(a.PolicyVersion))
	if err != nil {
		if errors.Is(err, htmlsanitize.ErrTooShort) {
			return &Result{Success: false, Error: "删完这页就空了（不足 200 字节）：至少留一块，或用 create 重建整页"}
		}
		return &Result{Success: false, Error: err.Error()}
	}

	// 同一页面的「写正文 + 同步引用」串行化（与 create 共用 keyed lock）
	// shortcut: 进程内锁，单实例部署够用；多实例要换成 DB 行锁（按 artifact id）。
	unlock := t.writeMu.lock(id)
	defer unlock()

	// 只有显式传了才把元数据并进这次 UPDATE；不传就完全不碰那一列，
	// 避免把并发「只改元数据」的结果静默写回旧值。
	ok, err := t.repo.UpdateCanonicalIfSourceUnchanged(ec.Ctx, ec.UserID, id, src, clean, newSrc, titleParam, summaryParam, tagsArg)
	if err != nil {
		logging.L().Error(fmt.Sprintf("[html] patch save id=%s user=%s", id, ec.UserID), zap.Error(err))
		return &Result{Success: false, Error: fmt.Sprintf("保存页面失败: %v", err)}
	}
	if !ok {
		return &Result{Success: false, Error: "页面已变（另一处改过或已删除），请重新 html.get 拿新 nid/hash"}
	}
	// 内容变了，引用集合要跟着换（删掉的图解绑、新加的图 pin 住）
	t.syncImageRefs(ec, id, imageIDs)
	tip := "已只改这一块；下次改文字继续用 patch，不要重传整页"
	structureChanged := len(req.Insert) > 0 || len(req.Remove) > 0
	for _, o := range req.Ops {
		if o.HTML != nil || o.Outer != nil {
			structureChanged = true
		}
	}
	if structureChanged {
		// 增删/替换子树之后 nid 会顺移（content hash 没变，变的是「第几块」），旧 nid/hash 配对失效
		tip = "已改结构；块编号已重排，继续改请重新 get(view=\"outline\") 或 get(view=\"tree\") 拿新 nid/hash，不要重传整页"
	}
	if tagsOut == "" {
		// 存量老页：内容照改，但提醒这一次或下一次把必填标签补上
		tip += "；这页还没有标签，下次 patch 时带上 tags（1–5 个）"
	}
	return patchResult(tagsOut, len(newSrc), true, tip)
}

// patchErrorMessage — 把 htmlpatch 的错误翻成模型能照着自愈的话。
func patchErrorMessage(err error) string {
	switch {
	case errors.Is(err, htmlpatch.ErrHashMismatch):
		return "页面已变（另一处改过），请重新 html.get 拿新 nid/hash"
	case errors.Is(err, htmlpatch.ErrStyleHash):
		return "样式已变（另一处改过），请重新 html.get(view=\"style\")"
	case errors.Is(err, htmlpatch.ErrRichBlock):
		return fmt.Sprintf("%v；用 ops.html 传完整内联 HTML（保留 span/a 等格式），不要用 text", err)
	case errors.Is(err, htmlpatch.ErrNoSuchBlock):
		return fmt.Sprintf("%v；先用 html.get(view=\"outline\") 看现有块", err)
	case errors.Is(err, htmlpatch.ErrNoHead):
		return err.Error() + "；只能 view=\"full\" 后整页改"
	case errors.Is(err, htmlpatch.ErrEditConflict):
		return fmt.Sprintf("%v；把外层替换/删除和里面的修改分成两次 patch", err)
	case errors.Is(err, htmlpatch.ErrBadFragment):
		return err.Error()
	case errors.Is(err, htmlpatch.ErrBadAnchor):
		return fmt.Sprintf("%v；换个有父容器的块当锚点", err)
	case errors.Is(err, htmlpatch.ErrTextTooLong),
		errors.Is(err, htmlpatch.ErrDuplicateNID),
		errors.Is(err, htmlpatch.ErrMixedOp),
		errors.Is(err, htmlpatch.ErrNotTextBlock),
		errors.Is(err, htmlpatch.ErrNotImageBlock),
		errors.Is(err, htmlpatch.ErrNoInner),
		errors.Is(err, htmlpatch.ErrBadImageRef):
		return err.Error()
	default:
		return fmt.Sprintf("修改页面失败: %v", err)
	}
}
