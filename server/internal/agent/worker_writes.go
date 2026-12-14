package agent

import (
	"encoding/json"
	"log"
	"strings"
	"unicode/utf8"

	"xhan-helper/internal/tool"
)

// worker 写操作 → 客户端卡片的副作用清单。
// 只认服务端工具的真实结果（document/html 写），不解析 worker 的 <worker_result> 文本。
const (
	workerWriteKindDocument = "document"
	workerWriteKindHTML     = "html"

	workerWriteActionCreated = "created"
	workerWriteActionUpdated = "updated"

	workerWriteMax        = 20  // 单任务最多带 20 个目标（远超一屏卡片）
	workerWritePreviewMax = 200 // 与客户端 DocumentArtifactProducer 的摘要上限一致
)

// workerWriteDraft — 收集期中间态：tagsSet 区分「显式清空标签」与「本次没带标签」。
type workerWriteDraft struct {
	write   tool.WorkerWrite
	tagsSet bool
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
		if len(drafts) >= workerWriteMax {
			log.Printf("[worker] writes cap reached (%d), drop %s:%s", workerWriteMax, d.write.Kind, d.write.ID)
			continue
		}
		idx[key] = len(drafts)
		drafts = append(drafts, d)
	}
	if len(drafts) == 0 {
		return nil
	}
	out := make([]tool.WorkerWrite, len(drafts))
	for i, d := range drafts {
		out[i] = d.write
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
			log.Printf("[worker] parse document.create args: %v", err)
		}
		if err := json.Unmarshal(l.Result.Data, &data); err != nil {
			log.Printf("[worker] parse document.create result: %v", err)
			return workerWriteDraft{}, false
		}
		if data.ID == "" {
			return workerWriteDraft{}, false
		}
		d := workerWriteDraft{write: tool.WorkerWrite{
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
			log.Printf("[worker] parse document.update result: %v", err)
			return workerWriteDraft{}, false
		}
		if data.ID == "" {
			return workerWriteDraft{}, false
		}
		d := workerWriteDraft{write: tool.WorkerWrite{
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
	}
	return workerWriteDraft{}, false
}

func htmlWorkerWrite(l ToolCallLog) (workerWriteDraft, bool) {
	action := ""
	switch l.Function {
	case "create":
		action = workerWriteActionCreated
	case "patch":
		action = workerWriteActionUpdated
	default:
		return workerWriteDraft{}, false
	}
	var data struct {
		ArtifactID string `json:"artifact_id"`
		Title      string `json:"title"`
		Summary    string `json:"summary"`
	}
	if err := json.Unmarshal(l.Result.Data, &data); err != nil {
		log.Printf("[worker] parse html.%s result: %v", l.Function, err)
		return workerWriteDraft{}, false
	}
	if data.ArtifactID == "" {
		return workerWriteDraft{}, false
	}
	return workerWriteDraft{write: tool.WorkerWrite{
		Kind:    workerWriteKindHTML,
		ID:      data.ArtifactID,
		Action:  action,
		Title:   strings.TrimSpace(data.Title),
		Summary: strings.TrimSpace(data.Summary),
	}}, true
}

// mergeWorkerWrite 同目标后写覆盖：action 以后写为准，非空字段更新；tags 带过即覆盖（含显式清空）。
func mergeWorkerWrite(dst *workerWriteDraft, src workerWriteDraft) {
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
