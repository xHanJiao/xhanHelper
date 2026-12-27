package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"xhan-helper/internal/config"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/tool"
)

// —— fake LLM ——

type proactiveScriptLLM struct {
	mu        sync.Mutex
	reqs      []*llm.ChatRequest
	responses []llm.Message
	step      func(ctx context.Context, req *llm.ChatRequest, call int) (llm.Message, error)
	calls     int
}

func (f *proactiveScriptLLM) next(ctx context.Context, req *llm.ChatRequest) (llm.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := *req
	cp.Messages = append([]llm.Message(nil), req.Messages...)
	cp.Tools = append([]llm.ToolDefinition(nil), req.Tools...)
	f.reqs = append(f.reqs, &cp)
	f.calls++
	call := f.calls
	if f.step != nil {
		return f.step(ctx, &cp, call)
	}
	if len(f.responses) == 0 {
		return llm.Message{}, fmt.Errorf("script exhausted at call %d", call)
	}
	if err := ctx.Err(); err != nil {
		return llm.Message{}, err
	}
	r := f.responses[0]
	f.responses = f.responses[1:]
	return r, nil
}

func (f *proactiveScriptLLM) Chat(ctx context.Context, req *llm.ChatRequest) (<-chan *llm.StreamEvent, error) {
	return nil, errors.New("not used")
}
func (f *proactiveScriptLLM) ChatSync(ctx context.Context, req *llm.ChatRequest) (llm.Message, error) {
	return f.next(ctx, req)
}
func (f *proactiveScriptLLM) ChatWithRawJSON(ctx context.Context, body json.RawMessage) (llm.Message, error) {
	return llm.Message{}, errors.New("not used")
}
func (f *proactiveScriptLLM) BuildSystemPrompt(base string, tools []llm.ToolDefinition) string {
	return base
}
func (f *proactiveScriptLLM) ModelName() string { return "fake-proactive" }
func (f *proactiveScriptLLM) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}
func (f *proactiveScriptLLM) requests() []*llm.ChatRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*llm.ChatRequest(nil), f.reqs...)
}

// —— fake server tools ——

type fakeProactiveServerTool struct {
	name  string
	funcs []tool.FuncSchema
	exec  func(fn string, args json.RawMessage) *tool.Result
	calls int
	mu    sync.Mutex
}

func (t *fakeProactiveServerTool) Name() string        { return t.name }
func (t *fakeProactiveServerTool) Description() string { return "fake " + t.name }
func (t *fakeProactiveServerTool) Functions() []tool.FuncSchema {
	return t.funcs
}
func (t *fakeProactiveServerTool) ReadOnlyFuncs() map[string]bool { return nil }
func (t *fakeProactiveServerTool) Catalog() (tool.CatalogEntry, bool) {
	names := make([]string, 0, len(t.funcs))
	for _, f := range t.funcs {
		names = append(names, f.Name)
	}
	return tool.CatalogEntry{ShortDesc: "fake " + t.name, Funcs: names}, true
}
func (t *fakeProactiveServerTool) Execute(ec *tool.ExecuteContext, funcName string, args json.RawMessage) *tool.Result {
	t.mu.Lock()
	t.calls++
	t.mu.Unlock()
	if t.exec != nil {
		return t.exec(funcName, args)
	}
	return &tool.Result{Success: true, Data: json.RawMessage(`{}`)}
}
func (t *fakeProactiveServerTool) callCount() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.calls
}

func schema(name string) tool.FuncSchema {
	return tool.FuncSchema{Name: name, Description: name, Parameters: map[string]interface{}{"type": "object", "properties": map[string]interface{}{}}}
}

func newDocFakeTool(id string) *fakeProactiveServerTool {
	return &fakeProactiveServerTool{
		name: "document",
		funcs: []tool.FuncSchema{
			schema("get_document"), schema("create_document"), schema("update_document"),
			schema("list_documents"), schema("query_documents"), schema("list_annotations"),
			schema("delete_document"), schema("reply_annotation"), schema("push_card"),
		},
		exec: func(fn string, args json.RawMessage) *tool.Result {
			switch fn {
			case "create_document", "update_document":
				return &tool.Result{Success: true, Data: json.RawMessage(fmt.Sprintf(`{"id":%q,"title":"T"}`, id))}
			default:
				return &tool.Result{Success: true, Data: json.RawMessage(`{"ok":true}`)}
			}
		},
	}
}

func newHTMLFakeTool(id string) *fakeProactiveServerTool {
	return &fakeProactiveServerTool{
		name: "html",
		funcs: []tool.FuncSchema{
			schema("create"), schema("patch"), schema("get"), schema("list"),
			schema("delete"), schema("push_card"), schema("list_tags"),
		},
		exec: func(fn string, args json.RawMessage) *tool.Result {
			return &tool.Result{Success: true, Data: json.RawMessage(fmt.Sprintf(`{"artifact_id":%q,"title":"P"}`, id))}
		},
	}
}

func newProactiveTestRegistry(doc, html *fakeProactiveServerTool) *tool.Registry {
	reg := tool.NewRegistry()
	if doc != nil {
		reg.Register(doc)
	}
	if html != nil {
		reg.Register(html)
	}
	reg.Register(&tool.DatetimeTool{})
	reg.Register(&tool.CalculatorTool{})
	reg.Register(&tool.RawContentTool{})
	reg.Register(&tool.ProactiveFinishTool{})
	// record_memory 不在主动工具集，但用于测试 gate 拦截幻觉调用
	reg.Register(&fakeProactiveServerTool{name: "record_memory", funcs: []tool.FuncSchema{schema("record_memory")}})
	return reg
}

// —— fake LLM tool call helpers ——

func fakeFinishCall(id string, args map[string]any) llm.Message {
	b, _ := json.Marshal(args)
	return llm.Message{
		Role: "assistant",
		ToolCalls: []llm.ToolCall{{
			ID:       id,
			Function: llm.ToolCallFunction{Name: "proactive_finish__finish", Arguments: string(b)},
		}},
	}
}

func fakeToolCall(id, flatName, args string) llm.Message {
	return llm.Message{
		Role: "assistant",
		ToolCalls: []llm.ToolCall{{
			ID:       id,
			Function: llm.ToolCallFunction{Name: flatName, Arguments: args},
		}},
	}
}

func testProactiveSnapshot(required string) *model.ProactiveConfigSnapshot {
	return &model.ProactiveConfigSnapshot{
		TaskName: "睡眠采集", Instruction: "拉取昨晚睡眠并写台账",
		ScheduleKind: model.ProactiveScheduleCron, CronExpr: "0 9 * * *", Timezone: "Asia/Shanghai",
		Grant: model.ProactiveGrant{Version: 1, Server: map[string][]string{
			"document": {"get_document", "create_document", "update_document"},
		}},
		RequiredOutputs: model.ProactiveRequiredOutputs{RequireArtifact: required},
		MaxAttempts:     6,
	}
}

func testRunForDecision(now time.Time, attempt, max int, deadline *time.Time) *model.ProactiveRun {
	return &model.ProactiveRun{
		ID: "run-1", TaskID: "t1", UserID: "u1", Trigger: model.ProactiveTriggerScheduled,
		OccurrenceKey: "sched:1", ScheduledFor: now, State: model.ProactiveRunRunning,
		AttemptCount: attempt, MaxAttempts: max, DeadlineAt: deadline,
		StartedAt: &now,
	}
}

func TestDecideProactiveFinish_DoneAndArtifacts(t *testing.T) {
	now := time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC)
	st := &proactiveAttemptState{}
	run := testRunForDecision(now, 1, 6, nil)
	snap := testProactiveSnapshot("")
	// 空白 summary → finish_invalid
	dec, res := decideProactiveFinish(json.RawMessage(`{"outcome":"done","summary":"   "}`), run, snap, nil, now, st)
	if dec.state != model.ProactiveRunFailed || dec.errCode != "finish_invalid" || res.Success {
		t.Errorf("blank done summary: dec=%+v res=%+v", dec, res)
	}
	// 正常 done + 真实写提取 artifacts + 模型自报忽略 + summary 超 2000 截断
	logs := []ToolCallLog{
		{Tool: "document", Function: "create_document", Result: &tool.Result{Success: true, Data: json.RawMessage(`{"id":"doc-1","title":"T"}`)}},
		{Tool: "document", Function: "update_document", Result: &tool.Result{Success: true, Data: json.RawMessage(`{"id":"doc-1"}`)}},
		{Tool: "html", Function: "create", Result: &tool.Result{Success: true, Data: json.RawMessage(`{"artifact_id":"art-1"}`)}},
		{Tool: "document", Function: "delete_document", Result: &tool.Result{Success: true, Data: json.RawMessage(`{"id":"del-1"}`)}},
		{Tool: "web", Function: "fetch", Result: &tool.Result{Success: true, Data: json.RawMessage(`{}`)}},
	}
	long := strings.Repeat("长", 2500)
	args := map[string]any{"outcome": "done", "summary": "  完成了  ", "artifacts": []map[string]string{{"type": "document", "id": "fake-id"}}}
	b, _ := json.Marshal(args)
	dec, res = decideProactiveFinish(b, run, snap, logs, now, st)
	if dec.state != model.ProactiveRunDone || !res.Success {
		t.Fatalf("done valid failed: dec=%+v res=%+v", dec, res)
	}
	if dec.summary != "完成了" || dec.deliveryKind != model.ProactiveDeliveryResult || dec.deliveryTitle != "睡眠采集" {
		t.Errorf("done decision wrong: %+v", dec)
	}
	if len(dec.artifacts) != 2 || dec.artifacts[0].Type != "document" || dec.artifacts[0].ID != "doc-1" || dec.artifacts[1].Type != "html" || dec.artifacts[1].ID != "art-1" {
		t.Errorf("canonical artifacts wrong: %+v", dec.artifacts)
	}
	if !strings.Contains(dec.deliveryBody, "doc-1") || !strings.Contains(dec.deliveryBody, "art-1") {
		t.Errorf("delivery body missing artifacts: %s", dec.deliveryBody)
	}
	longB, _ := json.Marshal(map[string]any{"outcome": "done", "summary": long})
	dec, _ = decideProactiveFinish(longB, run, snap, nil, now, st)
	if dec.state != model.ProactiveRunDone || len([]rune(dec.summary)) != 2000 {
		t.Errorf("summary should be truncated to 2000, got len=%d state=%s", len([]rune(dec.summary)), dec.state)
	}
	// required artifact missing / mismatch type
	snapDoc := testProactiveSnapshot("document")
	dec, _ = decideProactiveFinish(json.RawMessage(`{"outcome":"done","summary":"ok"}`), run, snapDoc, nil, now, st)
	if dec.state != model.ProactiveRunFailed || dec.errCode != "missing_required_artifact" {
		t.Errorf("require document without write should fail: %+v", dec)
	}
	htmlOnly := logs[2:3]
	dec, _ = decideProactiveFinish(json.RawMessage(`{"outcome":"done","summary":"ok"}`), run, snapDoc, htmlOnly, now, st)
	if dec.errCode != "missing_required_artifact" {
		t.Errorf("html only should not satisfy document: %+v", dec)
	}
	dec, _ = decideProactiveFinish(json.RawMessage(`{"outcome":"done","summary":"ok"}`), run, snapDoc, logs[0:1], now, st)
	if dec.state != model.ProactiveRunDone || len(dec.artifacts) != 1 {
		t.Errorf("doc write should satisfy document: %+v", dec)
	}
	// failed write not counted; sync_recent / read-only not durable
	failedLogs := []ToolCallLog{
		{Tool: "document", Function: "create_document", Result: &tool.Result{Success: false, Error: "x"}},
		{Tool: "mcp", Function: "call_tool", Result: &tool.Result{Success: true, Data: json.RawMessage(`{}`)}},
		{Tool: "document", Function: "get_document", Result: &tool.Result{Success: true, Data: json.RawMessage(`{}`)}},
	}
	if arts := collectProactiveArtifacts(failedLogs); len(arts) != 0 {
		t.Errorf("failed/read-only should not produce artifacts: %+v", arts)
	}
	if hasProactiveDurableWrite(failedLogs) {
		t.Error("failed/read-only/mcp should not count as durable write")
	}
}

func TestDecideProactiveFinish_RetryPriorityAndBoundaries(t *testing.T) {
	now := time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC)
	st := &proactiveAttemptState{}
	snap := testProactiveSnapshot("")
	dl := now.Add(time.Hour)
	run := testRunForDecision(now, 1, 6, &dl)
	// 参数非法 → finish_invalid
	badRetry := []string{
		`{"outcome":"retry","retry":{"reason":"x","delay_minutes":0}}`,
		`{"outcome":"retry","retry":{"reason":"x","delay_minutes":-1}}`,
		`{"outcome":"retry","retry":{"reason":"x","delay_minutes":1441}}`,
		`{"outcome":"retry","retry":{"reason":" ","delay_minutes":30}}`,
		`{"outcome":"retry","retry":{"reason":"x"}}`,
		`{"outcome":"retry","retry":{"reason":"x","delay_minutes":1.5}}`,
		`{"outcome":"retry","retry":{"reason":"x","delay_minutes":"30"}}`,
		`{"outcome":"retry"}`,
	}
	for _, raw := range badRetry {
		dec, _ := decideProactiveFinish(json.RawMessage(raw), run, snap, nil, now, st)
		if dec.state != model.ProactiveRunFailed || dec.errCode != "finish_invalid" {
			t.Errorf("bad retry %s → %+v", raw, dec)
		}
	}
	// 满次 → retry_exhausted（参数合法时优先于 durable write 检查）
	runMax := testRunForDecision(now, 6, 6, &dl)
	dec, _ := decideProactiveFinish(json.RawMessage(`{"outcome":"retry","retry":{"reason":"x","delay_minutes":30}}`), runMax, snap, nil, now, st)
	if dec.errCode != "retry_exhausted" {
		t.Errorf("max attempts retry should be retry_exhausted: %+v", dec)
	}
	// 恰等 deadline（now+60m == deadline）→ retry_exhausted
	runDl := testRunForDecision(now, 1, 6, &dl)
	dec, _ = decideProactiveFinish(json.RawMessage(`{"outcome":"retry","retry":{"reason":"x","delay_minutes":60}}`), runDl, snap, nil, now, st)
	if dec.errCode != "retry_exhausted" {
		t.Errorf("exact deadline retry should be retry_exhausted: %+v", dec)
	}
	// 写后 retry → retry_after_write
	writeLogs := []ToolCallLog{{Tool: "html", Function: "create", Result: &tool.Result{Success: true, Data: json.RawMessage(`{"artifact_id":"a1"}`)}}}
	dec, _ = decideProactiveFinish(json.RawMessage(`{"outcome":"retry","retry":{"reason":"x","delay_minutes":30}}`), run, snap, writeLogs, now, st)
	if dec.errCode != "retry_after_write" {
		t.Errorf("write then retry should be retry_after_write: %+v", dec)
	}
	// mcp.sync_recent 不算 durable write → 允许 retry
	syncLogs := []ToolCallLog{{Tool: "mcp", Function: "call_tool", Result: &tool.Result{Success: true, Data: json.RawMessage(`{"server":"mi-fitness","tool":"sync_recent"}`)}}}
	dec, res := decideProactiveFinish(json.RawMessage(`{"outcome":"retry","retry":{"reason":"数据未上传","delay_minutes":45}}`), run, snap, syncLogs, now, st)
	if dec.state != "retry" || !res.Success || !dec.retryNext.Equal(now.Add(45*time.Minute)) || dec.retryReason != "数据未上传" {
		t.Errorf("valid retry wrong: dec=%+v res=%+v", dec, res)
	}
	// 正好在 deadline 前 1 分钟 → 允许
	dec, _ = decideProactiveFinish(json.RawMessage(`{"outcome":"retry","retry":{"reason":"x","delay_minutes":59}}`), run, snap, nil, now, st)
	if dec.state != "retry" {
		t.Errorf("59m before deadline should be allowed: %+v", dec)
	}
}

func TestDecideProactiveFinish_NeedUserPermissionAndFailed(t *testing.T) {
	now := time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC)
	run := testRunForDecision(now, 1, 6, nil)
	snap := testProactiveSnapshot("")
	st := &proactiveAttemptState{}
	st.recordRefusal(model.ProactiveRefusal{Tool: "document", Function: "create_document", Grantable: true})
	st.recordRefusal(model.ProactiveRefusal{Tool: "record_memory", Function: "record_memory", Grantable: false})
	st.recordRefusal(model.ProactiveRefusal{Server: "mi-fitness", MCPTool: "write_health", Grantable: true})
	st.recordRefusal(model.ProactiveRefusal{Tool: "document", Function: "create_document", Grantable: true}) // duplicate
	// 空 summary/question、非法 kind → finish_invalid
	for _, raw := range []string{
		`{"outcome":"need_user","summary":"","need":{"kind":"info","question":"q"}}`,
		`{"outcome":"need_user","summary":"s","need":{"kind":"info","question":" "}}`,
		`{"outcome":"need_user","summary":"s","need":{"kind":"other","question":"q"}}`,
		`{"outcome":"need_user","summary":"s"}`,
		`{"outcome":"failed","error":" "}`,
		`{"outcome":"failed"}`,
		`{"outcome":"bogus"}`,
		`{bad`,
		`{"outcome":"done","summary":"x","unknown":1}`,
	} {
		dec, _ := decideProactiveFinish(json.RawMessage(raw), run, snap, nil, now, st)
		if dec.state != model.ProactiveRunFailed || dec.errCode != "finish_invalid" {
			t.Errorf("invalid %s → %+v", raw, dec)
		}
	}
	// info：不附权限清单
	dec, res := decideProactiveFinish(json.RawMessage(`{"outcome":"need_user","summary":"已记录部分","need":{"kind":"info","question":"本周喝咖啡了吗？"}}`), run, snap, nil, now, st)
	if dec.state != model.ProactiveRunNeedUser || !res.Success || dec.deliveryKind != model.ProactiveDeliveryQuestion {
		t.Errorf("need_user info: %+v res=%+v", dec, res)
	}
	if dec.question != "本周喝咖啡了吗？" || strings.Contains(dec.deliveryBody, "还需要授权") || len(dec.grantableDeny) != 0 {
		t.Errorf("info should not attach permission list: %+v", dec)
	}
	// permission：权限申请清单仅可授权项、去重、排序
	dec, _ = decideProactiveFinish(json.RawMessage(`{"outcome":"need_user","summary":"已记录部分","need":{"kind":"permission","question":"能授权写文档吗？"}}`), run, snap, nil, now, st)
	if dec.state != model.ProactiveRunNeedUser || dec.deliveryKind != model.ProactiveDeliveryPermission {
		t.Errorf("need_user permission: %+v", dec)
	}
	if strings.Join(dec.grantableDeny, "|") != "document.create_document|mcp: mi-fitness / write_health" {
		t.Errorf("grantable deny list wrong: %+v", dec.grantableDeny)
	}
	if strings.Contains(dec.deliveryBody, "record_memory") {
		t.Errorf("non-grantable refusal leaked into permission body: %s", dec.deliveryBody)
	}
	if !strings.Contains(dec.deliveryBody, "还需要授权") || !strings.Contains(dec.deliveryBody, "mcp: mi-fitness / write_health") {
		t.Errorf("permission body missing denied list: %s", dec.deliveryBody)
	}
	// failed 合法
	dec, res = decideProactiveFinish(json.RawMessage(`{"outcome":"failed","error":"接口 500"}`), run, snap, nil, now, st)
	if dec.state != model.ProactiveRunFailed || dec.errCode != "failed" || dec.errorText != "接口 500" || !res.Success {
		t.Errorf("failed outcome wrong: %+v res=%+v", dec, res)
	}
}

func TestDecideProactiveFinish_CardCopy(t *testing.T) {
	now := time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC)
	run := testRunForDecision(now, 1, 6, nil)
	snap := testProactiveSnapshot("")
	st := &proactiveAttemptState{}
	// done 带卡片字段：空白折叠、与完整 deliveryBody 互不污染、不触发 DisallowUnknownFields
	logs := []ToolCallLog{{Tool: "document", Function: "create_document", Result: &tool.Result{Success: true, Data: json.RawMessage(`{"id":"doc-1"}`)}}}
	dec, res := decideProactiveFinish(json.RawMessage(`{"outcome":"done","summary":"完整总结","card_title":"  昨晚睡了\n7h20m  ","card_body":"深睡\t1h50m，\n已写入睡眠台账","artifacts":[{"type":"document","id":"doc-1"}]}`), run, snap, logs, now, st)
	if dec.state != model.ProactiveRunDone || !res.Success {
		t.Fatalf("done with card copy failed: dec=%+v res=%+v", dec, res)
	}
	if dec.deliveryCardTitle != "昨晚睡了 7h20m" || dec.deliveryCardBody != "深睡 1h50m， 已写入睡眠台账" {
		t.Errorf("card copy wrong: title=%q body=%q", dec.deliveryCardTitle, dec.deliveryCardBody)
	}
	if dec.deliveryBody != "完整总结\n\n产出：\n- document: doc-1" {
		t.Errorf("delivery body should stay full summary+artifacts: %q", dec.deliveryBody)
	}
	// 缺省 / null / 空白 / 只填一个字段
	for _, tc := range []struct {
		raw         string
		wantTitle   string
		wantBody    string
		wantState   string
		wantErrCode string
	}{
		{`{"outcome":"done","summary":"s"}`, "", "", model.ProactiveRunDone, ""},
		{`{"outcome":"done","summary":"s","card_title":null,"card_body":null}`, "", "", model.ProactiveRunDone, ""},
		{`{"outcome":"done","summary":"s","card_title":" ","card_body":" \n\t "}`, "", "", model.ProactiveRunDone, ""},
		{`{"outcome":"done","summary":"s","card_title":"只有标题"}`, "只有标题", "", model.ProactiveRunDone, ""},
		{`{"outcome":"done","summary":"s","card_body":"只有正文"}`, "", "只有正文", model.ProactiveRunDone, ""},
		{`{"outcome":"done","summary":"s","card_title":123}`, "", "", model.ProactiveRunFailed, "finish_invalid"},
		{`{"outcome":"done","summary":"s","card_body":["x"]}`, "", "", model.ProactiveRunFailed, "finish_invalid"},
	} {
		dec, _ := decideProactiveFinish(json.RawMessage(tc.raw), run, snap, nil, now, st)
		if dec.state != tc.wantState || dec.errCode != tc.wantErrCode {
			t.Errorf("%s: state=%s errCode=%s want %s/%s", tc.raw, dec.state, dec.errCode, tc.wantState, tc.wantErrCode)
			continue
		}
		if dec.deliveryCardTitle != tc.wantTitle || dec.deliveryCardBody != tc.wantBody {
			t.Errorf("%s: card title=%q body=%q want %q/%q", tc.raw, dec.deliveryCardTitle, dec.deliveryCardBody, tc.wantTitle, tc.wantBody)
		}
	}
	// 超长截断：标题 24 rune / 正文 80 rune
	longArgs, _ := json.Marshal(map[string]any{"outcome": "done", "summary": "s", "card_title": strings.Repeat("标", 30), "card_body": strings.Repeat("文", 100)})
	dec, res = decideProactiveFinish(longArgs, run, snap, nil, now, st)
	if dec.state != model.ProactiveRunDone || !res.Success || dec.deliveryCardTitle != strings.Repeat("标", 24) || dec.deliveryCardBody != strings.Repeat("文", 80) {
		t.Errorf("overlong card copy not truncated: state=%s titleLen=%d bodyLen=%d", dec.state, len([]rune(dec.deliveryCardTitle)), len([]rune(dec.deliveryCardBody)))
	}
	// need_user(info/permission) 带/不带卡片字段
	dec, res = decideProactiveFinish(json.RawMessage(`{"outcome":"need_user","summary":"已记录部分","card_title":"需要你确认","card_body":"请确认是否继续记录","need":{"kind":"info","question":"本周喝咖啡了吗？"}}`), run, snap, nil, now, st)
	if dec.state != model.ProactiveRunNeedUser || !res.Success || dec.deliveryCardTitle != "需要你确认" || dec.deliveryCardBody != "请确认是否继续记录" {
		t.Errorf("need_user with card copy wrong: %+v res=%+v", dec, res)
	}
	st.recordRefusal(model.ProactiveRefusal{Server: "mi-fitness", MCPTool: "write_health", Grantable: true})
	dec, _ = decideProactiveFinish(json.RawMessage(`{"outcome":"need_user","summary":"已记录部分","need":{"kind":"permission","question":"能授权写入吗？"}}`), run, snap, nil, now, st)
	if dec.state != model.ProactiveRunNeedUser || dec.deliveryCardTitle != "" || dec.deliveryCardBody != "" {
		t.Errorf("permission without card copy should fall back: %+v", dec)
	}
	if !strings.Contains(dec.deliveryBody, "还需要授权") || !strings.Contains(dec.deliveryBody, "mcp: mi-fitness / write_health") {
		t.Errorf("permission fallback body missing denied list: %s", dec.deliveryBody)
	}
	dec, _ = decideProactiveFinish(json.RawMessage(`{"outcome":"need_user","summary":"已记录部分","card_title":"需要授权","card_body":"请授权写入健康数据","need":{"kind":"permission","question":"能授权写入吗？"}}`), run, snap, nil, now, st)
	if dec.state != model.ProactiveRunNeedUser || dec.deliveryCardTitle != "需要授权" || dec.deliveryCardBody != "请授权写入健康数据" {
		t.Errorf("permission with card copy wrong: %+v", dec)
	}
	// retry / failed：合法字符串卡片字段被忽略；非字符串仍严格失败
	for _, raw := range []string{
		`{"outcome":"retry","retry":{"reason":"x","delay_minutes":30},"card_title":"ignored","card_body":"ignored"}`,
	} {
		dec, res := decideProactiveFinish(json.RawMessage(raw), run, snap, nil, now, st)
		if dec.state != "retry" || !res.Success || dec.deliveryCardTitle != "" || dec.deliveryCardBody != "" {
			t.Errorf("retry with card copy should ignore: %+v res=%+v", dec, res)
		}
	}
	dec, res = decideProactiveFinish(json.RawMessage(`{"outcome":"failed","error":"接口 500","card_title":"x","card_body":"y"}`), run, snap, nil, now, st)
	if dec.state != model.ProactiveRunFailed || dec.errCode != "failed" || !res.Success || dec.deliveryCardTitle != "" || dec.deliveryCardBody != "" {
		t.Errorf("failed with card copy should ignore: %+v res=%+v", dec, res)
	}
	for _, raw := range []string{
		`{"outcome":"retry","retry":{"reason":"x","delay_minutes":30},"card_title":123}`,
		`{"outcome":"failed","error":"x","card_body":true}`,
	} {
		dec, _ := decideProactiveFinish(json.RawMessage(raw), run, snap, nil, now, st)
		if dec.state != model.ProactiveRunFailed || dec.errCode != "finish_invalid" {
			t.Errorf("non-string card copy should fail strict decode: %s → %+v", raw, dec)
		}
	}
}

func TestMiniReAct_ProactiveFinishSingleAndMixedAndForced(t *testing.T) {
	reg := newProactiveTestRegistry(newDocFakeTool("doc-1"), nil)
	finishTools := reg.GetLLMToolsFiltered([]string{"proactive_finish"})
	docDef := reg.GetLLMToolsFiltered([]string{"document"})[0]
	// 只保留 create_document 的 def（模拟 toolset）
	docDef.Functions = docDef.Functions[:2]
	tools := []llm.ToolDefinition{docDef, finishTools[0]}
	mk := func(client *proactiveScriptLLM, handler func(tc tool.ToolCall, logs []ToolCallLog) *tool.Result, maxIter int) *MiniReAct {
		return NewMiniReAct(&MiniReActConfig{
			Client: client, Tools: tools, ToolRegistry: reg, SystemPrompt: "sys", UserID: "u1", ConvID: "conv1",
			MaxIterations: maxIter, Caller: "proactive-test", TerminalTool: "proactive_finish",
			TerminalHandler: handler, FinalRoundPrompt: proactiveForcedFinishPrompt,
		})
	}
	// 1) 正常轮单独 finish → 立即停（1 call），不入强制轮
	var calls int
	client := &proactiveScriptLLM{responses: []llm.Message{fakeFinishCall("f1", map[string]any{"outcome": "done", "summary": "ok"})}}
	m := mk(client, func(tc tool.ToolCall, logs []ToolCallLog) *tool.Result {
		calls++
		if tc.Function != "finish" {
			t.Errorf("unexpected terminal func %s", tc.Function)
		}
		return &tool.Result{Success: true}
	}, 5)
	res, err := m.Run(context.Background(), "brief")
	if err != nil || !res.TerminalCalled || calls != 1 || client.callCount() != 1 || len(client.requests()[0].Tools) != 2 {
		t.Fatalf("single finish: res=%+v err=%v calls=%d reqs=%d", res, err, calls, client.callCount())
	}
	// 2) 正常轮 mixed（finish + 普通工具）→ 全部不执行各回错误，继续下一轮；下一轮单独 finish 成功
	docTool := reg.Get("document").(*fakeProactiveServerTool)
	mixed := llm.Message{ToolCalls: []llm.ToolCall{
		{ID: "a", Function: llm.ToolCallFunction{Name: "document__create_document", Arguments: `{"title":"x","content":"y"}`}},
		{ID: "b", Function: llm.ToolCallFunction{Name: "proactive_finish__finish", Arguments: `{"outcome":"done","summary":"ok"}`}},
	}}
	client = &proactiveScriptLLM{responses: []llm.Message{mixed, fakeFinishCall("f2", map[string]any{"outcome": "done", "summary": "ok"})}}
	calls = 0
	m = mk(client, func(tc tool.ToolCall, logs []ToolCallLog) *tool.Result { calls++; return &tool.Result{Success: true} }, 5)
	res, err = m.Run(context.Background(), "brief")
	if err != nil || !res.TerminalCalled || calls != 1 || client.callCount() != 2 {
		t.Fatalf("mixed then finish: res=%+v err=%v calls=%d reqs=%d", res, err, calls, client.callCount())
	}
	if docTool.callCount() != 0 {
		t.Errorf("mixed round must not execute any tool, doc calls=%d", docTool.callCount())
	}
	// 第二轮请求里应含两条 tool 错误
	second := client.requests()[1].Messages
	errCount := 0
	for _, msg := range second {
		if msg.Role == "tool" && strings.Contains(msg.Content, "必须单独调用") {
			errCount++
		}
	}
	if errCount != 2 {
		t.Errorf("mixed round should reply tool error for each call, got %d", errCount)
	}
	// 3) 正常轮纯文本 → 立即进强制收尾轮；强制轮 tools 只有 proactive_finish；单独 finish 成功
	client = &proactiveScriptLLM{responses: []llm.Message{{Content: "我先想想"}, fakeFinishCall("f3", map[string]any{"outcome": "done", "summary": "ok"})}}
	calls = 0
	m = mk(client, func(tc tool.ToolCall, logs []ToolCallLog) *tool.Result { calls++; return &tool.Result{Success: true} }, 5)
	res, err = m.Run(context.Background(), "brief")
	if err != nil || !res.TerminalCalled || calls != 1 || client.callCount() != 2 {
		t.Fatalf("text then forced finish: res=%+v err=%v calls=%d reqs=%d", res, err, calls, client.callCount())
	}
	forcedReq := client.requests()[1]
	if len(forcedReq.Tools) != 1 || forcedReq.Tools[0].Name != "proactive_finish" {
		t.Errorf("forced round tools must be only proactive_finish: %+v", forcedReq.Tools)
	}
	lastMsg := forcedReq.Messages[len(forcedReq.Messages)-1]
	if lastMsg.Role != "user" || lastMsg.Content != proactiveForcedFinishPrompt {
		t.Errorf("forced round should append finish prompt as user msg: %+v", lastMsg)
	}
	// 4) 强制轮纯文本 / 混用 / 调普通工具 → TerminalCalled=false，无第二次补救调用；总调用数 == maxIterations
	for name, forcedResp := range map[string]llm.Message{
		"text":  {Content: "还是不调"},
		"mixed": mixed,
		"other": fakeToolCall("d", "document__create_document", `{}`),
	} {
		client = &proactiveScriptLLM{responses: []llm.Message{fakeToolCall("t1", "document__get_document", `{}`), forcedResp}}
		calls = 0
		m = mk(client, func(tc tool.ToolCall, logs []ToolCallLog) *tool.Result { calls++; return &tool.Result{Success: true} }, 2)
		res, err = m.Run(context.Background(), "brief")
		if err != nil {
			t.Fatalf("%s: err=%v", name, err)
		}
		if res.TerminalCalled || calls != 0 || client.callCount() != 2 {
			t.Errorf("%s: forced no-finish should TerminalCalled=false, calls=%d handler=%d", name, client.callCount(), calls)
		}
		if len(client.requests()[1].Tools) != 1 || client.requests()[1].Tools[0].Name != "proactive_finish" {
			t.Errorf("%s: forced round tools wrong", name)
		}
	}
	// 5) 强制轮单 finish 参数错 → handler 仍被调用（由 runner 判 finish_invalid）
	client = &proactiveScriptLLM{responses: []llm.Message{{Content: "text"}, fakeFinishCall("f4", map[string]any{"outcome": "bogus"})}}
	calls = 0
	var seenArgs json.RawMessage
	m = mk(client, func(tc tool.ToolCall, logs []ToolCallLog) *tool.Result {
		calls++
		seenArgs = tc.Args
		return &tool.Result{Success: false, Error: "invalid"}
	}, 2)
	res, err = m.Run(context.Background(), "brief")
	if err != nil || !res.TerminalCalled || calls != 1 || !strings.Contains(string(seenArgs), "bogus") || client.callCount() != 2 {
		t.Fatalf("forced invalid finish: res=%+v err=%v calls=%d reqs=%d args=%s", res, err, calls, client.callCount(), seenArgs)
	}
}

func TestMiniReAct_ToolGateAndOwnerOverride(t *testing.T) {
	reg := newProactiveTestRegistry(newDocFakeTool("doc-1"), nil)
	docDef := reg.GetLLMToolsFiltered([]string{"document"})[0]
	docDef.Functions = docDef.Functions[:2]
	client := &proactiveScriptLLM{responses: []llm.Message{
		fakeToolCall("t1", "document__delete_document", `{}`),
		fakeFinishCall("f1", map[string]any{"outcome": "done", "summary": "ok"}),
	}}
	gated := false
	m := NewMiniReAct(&MiniReActConfig{
		Client: client, Tools: []llm.ToolDefinition{docDef, reg.GetLLMToolsFiltered([]string{"proactive_finish"})[0]},
		ToolRegistry: reg, SystemPrompt: "sys", UserID: "u1", ConvID: "c1", MaxIterations: 4,
		TerminalTool: "proactive_finish",
		TerminalHandler: func(tc tool.ToolCall, logs []ToolCallLog) *tool.Result {
			return &tool.Result{Success: true}
		},
		ToolGate: func(tc tool.ToolCall) *tool.Result {
			if tc.Function == "delete_document" {
				gated = true
				return &tool.Result{Success: false, Error: "permission_denied: 硬禁"}
			}
			return nil
		},
	})
	res, err := m.Run(context.Background(), "brief")
	if err != nil || !res.TerminalCalled || !gated {
		t.Fatalf("gate test: res=%+v err=%v gated=%v", res, err, gated)
	}
	if reg.Get("document").(*fakeProactiveServerTool).callCount() != 0 {
		t.Error("gated tool must not execute")
	}
	// owner override: client_tool_call payload.owner == "proactive:<runID>"
	bridge := NewClientToolBridge()
	clientTool := ClientTool{ServerName: "mcp", Name: "call_tool", Description: "call", Parameters: map[string]interface{}{"type": "object"}}
	var gotOwner string
	var mu sync.Mutex
	client = &proactiveScriptLLM{responses: []llm.Message{
		fakeToolCall("c1", "mcp__call_tool", `{"server":"s","tool":"t"}`),
		fakeFinishCall("f2", map[string]any{"outcome": "done", "summary": "ok"}),
	}}
	m2 := NewMiniReAct(&MiniReActConfig{
		Client: client, Tools: buildClientToolDefs([]ClientTool{clientTool}, reg), ToolRegistry: reg,
		SystemPrompt: "sys", UserID: "u1", ConvID: "convX", MaxIterations: 3,
		TerminalTool: "proactive_finish",
		TerminalHandler: func(tc tool.ToolCall, logs []ToolCallLog) *tool.Result {
			return &tool.Result{Success: true}
		},
		SubAgent: SubAgentExt{
			ClientTools:   []ClientTool{clientTool},
			ClientBridge:  bridge,
			OwnerOverride: "proactive:run-override",
			TurnID:        "",
		},
		OnEvent: func(evt *llm.StreamEvent) bool {
			if evt.Type == "client_tool_call" {
				var p map[string]any
				_ = json.Unmarshal([]byte(evt.Content), &p)
				mu.Lock()
				gotOwner, _ = p["owner"].(string)
				mu.Unlock()
				callID, _ := p["call_id"].(string)
				go func() { _ = bridge.OnResult(callID, "u1", ClientToolResult{Result: json.RawMessage(`{"ok":true}`)}) }()
			}
			return true
		},
	})
	res, err = m2.Run(context.Background(), "brief")
	if err != nil || !res.TerminalCalled {
		t.Fatalf("client tool owner test: res=%+v err=%v", res, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if gotOwner != "proactive:run-override" {
		t.Errorf("owner override not applied: %q", gotOwner)
	}
}

func TestBuildProactiveToolset_FailClosedAndStable(t *testing.T) {
	doc := newDocFakeTool("doc-1")
	html := newHTMLFakeTool("art-1")
	reg := newProactiveTestRegistry(doc, html)
	// 空 grant：仅 base + proactive_finish
	ts, err := buildProactiveToolset(&model.ProactiveGrant{Version: 1}, nil, reg)
	if err != nil {
		t.Fatalf("empty grant: %v", err)
	}
	defNames := map[string]bool{}
	for _, d := range ts.defs {
		defNames[d.Name] = true
	}
	for _, want := range []string{"datetime", "calculator", "raw_content", "proactive_finish"} {
		if !defNames[want] {
			t.Errorf("empty grant missing base/finish %q", want)
		}
	}
	for _, bad := range []string{"document", "html", "web", "image", "record_memory", "proactive", "expose_tools", "ui", "shell"} {
		if defNames[bad] {
			t.Errorf("empty grant must not include %q", bad)
		}
	}
	// 只给 document 4 个函数：同组其它函数/工具不下发；P3 未写入不自动注入
	grant := &model.ProactiveGrant{Version: 1, Server: map[string][]string{"document": {"get_document", "create_document", "update_document", "query_documents"}}}
	ts, err = buildProactiveToolset(grant, nil, reg)
	if err != nil {
		t.Fatal(err)
	}
	var docDef *llm.ToolDefinition
	for i := range ts.defs {
		if ts.defs[i].Name == "document" {
			docDef = &ts.defs[i]
		}
		if ts.defs[i].Name == "html" || ts.defs[i].Name == "image" || ts.defs[i].Name == "web" {
			t.Errorf("unauthorized tool leaked: %s", ts.defs[i].Name)
		}
	}
	if docDef == nil || len(docDef.Functions) != 4 {
		t.Fatalf("document def should have exactly 4 functions: %+v", docDef)
	}
	for _, f := range docDef.Functions {
		if f.Name == "delete_document" || f.Name == "push_card" || f.Name == "reply_annotation" {
			t.Errorf("forbidden function leaked: %s", f.Name)
		}
	}
	// 只给 html patch
	ts, _ = buildProactiveToolset(&model.ProactiveGrant{Version: 1, Server: map[string][]string{"html": {"patch"}}}, nil, reg)
	if len(ts.defs) != 5 { // base3 + html + finish
		t.Errorf("html patch defs count=%d", len(ts.defs))
	}
	// 只给 client fs.read：只下发 fs.read（不含 write/edit/shell/ui）；缺工具报错
	clientTools := []ClientTool{
		{ServerName: "fs", Name: "read", Description: "read", Parameters: map[string]interface{}{"type": "object"}},
		{ServerName: "fs", Name: "write", Description: "write", Parameters: map[string]interface{}{"type": "object"}},
		{ServerName: "shell", Name: "run", Description: "run", Parameters: map[string]interface{}{"type": "object"}},
		{ServerName: "ui", Name: "ask_user", Description: "ask", Parameters: map[string]interface{}{"type": "object"}},
	}
	ts, err = buildProactiveToolset(&model.ProactiveGrant{Version: 1, Client: map[string][]string{"fs": {"read"}}}, clientTools, reg)
	if err != nil {
		t.Fatalf("client fs read: %v", err)
	}
	var fsDef *llm.ToolDefinition
	for i := range ts.defs {
		switch ts.defs[i].Name {
		case "fs":
			fsDef = &ts.defs[i]
		case "shell", "ui":
			t.Errorf("shell/ui must never enter proactive toolset")
		}
	}
	if fsDef == nil || len(fsDef.Functions) != 1 || fsDef.Functions[0].Name != "read" {
		t.Errorf("fs def should only contain read: %+v", fsDef)
	}
	if len(ts.clientTools) != 1 || ts.clientTools[0].Name != "read" {
		t.Errorf("clientTools should be filtered: %+v", ts.clientTools)
	}
	// 缺客户端能力报错
	if _, err := buildProactiveToolset(&model.ProactiveGrant{Version: 1, Client: map[string][]string{"fs": {"write"}}}, clientTools[:1], reg); err == nil {
		t.Error("missing granted client function should error")
	}
	// 给 MCP pair：需 clientTools 有 mcp 元工具；只下发元工具
	mcpClient := []ClientTool{{ServerName: "mcp", Name: "call_tool", Description: "call", Parameters: map[string]interface{}{"type": "object"}}}
	ts, err = buildProactiveToolset(&model.ProactiveGrant{Version: 1, MCP: []model.ProactiveMCPGrant{{Server: "s", Tools: []string{"t"}}}}, mcpClient, reg)
	if err != nil {
		t.Fatalf("mcp toolset: %v", err)
	}
	foundMCP := false
	for _, d := range ts.defs {
		if d.Name == "mcp" {
			foundMCP = true
			if len(d.Functions) != 1 || d.Functions[0].Name != "call_tool" {
				t.Errorf("mcp def should only include provided meta call_tool: %+v", d.Functions)
			}
		}
	}
	if !foundMCP {
		t.Error("mcp definition missing")
	}
	// 字节稳定：同 grant 两次构建 defs JSON 完全一致
	a, _ := json.Marshal(ts.defs)
	ts2, _ := buildProactiveToolset(&model.ProactiveGrant{Version: 1, MCP: []model.ProactiveMCPGrant{{Server: "s", Tools: []string{"t"}}}}, mcpClient, reg)
	b, _ := json.Marshal(ts2.defs)
	if string(a) != string(b) {
		t.Errorf("toolset defs not byte-stable:\n%s\n%s", a, b)
	}
	// proactive_finish 不在主循环/普通 worker 组目录：Catalog visible=false 且 Groups 空
	fin := reg.Get("proactive_finish").(*tool.ProactiveFinishTool)
	if entry, visible := fin.Catalog(); visible || len(entry.Groups) != 0 || entry.ShortDesc == "" {
		t.Errorf("proactive_finish catalog wrong: %+v visible=%v", entry, visible)
	}
	if !containsStringInSlice(mainLoopServerTools, "proactive") || containsStringInSlice(mainLoopServerTools, "proactive_finish") {
		t.Errorf("main loop tools wrong: %v", mainLoopServerTools)
	}
}

func containsStringInSlice(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// —— runner/scheduler integration setup ——

type proactiveAgentEnv struct {
	o    *Orchestrator
	repo *service.ProactiveRepo
	conv *service.ConversationRepo
	msg  *service.MessageRepo
	db   *gorm.DB
	reg  *tool.Registry
	doc  *fakeProactiveServerTool
	html *fakeProactiveServerTool
	now  time.Time
}

func setupProactiveAgent(t *testing.T, client *proactiveScriptLLM) *proactiveAgentEnv {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "agent-proactive.db")
	db, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.Conversation{}, &model.Message{}, &model.ProactiveTask{}, &model.ProactiveRun{}, &model.ProactiveDelivery{}); err != nil {
		t.Fatal(err)
	}
	runtime := service.NewConversationRuntime()
	convRepo := service.NewConversationRepo(db, runtime)
	msgRepo := service.NewMessageRepo(db, runtime)
	prepo := service.NewProactiveRepo(db)
	doc := newDocFakeTool("doc-1")
	html := newHTMLFakeTool("art-1")
	reg := newProactiveTestRegistry(doc, html)
	cfg := config.ProactiveConfig{
		DefaultMaxAttempts: 6, DefaultDeadlineHours: 6, RunTimeoutSeconds: 30,
		MaxIterations: 25, DeliveryTTLDays: 7, ClientRetryDelaySeconds: 30,
	}
	orch := New(&OrchestratorConfig{
		FlashClient: client, Registry: reg, MsgRepo: msgRepo, ConvRepo: convRepo,
		WorkerRoleRepo: noopWorkerRoleStore{}, ProactiveRepo: prepo, ProactiveConfig: cfg,
		ClientBridge: NewClientToolBridge(),
	})
	now := time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC)
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil && sqlDB != nil {
			_ = sqlDB.Close()
		}
	})
	return &proactiveAgentEnv{o: orch, repo: prepo, conv: convRepo, msg: msgRepo, db: db, reg: reg, doc: doc, html: html, now: now}
}

func (e *proactiveAgentEnv) seedTaskRun(t *testing.T, snap *model.ProactiveConfigSnapshot, trigger string, scheduled time.Time, attempt int) *model.ProactiveRun {
	t.Helper()
	if snap == nil {
		snap = testProactiveSnapshot("")
	}
	snapJSON, _ := json.Marshal(snap)
	now := e.now
	task := &model.ProactiveTask{
		ID: "t1", UserID: "u1", Name: snap.TaskName, Instruction: snap.Instruction, Status: model.ProactiveTaskActive,
		ScheduleKind: snap.ScheduleKind, CronExpr: snap.CronExpr, Timezone: snap.Timezone,
		GrantJSON:           `{"version":1,"server":{"document":["get_document","create_document","update_document"]}}`,
		RequiredOutputsJSON: `{"require_artifact":"` + snap.RequiredOutputs.RequireArtifact + `"}`,
		ConfirmedAt:         &now, CreatedAt: now, UpdatedAt: now,
	}
	if snap.RequiredOutputs.RequireArtifact == "" {
		task.RequiredOutputsJSON = `{}`
	}
	if err := e.db.Create(task).Error; err != nil {
		t.Fatal(err)
	}
	var dl *time.Time
	if attempt > 0 {
		d := now.Add(6 * time.Hour)
		dl = &d
	}
	run := &model.ProactiveRun{
		ID: "r1", UserID: "u1", TaskID: "t1", Trigger: trigger, OccurrenceKey: "sched:1",
		ScheduledFor: scheduled, ConfigSnapshotJSON: string(snapJSON), RequiresClient: snap.Grant.RequiresClient(),
		State: model.ProactiveRunRunning, AttemptCount: attempt, MaxAttempts: 6, DeadlineAt: dl,
		NextAttemptAt: now, StartedAt: &now, CreatedAt: now, UpdatedAt: now,
	}
	if err := e.db.Create(run).Error; err != nil {
		t.Fatal(err)
	}
	return run
}

func TestProactiveRunner_DoneFlowHiddenConversationAndDelivery(t *testing.T) {
	client := &proactiveScriptLLM{responses: []llm.Message{
		fakeToolCall("c1", "document__create_document", `{"title":"睡眠台账","content":"2026-12-25 节","audience":"finished"}`),
		fakeFinishCall("f1", map[string]any{"outcome": "done", "summary": "已记录昨晚睡眠"}),
	}}
	env := setupProactiveAgent(t, client)
	run := env.seedTaskRun(t, testProactiveSnapshot("document"), model.ProactiveTriggerScheduled, env.now, 1)
	if err := env.o.RunProactiveWorker(context.Background(), run, ProactiveAttemptOptions{}); err != nil {
		t.Fatalf("worker: %v", err)
	}
	got, _ := env.repo.FindRunByIDAny(context.Background(), "r1")
	if got.State != model.ProactiveRunDone || got.Summary != "已记录昨晚睡眠" || got.FinishedAt == nil {
		t.Fatalf("run not done: %+v", got)
	}
	if got.WorkerConvID == "" {
		t.Fatal("worker_conv_id not set")
	}
	conv, err := env.conv.FindByID(context.Background(), got.WorkerConvID)
	if err != nil || conv == nil || !conv.Hidden || conv.ParentID != nil {
		t.Fatalf("hidden worker conversation wrong: %+v err=%v", conv, err)
	}
	extra, _ := env.conv.GetExtra(context.Background(), got.WorkerConvID)
	if extra.SubAgentType != "proactive_worker" || len(extra.WorkerTools) != 0 {
		t.Errorf("worker conv extra wrong: %+v", extra)
	}
	// 用户会话列表看不到 hidden
	list, total, _ := env.conv.ListByUser(context.Background(), "u1", 20, 0)
	if total != 0 || len(list) != 0 {
		t.Errorf("hidden conv leaked into user list: %+v", list)
	}
	// 消息 IsSubAgent=true（含工具消息）
	var msgs []model.Message
	env.db.Where("conversation_id = ?", got.WorkerConvID).Find(&msgs)
	if len(msgs) < 4 {
		t.Errorf("expected worker messages saved, got %d", len(msgs))
	}
	for _, m := range msgs {
		if !m.IsSubAgent {
			t.Errorf("worker message must be IsSubAgent=true: %+v", m)
		}
	}
	// delivery
	var d model.ProactiveDelivery
	if err := env.db.Where("run_id = ?", "r1").First(&d).Error; err != nil {
		t.Fatalf("delivery missing: %v", err)
	}
	if d.Kind != model.ProactiveDeliveryResult || d.State != model.ProactiveDeliveryPending || d.Title != "睡眠采集" || !strings.Contains(d.Body, "已记录昨晚睡眠") || !strings.Contains(d.Body, "doc-1") {
		t.Errorf("delivery wrong: %+v", d)
	}
	var art []model.ProactiveArtifact
	_ = json.Unmarshal([]byte(got.ArtifactsJSON), &art)
	if len(art) != 1 || art[0].Type != "document" || art[0].ID != "doc-1" {
		t.Errorf("artifacts wrong: %+v", art)
	}
	if env.doc.callCount() != 1 {
		t.Errorf("doc tool calls=%d", env.doc.callCount())
	}
	// 第二次 attempt（复用同一 hidden 会话）历史被载入，worker_conv_id 不变
	env2Client := client
	_ = env2Client
	// 直接再跑一次 reuse（AttemptCount=2，state running）
	got.State = model.ProactiveRunRunning
	got.AttemptCount = 2
	got.FinishedAt = nil
	env.db.Save(got)
	client.mu.Lock()
	client.responses = []llm.Message{fakeFinishCall("f2", map[string]any{"outcome": "done", "summary": "二次"})}
	client.mu.Unlock()
	if err := env.o.RunProactiveWorker(context.Background(), got, ProactiveAttemptOptions{}); err != nil {
		t.Fatalf("reuse worker: %v", err)
	}
	got2, _ := env.repo.FindRunByIDAny(context.Background(), "r1")
	if got2.WorkerConvID != got.WorkerConvID {
		t.Errorf("retry should reuse hidden conv: %s -> %s", got.WorkerConvID, got2.WorkerConvID)
	}
	var convCnt int64
	env.db.Model(&model.Conversation{}).Count(&convCnt)
	if convCnt != 1 {
		t.Errorf("reuse created extra hidden conv: %d", convCnt)
	}
	// 第二次请求的历史含首轮消息（非空初始历史）
	reqs := client.requests()
	secondReq := reqs[len(reqs)-1]
	if len(secondReq.Messages) < 4 {
		t.Errorf("reuse should load prior history, msgs=%d", len(secondReq.Messages))
	}
	briefMsg := secondReq.Messages[0]
	if briefMsg.Role != "user" || !strings.Contains(briefMsg.Content, "<proactive_task>") {
		t.Errorf("history should include prior brief")
	}
	// 新 brief 追加在最后
	last := secondReq.Messages[len(secondReq.Messages)-1]
	if !strings.Contains(last.Content, "<attempt>2/6</attempt>") {
		t.Errorf("second brief attempt wrong: %s", last.Content)
	}
}

func TestProactiveRunner_PermissionNeedUserAndRefusals(t *testing.T) {
	// grant 只含 document.get_document；模型调 create_document（未授权、可授权）+ record_memory（硬禁）→ 均拒绝
	client := &proactiveScriptLLM{responses: []llm.Message{
		fakeToolCall("c1", "document__create_document", `{"title":"x","content":"y"}`),
		// record_memory 不在 tools 中，但模拟幻觉调它（MiniReAct 原生 FC 可被脚本直接喂）
		fakeToolCall("c2", "record_memory__record_memory", `{"topic":"x"}`),
		fakeFinishCall("f1", map[string]any{"outcome": "need_user", "summary": "已读取台账", "need": map[string]any{"kind": "permission", "question": "能授权写台账吗？"}}),
	}}
	env := setupProactiveAgent(t, client)
	snap := &model.ProactiveConfigSnapshot{
		TaskName: "权限任务", Instruction: "x", ScheduleKind: model.ProactiveScheduleCron, CronExpr: "0 9 * * *", Timezone: "Asia/Shanghai",
		Grant: model.ProactiveGrant{Version: 1, Server: map[string][]string{"document": {"get_document"}}}, MaxAttempts: 6,
	}
	run := env.seedTaskRun(t, snap, model.ProactiveTriggerScheduled, env.now, 1)
	if err := env.o.RunProactiveWorker(context.Background(), run, ProactiveAttemptOptions{}); err != nil {
		t.Fatalf("worker: %v", err)
	}
	got, _ := env.repo.FindRunByIDAny(context.Background(), "r1")
	if got.State != model.ProactiveRunNeedUser {
		t.Fatalf("state=%s want need_user", got.State)
	}
	var d model.ProactiveDelivery
	env.db.Where("run_id = ?", "r1").First(&d)
	if d.Kind != model.ProactiveDeliveryPermission || d.Question != "能授权写台账吗？" || d.State != model.ProactiveDeliveryPending {
		t.Errorf("permission delivery wrong: %+v", d)
	}
	if !strings.Contains(d.Body, "document.create_document") || strings.Contains(d.Body, "record_memory") {
		t.Errorf("permission body should list only grantable refusal: %s", d.Body)
	}
	if env.doc.callCount() != 0 {
		t.Errorf("denied tool must not execute, doc calls=%d", env.doc.callCount())
	}
	refs, perr := got.ParseRefusals()
	if perr != nil {
		t.Fatalf("parse refusals: %v", perr)
	}
	if len(refs) != 2 {
		t.Errorf("refusals should include both grantable & hard refusals: %+v", refs)
	}
	hasGrantable, hasHard := false, false
	for _, r := range refs {
		if r.Tool == "document" && r.Function == "create_document" && r.Grantable {
			hasGrantable = true
		}
		if r.Tool == "record_memory" && !r.Grantable {
			hasHard = true
		}
	}
	if !hasGrantable || !hasHard {
		t.Errorf("refusal records wrong: %+v", refs)
	}
	// need_user(info) 不附权限清单
	client2 := &proactiveScriptLLM{responses: []llm.Message{
		fakeToolCall("c1", "document__create_document", `{}`),
		fakeFinishCall("f1", map[string]any{"outcome": "need_user", "summary": "已记录", "need": map[string]any{"kind": "info", "question": "咖啡？"}}),
	}}
	env2 := setupProactiveAgent(t, client2)
	run2 := env2.seedTaskRun(t, snap, model.ProactiveTriggerScheduled, env2.now, 1)
	if err := env2.o.RunProactiveWorker(context.Background(), run2, ProactiveAttemptOptions{}); err != nil {
		t.Fatal(err)
	}
	var d2 model.ProactiveDelivery
	env2.db.Where("run_id = ?", "r1").First(&d2)
	if d2.Kind != model.ProactiveDeliveryQuestion || strings.Contains(d2.Body, "还需要授权") {
		t.Errorf("info delivery should not include permission list: %+v", d2)
	}
}

func TestProactiveRunner_RetryReuseAndCrossMidnightDates(t *testing.T) {
	// scheduled_for = 上海 23:50（UTC 15:50）；retry 到次日 00:10（UTC 16:10）
	client := &proactiveScriptLLM{responses: []llm.Message{
		fakeFinishCall("f1", map[string]any{"outcome": "retry", "retry": map[string]any{"reason": "数据未上传", "delay_minutes": 20}}),
	}}
	env := setupProactiveAgent(t, client)
	scheduled := time.Date(2026, 12, 25, 15, 50, 0, 0, time.UTC)
	run := env.seedTaskRun(t, testProactiveSnapshot(""), model.ProactiveTriggerScheduled, scheduled, 0)
	// attempt 0 → 模拟 claim 成 attempt 1
	env.db.Model(&model.ProactiveRun{}).Where("id = ?", "r1").Updates(map[string]any{"attempt_count": 1})
	run.AttemptCount = 1
	if err := env.o.RunProactiveWorker(context.Background(), run, ProactiveAttemptOptions{Now: func() time.Time { return scheduled }}); err != nil {
		t.Fatal(err)
	}
	got, _ := env.repo.FindRunByIDAny(context.Background(), "r1")
	if got.State != model.ProactiveRunPending || !got.NextAttemptAt.Equal(scheduled.Add(20*time.Minute)) || got.RetryReason != "数据未上传" {
		t.Fatalf("retry state wrong: %+v", got)
	}
	conv1 := got.WorkerConvID
	if conv1 == "" {
		t.Fatal("worker conv should be kept for retry")
	}
	// attempt 2 at 次日 00:10 上海（UTC 16:10）：claim 后运行，brief 日期用原 occurrence 时区日（2026-12-25 / 12-24）
	claimAt := time.Date(2026, 12, 25, 16, 10, 0, 0, time.UTC)
	got.State = model.ProactiveRunRunning
	got.AttemptCount = 2
	got.StartedAt = &claimAt
	env.db.Save(got)
	client.mu.Lock()
	client.responses = []llm.Message{fakeFinishCall("f2", map[string]any{"outcome": "done", "summary": "成功"})}
	client.mu.Unlock()
	if err := env.o.RunProactiveWorker(context.Background(), got, ProactiveAttemptOptions{Now: func() time.Time { return claimAt }}); err != nil {
		t.Fatal(err)
	}
	got2, _ := env.repo.FindRunByIDAny(context.Background(), "r1")
	if got2.State != model.ProactiveRunDone || got2.WorkerConvID != conv1 {
		t.Errorf("retry reuse wrong: %+v", got2)
	}
	foundBrief := false
	for _, req := range client.requests() {
		for _, m := range req.Messages {
			if m.Role == "user" && strings.Contains(m.Content, "<local_date>2026-12-25</local_date>") &&
				strings.Contains(m.Content, "<previous_local_date>2026-12-24</previous_local_date>") &&
				strings.Contains(m.Content, "<last_retry>数据未上传</last_retry>") &&
				strings.Contains(m.Content, "<attempt>2/6</attempt>") {
				foundBrief = true
			}
		}
	}
	if !foundBrief {
		t.Errorf("retry brief should keep original occurrence local dates & last_retry & attempt 2")
	}
	// manual run 日期取 claim 时刻
	client.mu.Lock()
	client.responses = []llm.Message{fakeFinishCall("f3", map[string]any{"outcome": "done", "summary": "manual"})}
	client.mu.Unlock()
	manual := testRunForDecision(claimAt, 1, 6, nil)
	manual.Trigger = model.ProactiveTriggerManual
	manual.StartedAt = &claimAt
	manual.OccurrenceKey = "manual:1"
	manual.ConfigSnapshotJSON = run.ConfigSnapshotJSON
	env.db.Create(manual)
	if err := env.o.RunProactiveWorker(context.Background(), manual, ProactiveAttemptOptions{Now: func() time.Time { return claimAt }}); err != nil {
		t.Fatal(err)
	}
	reqs := client.requests()
	lastReq := reqs[len(reqs)-1]
	brief := lastReq.Messages[len(lastReq.Messages)-1].Content
	if !strings.Contains(brief, "<local_date>2026-12-26</local_date>") {
		t.Errorf("manual brief should use claim local date 2026-12-26: %s", brief)
	}
}

func TestProactiveRunner_DisconnectInsuranceTimeoutAndFailures(t *testing.T) {
	// 1) 断流无 durable write → pending_client
	client := &proactiveScriptLLM{responses: []llm.Message{fakeFinishCall("f", map[string]any{"outcome": "done", "summary": "x"})}}
	env := setupProactiveAgent(t, client)
	run := env.seedTaskRun(t, testProactiveSnapshot(""), model.ProactiveTriggerScheduled, env.now, 1)
	run.RequiresClient = true
	env.db.Save(run)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := env.o.RunProactiveWorker(ctx, run, ProactiveAttemptOptions{ClientDisconnected: func() bool { return true }, Now: func() time.Time { return env.now }}); err != nil {
		t.Fatalf("disconnect worker: %v", err)
	}
	got, _ := env.repo.FindRunByIDAny(context.Background(), "r1")
	if got.State != model.ProactiveRunPendingClient || got.Error != "" || got.WorkerConvID != "" || !got.NextAttemptAt.Equal(env.now.Add(30*time.Second)) {
		t.Errorf("disconnect requeue wrong: %+v", got)
	}

	// 2) 断流前已有 durable write（doc create 成功后 ctx 取消）→ failed client_disconnected，不重试
	var cancelOnWrite context.CancelFunc
	env2 := setupProactiveAgent(t, nil)
	env2.doc.exec = func(fn string, args json.RawMessage) *tool.Result {
		if cancelOnWrite != nil {
			cancelOnWrite()
		}
		return &tool.Result{Success: true, Data: json.RawMessage(`{"id":"doc-1"}`)}
	}
	blockCtx, cancel := context.WithCancel(context.Background())
	cancelOnWrite = cancel
	script := &proactiveLLMStep{m: map[int]func(ctx context.Context) (llm.Message, error){}}
	env2.o.flashClient = &proactiveFuncLLM{fn: func(ctx context.Context, req *llm.ChatRequest, call int) (llm.Message, error) {
		if call == 1 {
			return fakeToolCall("c1", "document__create_document", `{"title":"x","content":"y"}`), nil
		}
		return llm.Message{}, ctx.Err()
	}}
	run2 := env2.seedTaskRun(t, testProactiveSnapshot(""), model.ProactiveTriggerScheduled, env2.now, 1)
	run2.RequiresClient = true
	env2.db.Save(run2)
	if err := env2.o.RunProactiveWorker(blockCtx, run2, ProactiveAttemptOptions{ClientDisconnected: func() bool { return true }, Now: func() time.Time { return env2.now }}); err != nil {
		t.Fatalf("durable disconnect worker: %v", err)
	}
	got2, _ := env2.repo.FindRunByIDAny(context.Background(), "r1")
	if got2.State != model.ProactiveRunFailed || got2.Error != "client_disconnected" {
		t.Errorf("disconnect with durable write should fail client_disconnected: %+v", got2)
	}
	var d2Cnt int64
	env2.db.Model(&model.ProactiveDelivery{}).Where("run_id = ?", "r1").Count(&d2Cnt)
	if d2Cnt != 0 {
		t.Errorf("failed should have no delivery")
	}
	_ = script

	// 3) run_timeout → failed run_timeout（不退回 pending_client）
	env3 := setupProactiveAgent(t, nil)
	env3.o.flashClient = &proactiveFuncLLM{fn: func(ctx context.Context, req *llm.ChatRequest, call int) (llm.Message, error) {
		<-ctx.Done()
		return llm.Message{}, ctx.Err()
	}}
	run3 := env3.seedTaskRun(t, testProactiveSnapshot(""), model.ProactiveTriggerScheduled, env3.now, 1)
	run3.RequiresClient = true
	env3.db.Save(run3)
	tctx, tcancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer tcancel()
	if err := env3.o.RunProactiveWorker(tctx, run3, ProactiveAttemptOptions{ClientDisconnected: func() bool { return true }, Now: func() time.Time { return env3.now }}); err != nil {
		t.Fatalf("timeout worker: %v", err)
	}
	got3, _ := env3.repo.FindRunByIDAny(context.Background(), "r1")
	if got3.State != model.ProactiveRunFailed || got3.Error != "run_timeout" {
		t.Errorf("timeout should fail run_timeout (not requeue): %+v", got3)
	}

	// 4) 强制轮未调用 finish → failed finish_not_called（max_iterations=2，总 LLM 调用=2）
	env4 := setupProactiveAgent(t, nil)
	env4.o.proactiveCfg.MaxIterations = 2
	client4 := &proactiveScriptLLM{responses: []llm.Message{{Content: "text1"}, {Content: "text2"}}}
	env4.o.flashClient = client4
	run4 := env4.seedTaskRun(t, testProactiveSnapshot(""), model.ProactiveTriggerScheduled, env4.now, 1)
	if err := env4.o.RunProactiveWorker(context.Background(), run4, ProactiveAttemptOptions{}); err != nil {
		t.Fatal(err)
	}
	got4, _ := env4.repo.FindRunByIDAny(context.Background(), "r1")
	if got4.State != model.ProactiveRunFailed || got4.Error != "finish_not_called" || client4.callCount() != 2 {
		t.Errorf("finish_not_called wrong: state=%s err=%s calls=%d", got4.State, got4.Error, client4.callCount())
	}

	// 5) 强制轮唯一调用但参数非法 → failed finish_invalid
	env5 := setupProactiveAgent(t, nil)
	env5.o.proactiveCfg.MaxIterations = 2
	client5 := &proactiveScriptLLM{responses: []llm.Message{{Content: "text"}, fakeFinishCall("f", map[string]any{"outcome": "bogus"})}}
	env5.o.flashClient = client5
	run5 := env5.seedTaskRun(t, testProactiveSnapshot(""), model.ProactiveTriggerScheduled, env5.now, 1)
	if err := env5.o.RunProactiveWorker(context.Background(), run5, ProactiveAttemptOptions{}); err != nil {
		t.Fatal(err)
	}
	got5, _ := env5.repo.FindRunByIDAny(context.Background(), "r1")
	if got5.State != model.ProactiveRunFailed || !strings.Contains(got5.Error, "finish_invalid") || client5.callCount() != 2 {
		t.Errorf("forced invalid finish wrong: %+v calls=%d", got5, client5.callCount())
	}

	// 6) require_artifact 缺失 → failed missing_required_artifact；写后 retry → failed retry_after_write
	env6 := setupProactiveAgent(t, nil)
	client6 := &proactiveScriptLLM{responses: []llm.Message{fakeFinishCall("f", map[string]any{"outcome": "done", "summary": "x"})}}
	env6.o.flashClient = client6
	run6 := env6.seedTaskRun(t, testProactiveSnapshot("document"), model.ProactiveTriggerScheduled, env6.now, 1)
	if err := env6.o.RunProactiveWorker(context.Background(), run6, ProactiveAttemptOptions{}); err != nil {
		t.Fatal(err)
	}
	got6, _ := env6.repo.FindRunByIDAny(context.Background(), "r1")
	if got6.State != model.ProactiveRunFailed || !strings.Contains(got6.Error, "missing_required_artifact") {
		t.Errorf("missing artifact wrong: %+v", got6)
	}
	env7 := setupProactiveAgent(t, nil)
	client7 := &proactiveScriptLLM{responses: []llm.Message{
		fakeToolCall("c1", "document__create_document", `{"title":"x","content":"y"}`),
		fakeFinishCall("f", map[string]any{"outcome": "retry", "retry": map[string]any{"reason": "r", "delay_minutes": 30}}),
	}}
	env7.o.flashClient = client7
	run7 := env7.seedTaskRun(t, testProactiveSnapshot(""), model.ProactiveTriggerScheduled, env7.now, 1)
	if err := env7.o.RunProactiveWorker(context.Background(), run7, ProactiveAttemptOptions{}); err != nil {
		t.Fatal(err)
	}
	got7, _ := env7.repo.FindRunByIDAny(context.Background(), "r1")
	if got7.State != model.ProactiveRunFailed || !strings.Contains(got7.Error, "retry_after_write") {
		t.Errorf("retry after write wrong: %+v", got7)
	}
}

// 简化 func-based LLM。
type proactiveFuncLLM struct {
	fn func(ctx context.Context, req *llm.ChatRequest, call int) (llm.Message, error)
	n  int
}

func (f *proactiveFuncLLM) next(ctx context.Context, req *llm.ChatRequest) (llm.Message, error) {
	f.n++
	return f.fn(ctx, req, f.n)
}
func (f *proactiveFuncLLM) Chat(ctx context.Context, req *llm.ChatRequest) (<-chan *llm.StreamEvent, error) {
	return nil, errors.New("not used")
}
func (f *proactiveFuncLLM) ChatSync(ctx context.Context, req *llm.ChatRequest) (llm.Message, error) {
	return f.next(ctx, req)
}
func (f *proactiveFuncLLM) ChatWithRawJSON(ctx context.Context, body json.RawMessage) (llm.Message, error) {
	return llm.Message{}, errors.New("not used")
}
func (f *proactiveFuncLLM) BuildSystemPrompt(base string, t []llm.ToolDefinition) string { return base }
func (f *proactiveFuncLLM) ModelName() string                                            { return "func" }

type proactiveLLMStep struct {
	m map[int]func(ctx context.Context) (llm.Message, error)
}

func TestProactiveScheduler_ScanOrderSlotsAndRecovery(t *testing.T) {
	// fake LLM 立即 finish done
	baseClient := &proactiveScriptLLM{step: func(ctx context.Context, req *llm.ChatRequest, call int) (llm.Message, error) {
		return fakeFinishCall("f", map[string]any{"outcome": "done", "summary": "ok"}), nil
	}}
	env := setupProactiveAgent(t, baseClient)
	now := env.now
	// 任务 1：due cron next=now（应物化/claim/执行）；另建 2 个任务 due
	mkTask := func(id string, next time.Time, grant string) {
		task := &model.ProactiveTask{
			ID: id, UserID: "u1", Name: "T-" + id, Instruction: "x", Status: model.ProactiveTaskActive,
			ScheduleKind: model.ProactiveScheduleCron, CronExpr: "0 9 * * *", Timezone: "Asia/Shanghai",
			NextScheduledFor: &next, GrantJSON: grant, RequiredOutputsJSON: `{}`, ConfirmedAt: &now, CreatedAt: now, UpdatedAt: now,
		}
		if err := env.db.Create(task).Error; err != nil {
			t.Fatal(err)
		}
	}
	grant := `{"version":1,"server":{"document":["get_document"]}}`
	mkTask("taskA", now, grant)
	mkTask("taskB", now, grant)
	mkTask("taskC", now, grant)
	// 一个 attempt0 超 24h 的 pending run（应在本轮过期判定为 missed，不被 claim）
	env.db.Create(&model.ProactiveTask{ID: "taskOld", UserID: "u1", Name: "old", Instruction: "x", Status: model.ProactiveTaskActive, ScheduleKind: model.ProactiveScheduleCron, CronExpr: "0 9 * * *", Timezone: "Asia/Shanghai", GrantJSON: grant, RequiredOutputsJSON: `{}`, CreatedAt: now, UpdatedAt: now})
	env.db.Create(&model.ProactiveRun{ID: "old-run", UserID: "u1", TaskID: "taskOld", Trigger: model.ProactiveTriggerScheduled, OccurrenceKey: "sched:1", ScheduledFor: now.Add(-25 * time.Hour), State: model.ProactiveRunPending, MaxAttempts: 6, NextAttemptAt: now, ConfigSnapshotJSON: `{"task_name":"old","instruction":"x","timezone":"Asia/Shanghai","grant":{"version":3},"required_outputs":{}}`})
	// 孤儿 running 超时（非活跃）→ stale_running
	oldStart := now.Add(-3 * time.Hour)
	env.db.Create(&model.ProactiveRun{ID: "orphan", UserID: "u1", TaskID: "taskOld", Trigger: model.ProactiveTriggerScheduled, OccurrenceKey: "sched:2", ScheduledFor: now.Add(-3 * time.Hour), State: model.ProactiveRunRunning, MaxAttempts: 6, NextAttemptAt: now, StartedAt: &oldStart, ConfigSnapshotJSON: `{}`})
	// 过期 delivery
	env.db.Create(&model.ProactiveDelivery{ID: "d-exp", UserID: "u1", TaskID: "taskA", TaskName: "T", RunID: "rx", Kind: model.ProactiveDeliveryResult, Title: "T", Body: "b", State: model.ProactiveDeliveryPending, CreatedAt: now, ExpiresAt: now})
	// 槽位限制 2
	sched := NewProactiveScheduler(env.o, config.ProactiveConfig{MaxConcurrentRuns: 2, RunTimeoutSeconds: 30, MaxIterations: 25, DefaultMaxAttempts: 6, DeliveryTTLDays: 7}).WithSchedulerClock(func() time.Time { return now })
	sched.RunOnce(context.Background())
	sched.Wait()
	// 应：3 个任务物化 3 条 run，其中 2 条已 done，1 条仍 pending（槽位限制只 claim 2；完成后再下一轮取第 3）
	var taskRuns []model.ProactiveRun
	env.db.Where("task_id IN ?", []string{"taskA", "taskB", "taskC"}).Find(&taskRuns)
	var done, pending int
	for _, r := range taskRuns {
		switch r.State {
		case model.ProactiveRunDone:
			done++
		case model.ProactiveRunPending:
			pending++
		}
	}
	if len(taskRuns) != 3 || done != 2 || pending != 1 {
		t.Errorf("slot limit scan should leave 1 pending: total=%d done=%d pending=%d", len(taskRuns), done, pending)
	}
	// old-run 应 missed（过期判定先于 claim，未消耗 attempt）；orphan stale_running；d-exp expired
	oldRun, _ := env.repo.FindRunByIDAny(context.Background(), "old-run")
	if oldRun.State != model.ProactiveRunMissed || oldRun.AttemptCount != 0 {
		t.Errorf("expired pending should be missed before claim: %+v", oldRun)
	}
	orphan, _ := env.repo.FindRunByIDAny(context.Background(), "orphan")
	if orphan.State != model.ProactiveRunFailed || orphan.Error != "stale_running" {
		t.Errorf("stale orphan wrong: %+v", orphan)
	}
	var dExp model.ProactiveDelivery
	env.db.Where("id = ?", "d-exp").First(&dExp)
	if dExp.State != model.ProactiveDeliveryExpired {
		t.Errorf("delivery should be expired by scan")
	}
	// 下一轮槽位释放后取第 3 个
	sched.RunOnce(context.Background())
	sched.Wait()
	if n, _, _ := env.repo.ListRuns(context.Background(), "u1", "", "", 100, 0); len(n) < 4 {
		t.Errorf("runs missing")
	}
	env.db.Where("task_id IN ?", []string{"taskA", "taskB", "taskC"}).Find(&taskRuns)
	done = 0
	for _, r := range taskRuns {
		if r.State == model.ProactiveRunDone {
			done++
		}
	}
	if done != 3 {
		t.Errorf("after next scan all 3 should be done, got %d", done)
	}
	// 启动孤儿回收
	env.db.Create(&model.ProactiveRun{ID: "orphan-start", UserID: "u1", TaskID: "taskOld", Trigger: model.ProactiveTriggerScheduled, OccurrenceKey: "sched:3", ScheduledFor: now, State: model.ProactiveRunRunning, MaxAttempts: 6, NextAttemptAt: now, StartedAt: &oldStart, ConfigSnapshotJSON: `{}`})
	sched.RecoverOnStartup(context.Background())
	os, _ := env.repo.FindRunByIDAny(context.Background(), "orphan-start")
	if os.State != model.ProactiveRunFailed || os.Error != "scheduler_restarted" {
		t.Errorf("startup orphan recovery wrong: %+v", os)
	}
}

func TestProactiveScheduler_FailuresNoDeliveryAndDeliveredOnceOnRetry(t *testing.T) {
	// 失败/重试过程无投递：runner 已覆盖单 attempt；scheduler 跑 retry 任务一次得 pending，不产生 delivery
	client := &proactiveScriptLLM{responses: []llm.Message{
		fakeFinishCall("f1", map[string]any{"outcome": "retry", "retry": map[string]any{"reason": "等数据", "delay_minutes": 45}}),
	}}
	env := setupProactiveAgent(t, client)
	now := env.now
	task := &model.ProactiveTask{
		ID: "taskR", UserID: "u1", Name: "retry任务", Instruction: "x", Status: model.ProactiveTaskActive,
		ScheduleKind: model.ProactiveScheduleCron, CronExpr: "0 9 * * *", Timezone: "Asia/Shanghai",
		NextScheduledFor: &now, GrantJSON: `{"version":1,"server":{"document":["get_document"]}}`, RequiredOutputsJSON: `{}`,
		ConfirmedAt: &now, CreatedAt: now, UpdatedAt: now,
	}
	env.db.Create(task)
	sched := NewProactiveScheduler(env.o, config.ProactiveConfig{MaxConcurrentRuns: 2, RunTimeoutSeconds: 30, MaxIterations: 25, DefaultMaxAttempts: 6, DeliveryTTLDays: 7}).WithSchedulerClock(func() time.Time { return now })
	sched.RunOnce(context.Background())
	sched.Wait()
	var run model.ProactiveRun
	if err := env.db.Where("task_id = ?", "taskR").First(&run).Error; err != nil {
		t.Fatal(err)
	}
	if run.State != model.ProactiveRunPending || !run.NextAttemptAt.Equal(now.Add(45*time.Minute)) || run.AttemptCount != 1 {
		t.Errorf("retry run state wrong: %+v", run)
	}
	var dCnt int64
	env.db.Model(&model.ProactiveDelivery{}).Count(&dCnt)
	if dCnt != 0 {
		t.Errorf("retry should produce no delivery: %d", dCnt)
	}
	// 下一轮（到点后）claim 成功 → done → 只一条 delivery
	later := now.Add(46 * time.Minute)
	sched2 := NewProactiveScheduler(env.o, config.ProactiveConfig{MaxConcurrentRuns: 2, RunTimeoutSeconds: 30, MaxIterations: 25, DefaultMaxAttempts: 6, DeliveryTTLDays: 7}).WithSchedulerClock(func() time.Time { return later })
	client.mu.Lock()
	client.responses = []llm.Message{fakeFinishCall("f2", map[string]any{"outcome": "done", "summary": "成功"})}
	client.mu.Unlock()
	sched2.RunOnce(context.Background())
	sched2.Wait()
	env.db.Where("task_id = ?", "taskR").First(&run)
	if run.State != model.ProactiveRunDone || run.AttemptCount != 2 {
		t.Errorf("second attempt should done attempt=2: %+v", run)
	}
	env.db.Model(&model.ProactiveDelivery{}).Count(&dCnt)
	if dCnt != 1 {
		t.Errorf("done should create exactly 1 delivery: %d", dCnt)
	}
}

func TestProactivePrompt_SystemAndBrief(t *testing.T) {
	sys := buildProactiveWorkerSystemPrompt(100, 1800)
	for _, sub := range []string{"proactive_finish", "need_user", "不要写记忆", "强制收尾轮", "100", "1800", "card_title", "card_body"} {
		if !strings.Contains(sys, sub) {
			t.Errorf("system prompt missing %q", sub)
		}
	}
	if !strings.Contains(proactiveForcedFinishPrompt, "card_title") || !strings.Contains(proactiveForcedFinishPrompt, "card_body") {
		t.Errorf("forced finish prompt missing card copy requirement: %s", proactiveForcedFinishPrompt)
	}
	snap := testProactiveSnapshot("document")
	scheduled := time.Date(2026, 12, 25, 15, 50, 0, 0, time.UTC) // 上海 23:50
	run := testRunForDecision(scheduled, 2, 6, nil)
	run.RetryReason = "数据未上传"
	run.Trigger = model.ProactiveTriggerScheduled
	brief := buildProactiveBrief(run, snap, scheduled.Add(24*time.Hour))
	for _, sub := range []string{
		"<name>睡眠采集</name>", "拉取昨晚睡眠并写台账", "<local_date>2026-12-25</local_date>", "<previous_local_date>2026-12-24</previous_local_date>",
		"<attempt>2/6</attempt>", "<last_retry>数据未上传</last_retry>", "必须产出 artifact 类型：document", "<occurrence_key>sched:1</occurrence_key>",
	} {
		if !strings.Contains(brief, sub) {
			t.Errorf("brief missing %q:\n%s", sub, brief)
		}
	}
	// XML 转义
	snap.Instruction = "<script>alert(1)</script> & stuff"
	brief = buildProactiveBrief(run, snap, scheduled)
	if strings.Contains(brief, "<script>") || !strings.Contains(brief, "&lt;script&gt;") {
		t.Errorf("brief should escape instruction XML: %s", brief)
	}
}

func TestProactiveRunner_MCPCallToolPairGateBeforeClientDispatch(t *testing.T) {
	// 授权 pair 放行；未授权 pair 在服务端 gate 拦截、不发出 client_tool_call 帧
	client := &proactiveScriptLLM{responses: []llm.Message{
		fakeToolCall("c1", "mcp__call_tool", `{"server":"mi-fitness","tool":"write_health"}`),
		fakeFinishCall("f1", map[string]any{"outcome": "need_user", "summary": "已尝试", "need": map[string]any{"kind": "permission", "question": "能给权限吗？"}}),
	}}
	env := setupProactiveAgent(t, client)
	snap := &model.ProactiveConfigSnapshot{
		TaskName: "MCP任务", Instruction: "x", ScheduleKind: model.ProactiveScheduleCron, CronExpr: "0 9 * * *", Timezone: "Asia/Shanghai",
		Grant:       model.ProactiveGrant{Version: 1, MCP: []model.ProactiveMCPGrant{{Server: "mi-fitness", Tools: []string{"sync_recent"}}}},
		MaxAttempts: 6,
	}
	run := env.seedTaskRun(t, snap, model.ProactiveTriggerScheduled, env.now, 1)
	var emittedFrames []string
	opts := ProactiveAttemptOptions{
		ClientTools: []ClientTool{
			{ServerName: "mcp", Name: "call_tool", Description: "call", Parameters: map[string]interface{}{"type": "object"}},
			{ServerName: "mcp", Name: "list_tools", Description: "list", Parameters: map[string]interface{}{"type": "object"}},
		},
		Emit: func(evt *llm.StreamEvent) bool {
			emittedFrames = append(emittedFrames, evt.Type)
			return true
		},
	}
	if err := env.o.RunProactiveWorker(context.Background(), run, opts); err != nil {
		t.Fatal(err)
	}
	if len(emittedFrames) != 0 {
		t.Errorf("unauthorized mcp.call_tool must not emit client_tool_call frame, got %v", emittedFrames)
	}
	got, _ := env.repo.FindRunByIDAny(context.Background(), "r1")
	if got.State != model.ProactiveRunNeedUser {
		t.Fatalf("state=%s want need_user", got.State)
	}
	var d model.ProactiveDelivery
	env.db.Where("run_id = ?", "r1").First(&d)
	if d.Kind != model.ProactiveDeliveryPermission || !strings.Contains(d.Body, "mcp: mi-fitness / write_health") {
		t.Errorf("permission delivery should include unauthorized mcp pair: %+v", d)
	}
	// 授权 pair：gate 放行 → 发出 client_tool_call（owner=proactive:<runId>）→ 客户端回传结果 → finish done
	client2 := &proactiveScriptLLM{responses: []llm.Message{
		fakeToolCall("c2", "mcp__call_tool", `{"server":"mi-fitness","tool":"sync_recent","arguments":{}}`),
		fakeFinishCall("f2", map[string]any{"outcome": "done", "summary": "同步成功"}),
	}}
	env2 := setupProactiveAgent(t, client2)
	run2 := env2.seedTaskRun(t, snap, model.ProactiveTriggerScheduled, env2.now, 1)
	frames := 0
	opts2 := opts
	opts2.Emit = func(evt *llm.StreamEvent) bool {
		if evt.Type != "client_tool_call" {
			return true
		}
		frames++
		var p map[string]any
		if err := json.Unmarshal([]byte(evt.Content), &p); err != nil {
			t.Errorf("bad client_tool_call payload: %v", err)
			return false
		}
		if p["owner"] != "proactive:r1" {
			t.Errorf("owner=%v want proactive:r1", p["owner"])
		}
		callID, _ := p["call_id"].(string)
		go func() {
			_ = env2.o.clientBridge.OnResult(callID, "u1", ClientToolResult{Result: json.RawMessage(`{"synced":true}`)})
		}()
		return true
	}
	if err := env2.o.RunProactiveWorker(context.Background(), run2, opts2); err != nil {
		t.Fatal(err)
	}
	if frames != 1 {
		t.Errorf("authorized mcp pair should dispatch exactly 1 client_tool_call, got %d", frames)
	}
	got2, _ := env2.repo.FindRunByIDAny(context.Background(), "r1")
	if got2.State != model.ProactiveRunDone || got2.Summary != "同步成功" {
		t.Errorf("authorized call flow should finish done: %+v", got2)
	}
}
