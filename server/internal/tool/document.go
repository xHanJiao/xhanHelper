package tool

import (
	"encoding/json"
	"fmt"

	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

const (
	// maxDocumentContentLen 单篇文档正文上限（字）。超长会被拒绝，请拆分成多篇文档。
	maxDocumentContentLen = 500000
	// maxDocumentTitleLen 文档标题上限（字）。超出会被拒绝。
	maxDocumentTitleLen = 50
	// defaultDocWindowLen get_document 默认返回的窗口大小（字）。
	defaultDocWindowLen = 3000
	// maxDocWindowLen get_document 单次窗口上限（字），对齐客户端工具注入预算。
	maxDocWindowLen = 20000
	// maxDocOutlineEntries outline 最多返回的标题条数。
	maxDocOutlineEntries = 12
	// maxDocOutlineTitleLen outline 单条标题截断长度（字）。
	maxDocOutlineTitleLen = 30
	// defaultDocPageSize 列表/查询类函数的默认每页条数。
	defaultDocPageSize = 20
	// maxDocPageSize 列表/查询类函数的每页条数上限，超限报错；压制单次大输出。
	maxDocPageSize = 50
	// docPreviewLen list/query 的 preview（正文摘要）截断长度（字）。
	docPreviewLen = 100
	// maxAnnotationReplyLen 单条批注回复上限（字），与 controller 侧一致。
	maxAnnotationReplyLen = 4000
	// maxRepliesPerAnnotation 单条批注回复条数上限。
	maxRepliesPerAnnotation = 100
	// annotationRepliesPreview list_annotations 每条批注回带回复的条数上限。
	annotationRepliesPreview = 20
	// annotationScanLimit 「待回复」清单的全量扫描上限，对齐 controller 单文档批注配额（maxAnnotationsPerDoc=500）。
	annotationScanLimit = 500
)

// docAudienceParamDesc create/update 共用的 audience 参数说明：把「读者是谁」这条唯一判据写死，
// 避免模型按可见性/length 猜。
const docAudienceParamDesc = "文档读者层级，必填判断：给用户阅读的成品填 finished；给助手后续工作用的材料（调研底稿、交接、采集清单、证据池）填 internal。internal 默认不出现在用户列表，但工具检索/读取、拿到链接仍可见。"

// docBodyHint create/update 共用的正文口径：文档是成品，不是这次对话的纪要。
// 用户没要求保留过程时，模型很容易把讨论细节整段搬进去，所以把判据写在落笔处。
const docBodyHint = "正文只写最终结果：结论、选它的理由（含为什么没选别的方案）、怎么用。不写成讨论纪要——不写谁在什么时候说了什么、不复述讨论经过与来回修改的痕迹、不出现「刚才」「我们讨论到」「本轮」这类对话残留；没定的事等定了再写，读者应能脱离这段对话独立读懂。internal 材料可保留工作要点（走过的路、待办），但同样只记要点，不转述对话原话。"

// docWindowHint 大文档窗口读的固定提示，防止整读整写浪费 token。
const docWindowHint = "文档较长，仅返回部分内容。继续读请传 char_offset；修改请用 old_text/new_text 局部替换，不要整读整写。"

// docLinkHint 内部跳链约定：客户端拦截 xhanhelper://document/<id> 并跳到该文档。
// id 必须真实存在（先查再写），编造的 id 点开只会报错。
const docLinkHint = "正文中引用其他文档时，写成 [文档标题](xhanhelper://document/<文档id>)；id 必须先用 query_documents 或 list_documents 查到，禁止编造。"

// pushCardDesc 四个工具 push_card 共用：写明只在用户要卡片/可点入口时调用，避免每次提到记录都推卡。
const pushCardDesc = "把一条已有记录以卡片形式推到当前聊天（只读，不改数据）。只在用户明确要看某条内容的卡片/可点入口，或模型确实要在回复里给出可点入口时调用；普通查询、刚创建/修改（已有自动出卡）都不必再 push；不知道 id 时先用列表/检索函数找；不要为了出卡去修改或新建记录。"

// DocumentTool — 文档管理工具。仅在用户明确要求时使用，不要主动创建。
type DocumentTool struct {
	docRepo   *service.DocumentRepo
	annoRepo  *service.DocumentAnnotationRepo
	replyRepo *service.DocumentAnnotationReplyRepo
	imageRepo *service.ImageAssetRepo
	// refs 记录文档对图片的引用（image_refs），决定图片在文档存活期间不被清理。
	refs *service.ImageRefRepo
	// mu 按文档 ID 串行化「读快照→局部替换→整列写回」，避免并发 update 互相覆盖。
	mu keyedMutex
}

func NewDocumentTool(docRepo *service.DocumentRepo, annoRepo *service.DocumentAnnotationRepo, replyRepo *service.DocumentAnnotationReplyRepo, imageRepo *service.ImageAssetRepo, refs *service.ImageRefRepo) *DocumentTool {
	return &DocumentTool{docRepo: docRepo, annoRepo: annoRepo, replyRepo: replyRepo, imageRepo: imageRepo, refs: refs}
}

func (t *DocumentTool) Name() string { return "document" }

func (t *DocumentTool) Description() string {
	return "管理用户的结构化 Markdown 文档。逐日流水/台账（睡眠、体重、饮酒、运动、时间日志等按天记的读数）归这里：先查有没有对应台账，有就追加、没有就建一篇。用户明确要求生成/保存/修改/查询/删除文章、报告、总结等时也用这里。除流水台账外，不要主动创建或修改文档。创建时必须声明 audience：给用户读的成品填 finished，供助手后续工作用的材料（调研底稿、交接、采集清单、证据池）填 internal；internal 默认不出现在用户列表，但工具检索/读取仍可见。需要配图时用 image.list_images 浏览、或用 image.search_images 按描述搜（关键词/语义），把返回的 markdown 原样嵌入正文（如图片描述为空，说明尚未生成，可稍后重试）。" + docBodyHint + docLinkHint
}

func (t *DocumentTool) Catalog() (CatalogEntry, bool) {
	return CatalogEntry{
		ShortDesc: "文档。写/查/改/删 Markdown 文档，看用户划的线和批注。逐日流水/台账归这里（有就追加、没有就建）；其余用户明确要求才用。创建时须声明 audience（finished=给用户读 / internal=给助手后续用）。",
		Funcs:     []string{"get_document", "update_document", "list_annotations", "create_document"},
		Others:    "删除、文档列表、标签 等",
		Groups:    []string{WorkerGroupContent},
	}, true
}

func (t *DocumentTool) Functions() []FuncSchema {
	return []FuncSchema{
		{
			Name:        "create_document",
			Display:     "创建文档",
			Description: "创建一篇新的 Markdown 文档。仅当用户明确说写一篇、生成文档、保存为文档、总结成文章等时调用。" + docLinkHint,
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"title":    map[string]interface{}{"type": "string", "description": fmt.Sprintf("文档标题，≤%d 字，超长会被拒绝", maxDocumentTitleLen)},
					"content":  map[string]interface{}{"type": "string", "description": fmt.Sprintf("Markdown 格式的文档正文，≤%d 字，超长会被拒绝（请拆分成多篇）。", maxDocumentContentLen) + docBodyHint},
					"tags":     map[string]interface{}{"type": "string", "description": "逗号分隔的标签（半角逗号），用于分类检索，如 技术,Go,后端；自动去重"},
					"audience": map[string]interface{}{"type": "string", "enum": []string{model.DocumentAudienceFinished, model.DocumentAudienceInternal}, "description": docAudienceParamDesc},
				},
				"required": []string{"title", "content", "audience"},
			},
		},
		{
			Name:        "get_document",
			Display:     "获取文档",
			Description: fmt.Sprintf("获取文档内容（按窗口返回，默认前 %d 字）。长文档会附带 outline（标题+偏移）并提示续读方式：先看 outline 定位，再用 char_offset 读需要的片段，不要反复整读。修改文档前只需读相关片段即可。", defaultDocWindowLen),
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"id":          map[string]interface{}{"type": "string", "description": "文档 ID"},
					"char_offset": map[string]interface{}{"type": "integer", "description": "从第几个字符开始读（0 起，默认 0）"},
					"char_limit":  map[string]interface{}{"type": "integer", "description": fmt.Sprintf("本次返回的最大字符数，默认 %d，上限 %d", defaultDocWindowLen, maxDocWindowLen)},
				},
				"required": []string{"id"},
			},
		},
		{
			Name:        "list_annotations",
			Display:     "查看划线批注",
			Description: "查看用户在文档正文上划的线和写的批注。修改文档前先看一眼，能避开用户标出来的段落，改完也不容易把划线弄失活。note 为空表示用户只划了线没写批注。传 pending=true 只返回「等待 AI 回复」的批注（用户写了批注，且还没被回复、或用户又追问了），按最近活跃倒序——用于批量回复 / 继续回应用户的追问。注意：只有用户在批注抽屉里的追问会写进批注线程；在主聊天里说的追问不会写入线程，因而不会出现在 pending 清单里。",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"document_id": map[string]interface{}{"type": "string", "description": "文档 ID"},
					"pending":     map[string]interface{}{"type": "boolean", "description": "只返回等待 AI 回复的批注（note 非空，且无回复或最新一条回复是用户），按最近活跃倒序；用于批量回复 / 继续回应用户追问。默认 false 返回全部"},
					"limit":       map[string]interface{}{"type": "integer", "description": fmt.Sprintf("每页条数，默认 %d，上限 %d；传 0 只取总数返回空列表", defaultDocPageSize, maxDocPageSize)},
					"offset":      map[string]interface{}{"type": "integer", "description": "偏移量，默认 0，不能为负"},
				},
				"required": []string{"document_id"},
			},
		},
		{
			Name:        "reply_annotation",
			Display:     "回复批注",
			Description: "针对用户在文档里划的某条线/写的批注，写一条 AI 回复进它的讨论线程。仅当用户要求你逐条回复批注时调用；annotation_id 从 list_annotations 里取。",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"annotation_id": map[string]interface{}{"type": "string", "description": "批注 ID（来自 list_annotations）"},
					"content":       map[string]interface{}{"type": "string", "description": fmt.Sprintf("你要对这条批注说的话，≤%d 字", maxAnnotationReplyLen)},
				},
				"required": []string{"annotation_id", "content"},
			},
		},
		{
			Name:        "update_document",
			Display:     "修改文档",
			Description: "修改已有文档。局部小改动优先用 old_text/new_text 指定替换片段（无需传全文，省 token 且不会误覆盖其他内容）；只有重写全文时才传 content。old_text 必须与文档当前内容精确匹配且唯一。仅更新传入的非空字段。局部替换时不要弄丢正文里已有的内部链接。" + docBodyHint + docLinkHint,
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"id":       map[string]interface{}{"type": "string", "description": "文档 ID"},
					"title":    map[string]interface{}{"type": "string", "description": fmt.Sprintf("新的文档标题（可选），≤%d 字，超长会被拒绝", maxDocumentTitleLen)},
					"content":  map[string]interface{}{"type": "string", "deprecated": true, "description": fmt.Sprintf("（已废弃）新的 Markdown 正文，全量覆盖，≤%d 字。优先用 old_text/new_text 局部替换，仅整篇重写时才传此参数", maxDocumentContentLen)},
					"tags":     map[string]interface{}{"type": "string", "description": "新的标签（可选，半角逗号分隔、自动去重）。传空字符串表示清空标签"},
					"audience": map[string]interface{}{"type": "string", "enum": []string{model.DocumentAudienceFinished, model.DocumentAudienceInternal}, "description": "调整文档读者层级（可选，不传保持不变）。" + docAudienceParamDesc},
					"old_text": map[string]interface{}{"type": "string", "description": "要被替换的原文片段，需精确匹配且在文档中唯一（与 content 互斥）"},
					"new_text": map[string]interface{}{"type": "string", "description": "替换后的新文本（可为空字符串表示删除片段），须与 old_text 搭配传入"},
					"count":    map[string]interface{}{"type": "integer", "description": "要替换的匹配数量（可选）。不传时要求 old_text 唯一匹配并只替换 1 处；传入时替换前 count 处，不能超过实际匹配数"},
				},
				"required": []string{"id"},
			},
		},
		{
			Name:        "query_documents",
			Display:     "查询文档",
			Description: fmt.Sprintf("查询文档列表，可按标签或关键词筛选；total 为符合筛选的文档数。默认只回 id/title/tags/时间，不含正文摘要 preview；需要正文前 %d 字判断相关性时传 fields=preview，只要目录信息可传 fields=id,title,tags。", docPreviewLen),
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"tag":     map[string]interface{}{"type": "string", "description": "按标签筛选（可选）"},
					"keyword": map[string]interface{}{"type": "string", "description": "按标题和内容搜索关键词（可选）"},
					"fields":  map[string]interface{}{"type": "string", "description": "返回字段（可选），逗号分隔字符串或字符串数组，可选 id,title,tags,preview,created_at,updated_at,conversation_id。默认不含 preview（正文摘要），需要时加上 preview"},
					"limit":   map[string]interface{}{"type": "integer", "description": fmt.Sprintf("每页条数，默认 %d，上限 %d；传 0 只取总数返回空列表", defaultDocPageSize, maxDocPageSize)},
					"offset":  map[string]interface{}{"type": "integer", "description": "偏移量，默认 0，不能为负"},
				},
			},
		},
		{
			Name:        "list_documents",
			Display:     "文档列表",
			Description: fmt.Sprintf("获取文档列表（按更新时间倒序），不支持筛选（按标签/关键词筛请用 query_documents）；total 为全部文档数。默认只回 id/title/tags/时间，不含正文摘要 preview；需要正文前 %d 字判断相关性时传 fields=preview，只要目录信息可传 fields=id,title,tags。", docPreviewLen),
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"fields": map[string]interface{}{"type": "string", "description": "返回字段（可选），逗号分隔字符串或字符串数组，可选 id,title,tags,preview,created_at,updated_at,conversation_id。默认不含 preview（正文摘要），需要时加上 preview"},
					"limit":  map[string]interface{}{"type": "integer", "description": fmt.Sprintf("每页条数，默认 %d，上限 %d；传 0 只取总数返回空列表", defaultDocPageSize, maxDocPageSize)},
					"offset": map[string]interface{}{"type": "integer", "description": "偏移量，默认 0，不能为负"},
				},
			},
		},
		{
			Name:        "list_tags",
			Display:     "标签列表",
			Description: "获取当前用户所有文档中使用过的标签列表。用于了解有哪些标签可供 query_documents 筛选。",
		},
		{
			Name:        "delete_document",
			Display:     "删除文档",
			Description: "把一篇文档移入回收站（7 天内可由用户在客户端恢复，超期自动物理删除）。",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"id": map[string]interface{}{"type": "string", "description": "要删除的文档 ID"},
				},
				"required": []string{"id"},
			},
		},
		{
			Name:        "push_card",
			Display:     "推送卡片",
			Description: pushCardDesc,
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"id": map[string]interface{}{"type": "string", "description": "文档 ID（先用 query_documents / list_documents 查到）"},
				},
				"required": []string{"id"},
			},
		},
	}
}

// ReadOnlyFuncs — 查看/查询/标签/push_card 只读，增删改为写（plan 模式拦截）
func (t *DocumentTool) ReadOnlyFuncs() map[string]bool {
	return map[string]bool{
		"get_document":     true,
		"list_annotations": true,
		"query_documents":  true,
		"list_documents":   true,
		"list_tags":        true,
		"push_card":        true,
	}
}

func (t *DocumentTool) Execute(ec *ExecuteContext, funcName string, args json.RawMessage) *Result {
	switch funcName {
	case "create_document":
		return t.createDocument(ec, args)
	case "get_document":
		return t.getDocument(ec, args)
	case "list_annotations":
		return t.listAnnotations(ec, args)
	case "reply_annotation":
		return t.replyAnnotation(ec, args)
	case "update_document":
		return t.updateDocument(ec, args)
	case "query_documents":
		return t.queryDocuments(ec, args)
	case "delete_document":
		return t.deleteDocument(ec, args)
	case "list_documents":
		return t.listDocuments(ec, args)
	case "list_tags":
		return t.listTags(ec, args)
	case "push_card":
		return t.pushDocumentCard(ec, args)
	default:
		return &Result{Success: false, Error: "unknown function: " + funcName}
	}
}
