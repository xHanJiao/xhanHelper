package agent

import (
	"encoding/json"
	"strings"
	"unicode/utf8"

	"fmt"
	"go.uber.org/zap"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/tool"
)

// worker 写操作 → 客户端卡片的副作用清单。
// 只认服务端工具的真实结果（document/html 写），不解析 worker 的 <worker_result> 文本。
const (
	workerWriteKindDocument = "document"
	workerWriteKindHTML     = "html"

	workerWriteActionCreated = "created"
	workerWriteActionUpdated = "updated"
	workerWriteActionPushed  = "pushed"

	workerWriteMax        = 20  // 单任务最多带 20 个真实写目标（远超一屏卡片）
	workerPushMax         = 10  // 纯 push_card 单独配额：防止 20 次推卡挤掉真实写
	workerWritePreviewMax = 200 // 与客户端 DocumentArtifactProducer 的摘要上限一致
)

// workerWriteDraft — 收集期中间态：tagsSet 区分「显式清空标签」与「本次没带标签」；
// hasWrite 标记该目标是否经过真实写（create/update），用于真实写与纯 push 分池配额。
type workerWriteDraft struct {
	write    tool.WorkerWrite
	tagsSet  bool
	hasWrite bool
}

// collectWorkerWrites 从子任务真实工具日志里提炼用户可见副作用。
// 只认成功的写操作；同一目标多次写合并成一条（后写覆盖），保持首次出现顺序。
func collectWorkerWrites(logs []ToolCallLog) []tool.WorkerWrite {
	if len(logs) == 0 {
		return nil
	}
	drafts := make([]workerWriteDraft, 0, 4)
	idx := make(map[string]int)
	for _, l := range logs {
		if l.Result == nil || !l.Result.Success || len(l.Result.Data) == 0 {
			continue
		}
		d, ok := workerWriteFromLog(l)
		if !ok {
			continue
		}
		key := d.write.Kind + "|" + d.write.ID
		if i, exists := idx[key]; exists {
			mergeWorkerWrite(&drafts[i], d)
			continue
		}
		idx[key] = len(drafts)
		drafts = append(drafts, d)
	}
	if len(drafts) == 0 {
		return nil
	}
	// 先合并全量日志再按池筛配额：真实写优先保留（20），纯 push 单独上限（10）。
	out := make([]tool.WorkerWrite, 0, len(drafts))
	writesUsed, pushesUsed := 0, 0
	for _, d := range drafts {
		if d.hasWrite {
			if writesUsed >= workerWriteMax {
				logging.S().Warnf("[worker] writes cap reached (%d), drop %s:%s", workerWriteMax, d.write.Kind, d.write.ID)
				continue
			}
			writesUsed++
		} else {
			if pushesUsed >= workerPushMax {
				logging.S().Warnf("[worker] push cap reached (%d), drop %s:%s", workerPushMax, d.write.Kind, d.write.ID)
				continue
			}
			pushesUsed++
		}
		out = append(out, d.write)
	}
	return out
}

// workerWriteFromLog 只把「写文档 / 写灵阅」转成副作用；读操作（get/list）不出卡片。
func workerWriteFromLog(l ToolCallLog) (workerWriteDraft, bool) {
	switch l.Tool {
	case "document":
		return documentWorkerWrite(l)
	case "html":
		return htmlWorkerWrite(l)
	}
	return workerWriteDraft{}, false
}

func documentWorkerWrite(l ToolCallLog) (workerWriteDraft, bool) {
	switch l.Function {
	case "create_document":
		var args struct {
			Title   string  `json:"title"`
			Content string  `json:"content"`
			Tags    *string `json:"tags"`
		}
		var data struct {
			ID    string `json:"id"`
			Title string `json:"title"`
		}
		if err := json.Unmarshal(l.Args, &args); err != nil {
			// 入参解析失败只丢 preview/tags；data 的 id/title 仍是权威，卡片不该整张丢。
			logging.L().Warn("[worker] parse document.create args", zap.Error(err))
		}
		if err := json.Unmarshal(l.Result.Data, &data); err != nil {
			logging.L().Warn("[worker] parse document.create result", zap.Error(err))
			return workerWriteDraft{}, false
		}
		if data.ID == "" {
			return workerWriteDraft{}, false
		}
		d := workerWriteDraft{hasWrite: true, write: tool.WorkerWrite{
			Kind:    workerWriteKindDocument,
			ID:      data.ID,
			Action:  workerWriteActionCreated,
			Title:   firstNonEmpty(data.Title, args.Title),
			Preview: workerPreview(args.Content),
		}}
		if args.Tags != nil {
			d.tagsSet = true
			tags := strings.TrimSpace(*args.Tags)
			d.write.Tags = &tags
		}
		return d, true

	case "update_document":
		var data struct {
			ID      string  `json:"id"`
			Title   *string `json:"title"`
			Tags    *string `json:"tags"`
			Preview *string `json:"preview"`
		}
		if err := json.Unmarshal(l.Result.Data, &data); err != nil {
			logging.L().Warn("[worker] parse document.update result", zap.Error(err))
			return workerWriteDraft{}, false
		}
		if data.ID == "" {
			return workerWriteDraft{}, false
		}
		d := workerWriteDraft{hasWrite: true, write: tool.WorkerWrite{
			Kind:   workerWriteKindDocument,
			ID:     data.ID,
			Action: workerWriteActionUpdated,
		}}
		if data.Title != nil {
			d.write.Title = *data.Title
		}
		if data.Tags != nil {
			d.tagsSet = true
			tags := strings.TrimSpace(*data.Tags)
			d.write.Tags = &tags
		}
		if data.Preview != nil {
			d.write.Preview = workerPreview(*data.Preview)
		}
		return d, true

	case "push_card":
		var data struct {
			ID      string `json:"id"`
			Title   string `json:"title"`
			Tags    string `json:"tags"`
			Preview string `json:"preview"`
		}
		if err := json.Unmarshal(l.Result.Data, &data); err != nil {
			logging.L().Warn("[worker] parse document.push_card result", zap.Error(err))
			return workerWriteDraft{}, false
		}
		if data.ID == "" {
			return workerWriteDraft{}, false
		}
		tags := strings.TrimSpace(data.Tags)
		return workerWriteDraft{
			tagsSet: true,
			write: tool.WorkerWrite{
				Kind:    workerWriteKindDocument,
				ID:      data.ID,
				Action:  workerWriteActionPushed,
				Title:   data.Title,
				Tags:    &tags,
				Preview: workerPreview(data.Preview),
			},
		}, true
	}
	return workerWriteDraft{}, false
}

func htmlWorkerWrite(l ToolCallLog) (workerWriteDraft, bool) {
	action := ""
	hasWrite := false
	switch l.Function {
	case "create":
		action = workerWriteActionCreated
		hasWrite = true
	case "patch":
		action = workerWriteActionUpdated
		hasWrite = true
	case "push_card":
		action = workerWriteActionPushed
	default:
		return workerWriteDraft{}, false
	}
	var data struct {
		ArtifactID string `json:"artifact_id"`
		Title      string `json:"title"`
		Summary    string `json:"summary"`
	}
	if err := json.Unmarshal(l.Result.Data, &data); err != nil {
		logging.L().Warn(fmt.Sprintf("[worker] parse html.%s result", l.Function), zap.Error(err))
		return workerWriteDraft{}, false
	}
	if data.ArtifactID == "" {
		return workerWriteDraft{}, false
	}
	return workerWriteDraft{hasWrite: hasWrite, write: tool.WorkerWrite{
		Kind:    workerWriteKindHTML,
		ID:      data.ArtifactID,
		Action:  action,
		Title:   strings.TrimSpace(data.Title),
		Summary: strings.TrimSpace(data.Summary),
	}}, true
}

// mergeWorkerWrite 同目标后写覆盖：action 以后写为准，非空字段更新；tags 带过即覆盖（含显式清空）。
func mergeWorkerWrite(dst *workerWriteDraft, src workerWriteDraft) {
	dst.hasWrite = dst.hasWrite || src.hasWrite
	dst.write.Action = src.write.Action
	if src.write.Title != "" {
		dst.write.Title = src.write.Title
	}
	if src.tagsSet {
		dst.write.Tags = src.write.Tags
		dst.tagsSet = true
	}
	if src.write.Preview != "" {
		dst.write.Preview = src.write.Preview
	}
	if src.write.Summary != "" {
		dst.write.Summary = src.write.Summary
	}
}

// workerPreview 折叠空白 + 截 200 字，避免把整篇正文塞进 SSE 事件。
func workerPreview(raw string) string {
	collapsed := strings.Join(strings.Fields(raw), " ")
	if collapsed == "" {
		return ""
	}
	if utf8.RuneCountInString(collapsed) <= workerWritePreviewMax {
		return collapsed
	}
	return string([]rune(collapsed)[:workerWritePreviewMax]) + "..."
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}
