package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/tool"
)

// scriptedPushClient 同时支持主循环流式 Chat 与 worker 的 ChatSync，并记录请求。
type scriptedPushClient struct {
	chatResponses []mockLLMResponse
	chatIdx       int
	syncResponses []llm.Message
	syncIdx       int
	chatReqs      []*llm.ChatRequest
	syncReqs      []*llm.ChatRequest
}

func (c *scriptedPushClient) Chat(ctx context.Context, req *llm.ChatRequest) (<-chan *llm.StreamEvent, error) {
	c.chatReqs = append(c.chatReqs, req)
	if c.chatIdx >= len(c.chatResponses) {
		return nil, fmt.Errorf("scriptedPushClient: no more chat responses")
	}
	resp := c.chatResponses[c.chatIdx]
	c.chatIdx++
	if resp.err != nil {
		return nil, resp.err
	}
	ch := make(chan *llm.StreamEvent, len(resp.events))
	for _, e := range resp.events {
		ch <- e
	}
	close(ch)
	return ch, nil
}

func (c *scriptedPushClient) ChatSync(ctx context.Context, req *llm.ChatRequest) (llm.Message, error) {
	c.syncReqs = append(c.syncReqs, req)
	if c.syncIdx >= len(c.syncResponses) {
		return llm.Message{}, fmt.Errorf("scriptedPushClient: no more sync responses")
	}
	resp := c.syncResponses[c.syncIdx]
	c.syncIdx++
	return resp, nil
}

func (c *scriptedPushClient) ChatWithRawJSON(ctx context.Context, requestBody json.RawMessage) (llm.Message, error) {
	return llm.Message{}, fmt.Errorf("scriptedPushClient: ChatWithRawJSON not implemented")
}
func (c *scriptedPushClient) BuildSystemPrompt(base string, tools []llm.ToolDefinition) string {
	return base
}
func (c *scriptedPushClient) ModelName() string { return "scripted" }

type pushChainEnv struct {
	db         *gorm.DB
	docRepo    *service.DocumentRepo
	artRepo    *service.ArtifactRepo
	billRepo   *service.BillRepo
	memRepo    *service.UserMemoryRepo
	reg        *tool.Registry
	checker    tool.EphemeralChecker
	docBefore  model.Document
	artBefore  model.Artifact
	billBefore model.Bill
	memBefore  *model.UserMemory
}

func newPushChainEnv(t *testing.T) *pushChainEnv {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open tool db: %v", err)
	}
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.SetMaxOpenConns(1)
	}
	if err := db.AutoMigrate(&model.Document{}, &model.Artifact{}, &model.Bill{}, &model.UserMemory{}, &model.ImageAsset{}, &model.ImageRef{}); err != nil {
		t.Fatalf("migrate tool db: %v", err)
	}
	docRepo := service.NewDocumentRepo(db)
	artRepo := service.NewArtifactRepo(db)
	billRepo := service.NewBillRepo(db)
	memRepo := service.NewUserMemoryRepo(db)

	doc := &model.Document{ID: "d1", UserID: "u1", Title: "旧文档", Content: "正文前缀 DOC_SECRET_BODY", Tags: "技术,Go", Audience: model.DocumentAudienceFinished, Status: model.DocumentStatusActive}
	if err := db.Create(doc).Error; err != nil {
		t.Fatalf("seed doc: %v", err)
	}
	art := &model.Artifact{ID: "a1", UserID: "u1", ConversationID: "c1", Title: "手账页", Summary: "一句话摘要", Tags: "手账", PolicyVersion: 1, HTML: "<html><body>SECRET_HTML</body></html>", SourceHTML: "<html><body>SECRET_SOURCE</body></html>"}
	if err := db.Create(art).Error; err != nil {
		t.Fatalf("seed artifact: %v", err)
	}
	bill := &model.Bill{ID: "b1", UserID: "u1", Item: "精酿啤酒", Amount: 80.5, Category1: "餐饮", Category2: "啤酒", ConsumeType: "一次性", Date: "2026-06-15", PayType: "现金", Owner: "我", Remark: "SECRET_REMARK", Status: model.BillStatusNormal}
	if err := db.Create(bill).Error; err != nil {
		t.Fatalf("seed bill: %v", err)
	}
	mem := &model.UserMemory{ID: "m1", UserID: "u1", MemoryKey: "旅行", ContentHash: "hash-m1", MemoryValue: "计划十月去杭州 MEM_SECRET_VALUE", Topic: "旅行", Tags: "旅行"}
	if err := memRepo.Create(context.Background(), mem); err != nil {
		t.Fatalf("seed memory: %v", err)
	}

	var before model.Document
	if err := db.Where("id = ?", "d1").First(&before).Error; err != nil {
		t.Fatalf("load doc before: %v", err)
	}
	var artBefore model.Artifact
	if err := db.Where("id = ?", "a1").First(&artBefore).Error; err != nil {
		t.Fatalf("load artifact before: %v", err)
	}
	var billBefore model.Bill
	if err := db.Where("id = ?", "b1").First(&billBefore).Error; err != nil {
		t.Fatalf("load bill before: %v", err)
	}
	memBefore, err := memRepo.FindByID(context.Background(), "u1", "m1")
	if err != nil || memBefore == nil {
		t.Fatalf("load memory before: %v %+v", err, memBefore)
	}

	checker := func(_ context.Context, convID string) (bool, error) {
		return convID == "conv-ephemeral", nil
	}
	images := service.NewImageStore(filepath.Join(t.TempDir(), "images"), 1<<20, service.NewImageAssetRepo(db), nil)
	docTool := tool.NewDocumentTool(docRepo, nil, nil, nil, nil)
	htmlTool := tool.NewHTMLArtifactTool(artRepo, images, service.NewImageRefRepo(db))
	billTool := tool.NewBookkeepingTool(billRepo)
	memTool := tool.NewRecordMemoryTool(nil, memRepo, checker)
	reg := tool.NewRegistry()
	reg.Register(docTool)
	reg.Register(htmlTool)
	reg.Register(billTool)
	reg.Register(memTool)
	return &pushChainEnv{
		db: db, docRepo: docRepo, artRepo: artRepo, billRepo: billRepo, memRepo: memRepo, reg: reg, checker: checker,
		docBefore: before, artBefore: artBefore, billBefore: billBefore, memBefore: memBefore,
	}
}

func (e *pushChainEnv) assertUnchanged(t *testing.T) {
	t.Helper()
	var doc model.Document
	if err := e.db.Where("id = ?", "d1").First(&doc).Error; err != nil {
		t.Fatalf("load doc: %v", err)
	}
	if !reflect.DeepEqual(doc, e.docBefore) {
		t.Errorf("document row changed:\nbefore=%+v\nafter=%+v", e.docBefore, doc)
	}
	var art model.Artifact
	if err := e.db.Where("id = ?", "a1").First(&art).Error; err != nil {
		t.Fatalf("load artifact: %v", err)
	}
	if !reflect.DeepEqual(art, e.artBefore) {
		t.Errorf("artifact row changed:\nbefore=%+v\nafter=%+v", e.artBefore, art)
	}
	var bill model.Bill
	if err := e.db.Where("id = ?", "b1").First(&bill).Error; err != nil {
		t.Fatalf("load bill: %v", err)
	}
	if !reflect.DeepEqual(bill, e.billBefore) {
		t.Errorf("bill row changed:\nbefore=%+v\nafter=%+v", e.billBefore, bill)
	}
	mem, err := e.memRepo.FindByID(context.Background(), "u1", "m1")
	if err != nil || mem == nil {
		t.Fatalf("load memory: %v %+v", err, mem)
	}
	if !reflect.DeepEqual(mem, e.memBefore) {
		t.Errorf("memory row changed:\nbefore=%+v\nafter=%+v", e.memBefore, mem)
	}
}

func newPushChainOrch(env *pushChainEnv, client *scriptedPushClient, msgRepo *covMsgRepo) *Orchestrator {
	return &Orchestrator{
		contextFormatter:     &mockFormatter{},
		msgRepo:              msgRepo,
		convRepo:             &mockConvRepo{},
		profileFactRepo:      &mockUserProfileFactRepo{},
		registry:             env.reg,
		maxIterations:        6,
		flashClient:          client,
		enforceMainLoopTools: true,
	}
}

func runPushChain(t *testing.T, o *Orchestrator, req *RunRequest) []*llm.StreamEvent {
	t.Helper()
	events := make(chan *llm.StreamEvent, 1024)
	o.runReActLoop(context.Background(), events, "sys", nil, nil, req)
	var got []*llm.StreamEvent
	for e := range events {
		got = append(got, e)
	}
	return got
}

type pushToolResultPayload struct {
	Success    bool               `json:"success"`
	Data       json.RawMessage    `json:"data"`
	Error      string             `json:"error"`
	ToolCallID string             `json:"tool_call_id"`
	Writes     []tool.WorkerWrite `json:"writes"`
}

func parsePushToolResults(t *testing.T, events []*llm.StreamEvent) map[string]pushToolResultPayload {
	t.Helper()
	out := map[string]pushToolResultPayload{}
	for _, e := range events {
		if e.Type != "tool_result" {
			continue
		}
		var p pushToolResultPayload
		if err := json.Unmarshal([]byte(e.Content), &p); err != nil {
			t.Fatalf("parse tool_result %q: %v", e.Content, err)
		}
		out[p.ToolCallID] = p
	}
	return out
}

func parsePushDone(t *testing.T, events []*llm.StreamEvent) map[string]json.RawMessage {
	t.Helper()
	for _, e := range events {
		if e.Type == "done" {
			var payload map[string]json.RawMessage
			if err := json.Unmarshal([]byte(e.Content), &payload); err != nil {
				t.Fatalf("parse done %q: %v", e.Content, err)
			}
			return payload
		}
	}
	t.Fatal("done event not found")
	return nil
}

func decodeArtifactRefs(t *testing.T, raw json.RawMessage) []model.ArtifactRef {
	t.Helper()
	var refs []model.ArtifactRef
	if err := json.Unmarshal(raw, &refs); err != nil {
		t.Fatalf("parse artifacts %q: %v", raw, err)
	}
	return refs
}

func toolCallEvent(id, name, args string) *llm.StreamEvent {
	return &llm.StreamEvent{Type: "done", ToolCalls: []llm.ToolCall{{
		ID: id, Function: llm.ToolCallFunction{Name: name, Arguments: args},
	}}}
}

func toolCallEvents(calls ...llm.ToolCall) []*llm.StreamEvent {
	return []*llm.StreamEvent{{Type: "done", ToolCalls: calls}}
}

func nativeToolCall(id, name, args string) llm.ToolCall {
	return llm.ToolCall{ID: id, Function: llm.ToolCallFunction{Name: name, Arguments: args}}
}

func finalTextResponse(text string) mockLLMResponse {
	return mockLLMResponse{events: append(makeTextDeltas(text), makeDone())}
}

// T-CHAIN-01：scripted LLM 直连 4 类 push_card 成功、LLM 收到轻量字段、DB 不变。
func TestPushCardChain_DirectFourTools(t *testing.T) {
	env := newPushChainEnv(t)
	msgRepo := &covMsgRepo{}
	client := &scriptedPushClient{chatResponses: []mockLLMResponse{
		{events: toolCallEvents(
			nativeToolCall("c-doc", "document__push_card", `{"id":"d1"}`),
			nativeToolCall("c-html", "html__push_card", `{"artifact_id":"a1"}`),
			nativeToolCall("c-bill", "bookkeeping__push_card", `{"id":"b1"}`),
			nativeToolCall("c-mem", "record_memory__push_card", `{"id":"m1"}`),
		)},
		finalTextResponse("已推送四张卡片"),
	}}
	o := newPushChainOrch(env, client, msgRepo)
	events := runPushChain(t, o, &RunRequest{ConversationID: "c1", UserID: "u1", UserMessageContent: "把卡片发我", SkipRetrieval: true, Mode: model.ConvModeWork})

	results := parsePushToolResults(t, events)
	if len(results) != 4 {
		t.Fatalf("expected 4 tool_result events, got %d", len(results))
	}
	expect := map[string][]string{
		"c-doc":  {`"id":"d1"`, `"title":"旧文档"`, `"tags":"技术,Go"`, `"preview":"正文前缀 DOC_SECRET_BODY"`},
		"c-html": {`"artifact_id":"a1"`, `"type":"html"`, `"title":"手账页"`, `"summary":"一句话摘要"`},
		"c-bill": {`"id":"b1"`, `"category1":"餐饮"`, `"category2":"啤酒"`, `"item":"精酿啤酒"`, `"amount":80.5`},
		"c-mem":  {`"id":"m1"`, `"topic":"旅行"`, `"memory_value":"计划十月去杭州 MEM_SECRET_VALUE"`},
	}
	for id, subs := range expect {
		p, ok := results[id]
		if !ok {
			t.Errorf("missing tool_result %s", id)
			continue
		}
		if !p.Success {
			t.Errorf("%s failed: %s", id, p.Error)
			continue
		}
		for _, sub := range subs {
			if !strings.Contains(string(p.Data), sub) {
				t.Errorf("%s data missing %s: %s", id, sub, p.Data)
			}
		}
		if strings.Contains(string(p.Data), "source_html") || strings.Contains(string(p.Data), "SECRET_HTML") ||
			strings.Contains(string(p.Data), "SECRET_SOURCE") || strings.Contains(string(p.Data), "SECRET_REMARK") {
			t.Errorf("%s leaked heavy/private fields: %s", id, p.Data)
		}
		// 无 writes 字段（纯 push 不走 task writes）。
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(p.Data, &raw); err != nil {
			t.Fatalf("parse data: %v", err)
		}
		if _, hasWrites := raw["writes"]; hasWrites {
			t.Errorf("%s result should not have writes", id)
		}
	}
	for _, e := range events {
		if e.Type == "tool_result" && strings.Contains(e.Content, `"writes"`) {
			t.Errorf("push_card tool_result must not contain writes: %s", e.Content)
		}
	}

	// 下一轮 LLM 收到 role=tool 结果（轻量字段）。
	if len(client.chatReqs) < 2 {
		t.Fatalf("expected 2 chat requests, got %d", len(client.chatReqs))
	}
	var toolMsgs []llm.Message
	for _, m := range client.chatReqs[1].Messages {
		if m.Role == "tool" {
			toolMsgs = append(toolMsgs, m)
		}
	}
	if len(toolMsgs) != 4 {
		t.Fatalf("expected 4 role=tool messages in second round, got %d", len(toolMsgs))
	}
	joined := ""
	for _, m := range toolMsgs {
		joined += m.Content + "\n"
	}
	for _, want := range []string{"旧文档", "手账页", "精酿啤酒", "计划十月去杭州 MEM_SECRET_VALUE"} {
		if !strings.Contains(joined, want) {
			t.Errorf("tool messages missing %q: %s", want, joined)
		}
	}
	for _, forbidden := range []string{"SECRET_HTML", "SECRET_SOURCE", "SECRET_REMARK"} {
		if strings.Contains(joined, forbidden) {
			t.Errorf("tool messages leaked %q", forbidden)
		}
	}

	// done 正常；html push 产出 artifact ref；文档/账单/记忆不产 artifact。
	done := parsePushDone(t, events)
	refs := decodeArtifactRefs(t, done["artifacts"])
	if len(refs) != 1 || refs[0].ID != "a1" || refs[0].Title != "手账页" {
		t.Fatalf("done artifacts wrong: %+v", refs)
	}
	if _, hasErr := done["error"]; hasErr {
		t.Errorf("done should have no error: %v", done["error"])
	}
	if len(msgRepo.artifacts) != 1 {
		t.Fatalf("expected artifacts_json on assistant msg, got %+v", msgRepo.artifacts)
	}
	for _, v := range msgRepo.artifacts {
		if !strings.Contains(v, `"id":"a1"`) || strings.Contains(v, "手账页") {
			t.Errorf("artifacts_json should be compact id/type: %s", v)
		}
	}
	env.assertUnchanged(t)
}

// T-CHAIN-02 / T-ART-03：html push artifacts 端到端 + 同轮 task writes 与直连推同 id 合并 + 文档不产 artifact。
func TestPushCardChain_ArtifactsAndTaskWritesMerge(t *testing.T) {
	env := newPushChainEnv(t)
	env.reg.Register(&covTool{name: "task", fns: map[string]func(*tool.ExecuteContext, json.RawMessage) *tool.Result{
		"run": func(*tool.ExecuteContext, json.RawMessage) *tool.Result {
			return &tool.Result{
				Success: true,
				Data:    json.RawMessage(`{"result":"<worker_result/>"}`),
				Writes: []tool.WorkerWrite{
					{Kind: "html", ID: "a1", Action: "pushed", Title: "worker覆盖标题", Summary: "worker摘要"},
					{Kind: "html", ID: "a2", Action: "pushed", Title: "另一页", Summary: "另一摘要"},
					{Kind: "document", ID: "d1", Action: "pushed", Title: "旧文档"},
				},
			}
		},
	}})
	msgRepo := &covMsgRepo{}
	client := &scriptedPushClient{chatResponses: []mockLLMResponse{
		{events: toolCallEvents(
			nativeToolCall("c-html", "html__push_card", `{"artifact_id":"a1"}`),
			nativeToolCall("c-doc", "document__push_card", `{"id":"d1"}`),
			nativeToolCall("c-task", "task__run", `{"description":"推卡片","objective":"推已有页面","tools":["content"]}`),
		)},
		finalTextResponse("完成"),
	}}
	o := newPushChainOrch(env, client, msgRepo)
	events := runPushChain(t, o, &RunRequest{ConversationID: "c1", UserID: "u1", UserMessageContent: "推卡片", SkipRetrieval: true, Mode: model.ConvModeWork})

	done := parsePushDone(t, events)
	refs := decodeArtifactRefs(t, done["artifacts"])
	if len(refs) != 2 {
		t.Fatalf("expected merged 2 refs (a1/a2), got %+v", refs)
	}
	if refs[0].ID != "a1" || refs[0].Title != "worker覆盖标题" {
		t.Errorf("same-id merge should keep later write title: %+v", refs[0])
	}
	if refs[1].ID != "a2" {
		t.Errorf("unexpected second ref: %+v", refs[1])
	}
	if len(msgRepo.artifacts) != 1 {
		t.Fatalf("expected 1 artifacts_json write, got %+v", msgRepo.artifacts)
	}
	for _, v := range msgRepo.artifacts {
		if !strings.Contains(v, `"a1"`) || !strings.Contains(v, `"a2"`) || strings.Contains(v, "worker覆盖标题") {
			t.Errorf("artifacts_json should be compact id/type for a1/a2: %s", v)
		}
	}
	// LLM 上下文与事件不泄露 HTML 正文。
	for _, e := range events {
		if strings.Contains(e.Content, "SECRET_HTML") || strings.Contains(e.Content, "SECRET_SOURCE") {
			t.Errorf("event leaked html body: %s", e.Content)
		}
	}
	for _, req := range client.chatReqs {
		for _, m := range req.Messages {
			if strings.Contains(m.Content, "SECRET_HTML") || strings.Contains(m.Content, "SECRET_SOURCE") {
				t.Errorf("llm message leaked html body")
			}
		}
	}
	env.assertUnchanged(t)
}

// T-CHAIN-03：无痕会话请求不含 record_memory；强制调 record_memory.push_card 被拒且不泄露内容；其余 push 仍可读。
func TestPushCardChain_Ephemeral(t *testing.T) {
	env := newPushChainEnv(t)
	msgRepo := &covMsgRepo{}
	client := &scriptedPushClient{}
	o := newPushChainOrch(env, client, msgRepo)

	// 请求工具面：无痕隐藏 record_memory，其余工具仍可见。
	req := &RunRequest{ConversationID: "conv-ephemeral", UserID: "u1", Mode: model.ConvModeWork, Ephemeral: true}
	xmlCtx := "<user_query>推卡</user_query>"
	state := newReActState(req, &model.Message{ID: "u-msg", XMLContext: &xmlCtx})
	out := o.mkLlmChatReq(req, "sys", state)
	names := toolNames(out.Tools)
	for _, bad := range []string{"record_memory"} {
		if containsToolName(out.Tools, bad) {
			t.Errorf("ephemeral request must hide %s: %v", bad, names)
		}
	}
	for _, want := range []string{"document", "html", "bookkeeping"} {
		if !containsToolName(out.Tools, want) {
			t.Errorf("ephemeral request should keep %s: %v", want, names)
		}
	}

	client.chatResponses = []mockLLMResponse{
		{events: toolCallEvents(
			nativeToolCall("c-mem", "record_memory__push_card", `{"id":"m1"}`),
			nativeToolCall("c-doc", "document__push_card", `{"id":"d1"}`),
			nativeToolCall("c-html", "html__push_card", `{"artifact_id":"a1"}`),
			nativeToolCall("c-bill", "bookkeeping__push_card", `{"id":"b1"}`),
		)},
		finalTextResponse("完成"),
	}
	var buf strings.Builder
	old := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(old) })

	events := runPushChain(t, o, &RunRequest{ConversationID: "conv-ephemeral", UserID: "u1", UserMessageContent: "发我", SkipRetrieval: true, Mode: model.ConvModeWork, Ephemeral: true})
	results := parsePushToolResults(t, events)
	if p := results["c-mem"]; p.Success || !strings.Contains(p.Error, "无痕会话不展示记忆") {
		t.Fatalf("ephemeral memory push should fail closed: %+v", p)
	}
	for _, id := range []string{"c-doc", "c-html", "c-bill"} {
		if p := results[id]; !p.Success {
			t.Errorf("%s should still work in ephemeral conv: %+v", id, p)
		}
	}
	// 事件、落库消息里都不出现记忆正文。
	for _, e := range events {
		if strings.Contains(e.Content, "MEM_SECRET_VALUE") {
			t.Errorf("event leaked memory content: %s", e.Content)
		}
	}
	for _, m := range msgRepo.created {
		if strings.Contains(m.Content, "MEM_SECRET_VALUE") {
			t.Errorf("persisted message leaked memory content: %s", m.Content)
		}
	}
	if !strings.Contains(buf.String(), "push_card") || !strings.Contains(buf.String(), "ephemeral") {
		t.Errorf("expected ephemeral blocked log, got %q", buf.String())
	}
	env.assertUnchanged(t)
}

// T-CHAIN-04：plan 模式 4 类 push 放行；整工具写函数被计划模式只读拦截；非白名单写函数被主循环 guard 拦截。
func TestPushCardChain_PlanMode(t *testing.T) {
	env := newPushChainEnv(t)
	msgRepo := &covMsgRepo{}
	client := &scriptedPushClient{chatResponses: []mockLLMResponse{
		{events: toolCallEvents(
			nativeToolCall("c-doc", "document__push_card", `{"id":"d1"}`),
			nativeToolCall("c-html", "html__push_card", `{"artifact_id":"a1"}`),
			nativeToolCall("c-bill", "bookkeeping__push_card", `{"id":"b1"}`),
			nativeToolCall("c-mem", "record_memory__push_card", `{"id":"m1"}`),
			nativeToolCall("c-create-bill", "bookkeeping__create_bill", `{"item":"新账单","amount":10,"category1":"餐饮","category2":"堂食","consume_type":"一次性","owner":"我"}`),
			nativeToolCall("c-write-mem", "record_memory__record_memory", `{"topic":"测试","summary":"一句话"}`),
			nativeToolCall("c-html-patch", "html__patch", `{"artifact_id":"a1"}`),
			nativeToolCall("c-doc-update", "document__update_document", `{"id":"d1","title":"改"}`),
		)},
		finalTextResponse("完成"),
	}}
	o := newPushChainOrch(env, client, msgRepo)
	events := runPushChain(t, o, &RunRequest{ConversationID: "c1", UserID: "u1", UserMessageContent: "计划模式下推卡", SkipRetrieval: true, Mode: model.ConvModePlan})
	results := parsePushToolResults(t, events)
	for _, id := range []string{"c-doc", "c-html", "c-bill", "c-mem"} {
		if p := results[id]; !p.Success {
			t.Errorf("plan mode %s should succeed: %+v", id, p)
		}
	}
	for _, id := range []string{"c-create-bill", "c-write-mem"} {
		p := results[id]
		if p.Success || !strings.Contains(p.Error, "计划模式") {
			t.Errorf("%s should be blocked by plan read-only check: %+v", id, p)
		}
	}
	for _, id := range []string{"c-html-patch", "c-doc-update"} {
		p := results[id]
		if p.Success || !strings.Contains(p.Error, "主循环无权调用工具") {
			t.Errorf("%s should be blocked by main-loop guard: %+v", id, p)
		}
	}
	env.assertUnchanged(t)
}

// T-CHAIN-05：父模型调 task(tools:["content"])，worker 子会话 push 文档与灵阅，父结果带 writes/artifacts。
func TestPushCardChain_WorkerTaskWrites(t *testing.T) {
	env := newPushChainEnv(t)
	subConvRepo, subMsgRepo, subDB, cleanup := setupSubAgentRepos(t)
	defer cleanup()
	if err := subConvRepo.Create(context.Background(), &model.Conversation{ID: "main-1", UserID: "u1"}); err != nil {
		t.Fatalf("seed main conv: %v", err)
	}

	msgRepo := &covMsgRepo{}
	client := &scriptedPushClient{
		chatResponses: []mockLLMResponse{
			{events: toolCallEvents(nativeToolCall("call-task", "task__run",
				`{"description":"推送已有卡片","objective":"把已有文档和灵阅的卡片推给用户","tools":["content"]}`))},
			finalTextResponse("已让子任务推送"),
		},
		syncResponses: []llm.Message{
			{Content: "", ToolCalls: []llm.ToolCall{
				nativeToolCall("w-doc", "document__push_card", `{"id":"d1"}`),
				nativeToolCall("w-html", "html__push_card", `{"artifact_id":"a1"}`),
			}},
			{Content: "<worker_result><summary>已推送文档与灵阅卡片</summary></worker_result>"},
		},
	}

	taskTool := tool.NewTaskTool(nil, 15, 300)
	o := &Orchestrator{
		contextFormatter:      &mockFormatter{},
		msgRepo:               msgRepo,
		convRepo:              &mockConvRepo{},
		profileFactRepo:       &mockUserProfileFactRepo{},
		subMsgRepo:            subMsgRepo,
		subConvRepo:           subConvRepo,
		registry:              env.reg,
		maxIterations:         4,
		flashClient:           client,
		enforceMainLoopTools:  true,
		clientBridge:          NewClientToolBridge(),
		subAgentMaxIterations: 6,
	}
	// TaskTool runner 回填为同一个 Orchestrator（与 appinit 接线一致）。
	taskTool = tool.NewTaskTool(o, 15, 300)
	env.reg.Register(taskTool)

	events := runPushChain(t, o, &RunRequest{ConversationID: "main-1", UserID: "u1", UserMessageContent: "让子任务推卡片", SkipRetrieval: true, Mode: model.ConvModeWork})
	results := parsePushToolResults(t, events)
	taskResult, ok := results["call-task"]
	if !ok {
		t.Fatal("missing task tool_result")
	}
	if !taskResult.Success {
		t.Fatalf("task failed: %s", taskResult.Error)
	}
	if len(taskResult.Writes) != 2 {
		t.Fatalf("task writes should have 2 entries, got %d: %+v", len(taskResult.Writes), taskResult.Writes)
	}
	byKind := map[string]tool.WorkerWrite{}
	for _, w := range taskResult.Writes {
		byKind[w.Kind] = w
		if w.Action != "pushed" {
			t.Errorf("write action = %q, want pushed: %+v", w.Action, w)
		}
	}
	if w := byKind["document"]; w.ID != "d1" || w.Title != "旧文档" || w.Tags == nil || *w.Tags != "技术,Go" || w.Preview != "正文前缀 DOC_SECRET_BODY" {
		t.Errorf("document write wrong: %+v", w)
	}
	if w := byKind["html"]; w.ID != "a1" || w.Title != "手账页" || w.Summary != "一句话摘要" {
		t.Errorf("html write wrong: %+v", w)
	}

	done := parsePushDone(t, events)
	refs := decodeArtifactRefs(t, done["artifacts"])
	if len(refs) != 1 || refs[0].ID != "a1" || refs[0].Title != "手账页" {
		t.Fatalf("done artifacts should contain worker html push only: %+v", refs)
	}
	if len(msgRepo.artifacts) != 1 {
		t.Fatalf("expected artifacts_json persisted, got %+v", msgRepo.artifacts)
	}
	// worker 子会话消息已落库，主会话 + 子会话各自有消息。
	var subCount int64
	if err := subDB.Model(&model.Message{}).Where("conversation_id <> ?", "main-1").Count(&subCount).Error; err != nil {
		t.Fatalf("count sub messages: %v", err)
	}
	if subCount == 0 {
		t.Error("worker sub-session messages should be persisted")
	}
	if len(client.syncReqs) == 0 {
		t.Fatal("worker LLM should be called")
	}
	// worker 首轮请求体工具定义含 document/html push_card。
	workerTools := ""
	for _, d := range client.syncReqs[0].Tools {
		for _, f := range d.Functions {
			workerTools += d.Name + "." + f.Name + "\n"
		}
	}
	for _, want := range []string{"document.push_card", "html.push_card"} {
		if !strings.Contains(workerTools, want) {
			t.Errorf("worker request tools missing %s: %s", want, workerTools)
		}
	}
	env.assertUnchanged(t)
}
