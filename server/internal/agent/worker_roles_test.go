package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"xhan-helper/internal/agent/promptbuilder"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/tool"
)

// ---- fake worker role store ----

type fakeWorkerRoleStore struct {
	mu        sync.Mutex
	roles     map[string][]model.WorkerRole
	listCalls int
	findCalls int
	listErr   error
	findErr   error
}

func newFakeWorkerRoleStore(roles ...model.WorkerRole) *fakeWorkerRoleStore {
	f := &fakeWorkerRoleStore{roles: map[string][]model.WorkerRole{}}
	for _, r := range roles {
		f.roles[r.UserID] = append(f.roles[r.UserID], r)
	}
	return f
}

func (f *fakeWorkerRoleStore) ListEnabledByUser(ctx context.Context, userID string) ([]model.WorkerRole, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listCalls++
	if f.listErr != nil {
		return nil, f.listErr
	}
	var out []model.WorkerRole
	for _, r := range f.roles[userID] {
		if r.Enabled {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b model.WorkerRole) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

func (f *fakeWorkerRoleStore) FindByName(ctx context.Context, userID, name string) (*model.WorkerRole, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.findCalls++
	if f.findErr != nil {
		return nil, f.findErr
	}
	for _, r := range f.roles[userID] {
		if r.Name == name {
			cp := r
			return &cp, nil
		}
	}
	return nil, nil
}

func (f *fakeWorkerRoleStore) setRoles(roles ...model.WorkerRole) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.roles = map[string][]model.WorkerRole{}
	for _, r := range roles {
		f.roles[r.UserID] = append(f.roles[r.UserID], r)
	}
}

func (f *fakeWorkerRoleStore) calls() (int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.listCalls, f.findCalls
}

// ---- registry stubs ----

var bookkeepingReadOnlyNames = []string{
	"query_bills", "get_bill_by_id", "get_monthly_stats", "get_category_stats",
	"get_category_options", "get_owner_options", "push_card",
}

func registerBookkeepingStub(reg *tool.Registry) {
	all := append(append([]string{}, bookkeepingReadOnlyNames...), "create_bill", "update_bill", "batch_update_bills", "cancel_bill")
	ro := make(map[string]bool)
	for _, n := range bookkeepingReadOnlyNames {
		ro[n] = true
	}
	reg.Register(&ephemeralMockTool{
		name: "bookkeeping", fns: all, readOnly: ro,
		catalog: &tool.CatalogEntry{ShortDesc: "只读账单查询与统计（worker 组仅只读；写账单仅主循环）。", Funcs: bookkeepingReadOnlyNames[:3], Groups: []string{tool.WorkerGroupBookkeeping}},
	})
}

func registerDocStub(reg *tool.Registry) {
	reg.Register(&ephemeralMockTool{
		name: "document", fns: []string{"get_document", "update_document"},
		readOnly: map[string]bool{"get_document": true},
		catalog:  &tool.CatalogEntry{ShortDesc: "文档", Funcs: []string{"get_document", "update_document"}, Groups: []string{tool.WorkerGroupContent}},
	})
}

func roleRegistry() *tool.Registry {
	reg := registryWithUnifiedSearch()
	registerBookkeepingStub(reg)
	registerDocStub(reg)
	return reg
}

func makeTestRole(name, playbook string, groups []string, wl map[string][]string, effort string, maxIter, timeout int) model.WorkerRole {
	r := model.WorkerRole{
		ID: "id-" + name, UserID: "u1", Name: name, Description: "角色描述", Playbook: playbook,
		ReasoningEffort: effort, MaxIterations: maxIter, TimeoutSeconds: timeout, Enabled: true,
	}
	r.SetRoleConfig(groups, wl)
	return r
}

// deadlineSyncMockLLM — 记录 ChatSync ctx 剩余预算的 syncMockLLM。
type deadlineSyncMockLLM struct {
	syncMockLLM
	remainings []time.Duration
}

func (m *deadlineSyncMockLLM) ChatSync(ctx context.Context, req *llm.ChatRequest) (llm.Message, error) {
	if dl, ok := ctx.Deadline(); ok {
		m.remainings = append(m.remainings, time.Until(dl))
	}
	return m.syncMockLLM.ChatSync(ctx, req)
}

type countingNoCallLLM struct{ calls int }

func (m *countingNoCallLLM) ChatSync(ctx context.Context, req *llm.ChatRequest) (llm.Message, error) {
	m.calls++
	return llm.Message{}, nil
}
func (m *countingNoCallLLM) Chat(ctx context.Context, req *llm.ChatRequest) (<-chan *llm.StreamEvent, error) {
	m.calls++
	return nil, nil
}
func (m *countingNoCallLLM) ChatWithRawJSON(ctx context.Context, body json.RawMessage) (llm.Message, error) {
	m.calls++
	return llm.Message{}, nil
}
func (m *countingNoCallLLM) BuildSystemPrompt(base string, tools []llm.ToolDefinition) string {
	return base
}
func (m *countingNoCallLLM) ModelName() string { return "pro" }

func funcsOfDef(defs []llm.ToolDefinition, name string) []string {
	for _, d := range defs {
		if d.Name == name {
			out := make([]string, len(d.Functions))
			for i, f := range d.Functions {
				out[i] = f.Name
			}
			return out
		}
	}
	return nil
}

func TestBuildWorkerToolset_BookkeepingReadOnlyAndAllowExpose(t *testing.T) {
	reg := roleRegistry()
	// 通用 worker：bookkeeping 组只有 7 个只读函数，allowed 精确到函数，且 1<5 会注入 expose_tools。
	ts, err := buildWorkerToolset([]string{"bookkeeping"}, nil, nil, reg, true)
	if err != nil {
		t.Fatal(err)
	}
	if got := funcsOfDef(ts.defs, "bookkeeping"); !slices.Equal(got, bookkeepingReadOnlyNames) {
		t.Fatalf("bookkeeping defs functions = %v", got)
	}
	if !slices.Equal(ts.allowed["bookkeeping"], bookkeepingReadOnlyNames) {
		t.Fatalf("allowed[bookkeeping] = %v", ts.allowed["bookkeeping"])
	}
	if !containsToolName(ts.defs, "expose_tools") {
		t.Fatal("通用 worker 未全组时应注入 expose_tools")
	}
	if _, ok := ts.allowed["expose_tools"]; !ok {
		t.Fatal("allowed 应含 expose_tools")
	}
	if _, ok := ts.allowed["bookkeeping"]; !ok {
		t.Fatal("allowed 应含 bookkeeping")
	}
	// 角色 worker：allowExpose=false 即使组数 <5 也不注入 expose_tools。
	tsRole, err := buildWorkerToolset([]string{"bookkeeping"}, nil, nil, reg, false)
	if err != nil {
		t.Fatal(err)
	}
	if containsToolName(tsRole.defs, "expose_tools") {
		t.Fatal("allowExpose=false 不应下发 expose_tools")
	}
	if _, ok := tsRole.allowed["expose_tools"]; ok {
		t.Fatal("allowExpose=false 时 allowed 不应含 expose_tools")
	}
	// 角色白名单交集：只保留指定只读函数。
	ts2, err := buildWorkerToolset([]string{"bookkeeping"}, map[string][]string{"bookkeeping": {"query_bills", "get_monthly_stats"}}, nil, reg, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := funcsOfDef(ts2.defs, "bookkeeping"); !slices.Equal(got, []string{"query_bills", "get_monthly_stats"}) {
		t.Fatalf("role 交集 defs = %v", got)
	}
	if !slices.Equal(ts2.allowed["bookkeeping"], []string{"query_bills", "get_monthly_stats"}) || containsToolName(ts2.defs, "create_bill") {
		t.Fatalf("role 交集 allowed = %v", ts2.allowed["bookkeeping"])
	}
	// 显式拒绝：[] 合法，不下发不报错。
	ts3, err := buildWorkerToolset([]string{"bookkeeping"}, map[string][]string{"bookkeeping": {}}, nil, reg, false)
	if err != nil {
		t.Fatalf("显式拒绝应合法: %v", err)
	}
	if containsToolName(ts3.defs, "bookkeeping") {
		t.Fatal("显式拒绝的 bookkeeping 不应下发")
	}
	if _, ok := ts3.allowed["bookkeeping"]; ok {
		t.Fatal("显式拒绝的 bookkeeping 不应在 allowed")
	}
	// 角色白名单函数不存在 / 与组白名单交集为空（企图放行写函数）
	if _, err := buildWorkerToolset([]string{"bookkeeping"}, map[string][]string{"bookkeeping": {"nope"}}, nil, reg, false); err == nil || !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("不存在函数应报错: %v", err)
	}
	if _, err := buildWorkerToolset([]string{"bookkeeping"}, map[string][]string{"bookkeeping": {"create_bill"}}, nil, reg, false); err == nil || !strings.Contains(err.Error(), "交集为空") {
		t.Fatalf("写函数应与组白名单交集为空并报错: %v", err)
	}
	// 普通组（无组白名单）角色可限制函数：仅 get_document；通用 worker 可全量含 update_document。
	tsContent, err := buildWorkerToolset([]string{"content"}, map[string][]string{"document": {"get_document"}}, nil, reg, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := funcsOfDef(tsContent.defs, "document"); !slices.Equal(got, []string{"get_document"}) {
		t.Fatalf("content 角色函数过滤 = %v", got)
	}
	tsGeneric, err := buildWorkerToolset([]string{"content"}, nil, nil, reg, true)
	if err != nil {
		t.Fatal(err)
	}
	if got := funcsOfDef(tsGeneric.defs, "document"); !slices.Equal(got, []string{"get_document", "update_document"}) {
		t.Fatalf("通用 content 应全量函数 = %v", got)
	}
}

func TestBuildWorkerToolset_BookkeepingWithOtherGroups(t *testing.T) {
	reg := roleRegistry()
	// retrieval + bookkeeping：bookkeeping 组白名单不能误杀 retrieval 工具。
	ts, err := buildWorkerToolset([]string{"retrieval", "bookkeeping"}, nil, nil, reg, true)
	if err != nil {
		t.Fatal(err)
	}
	if got := funcsOfDef(ts.defs, "unified_search"); !slices.Equal(got, []string{"semantic_search", "keyword_search"}) {
		t.Fatalf("unified_search 定义应完整: %v", got)
	}
	if got := funcsOfDef(ts.defs, "bookkeeping"); !slices.Equal(got, bookkeepingReadOnlyNames) {
		t.Fatalf("bookkeeping 仍应只读: %v", got)
	}
	if v, ok := ts.allowed["unified_search"]; !ok || v != nil {
		t.Fatalf("unified_search allowed = (%v,%v), want (nil,true)", v, ok)
	}
	if !slices.Equal(ts.allowed["bookkeeping"], bookkeepingReadOnlyNames) {
		t.Fatalf("bookkeeping allowed = %v", ts.allowed["bookkeeping"])
	}

	// content + bookkeeping：document 工具完整保留，bookkeeping 仍只读。
	ts2, err := buildWorkerToolset([]string{"content", "bookkeeping"}, nil, nil, reg, true)
	if err != nil {
		t.Fatal(err)
	}
	if got := funcsOfDef(ts2.defs, "document"); !slices.Equal(got, []string{"get_document", "update_document"}) {
		t.Fatalf("document 定义应完整: %v", got)
	}
	if got := funcsOfDef(ts2.defs, "bookkeeping"); !slices.Equal(got, bookkeepingReadOnlyNames) {
		t.Fatalf("bookkeeping 仍应只读: %v", got)
	}

	// 角色 whitelist 限制 retrieval 工具 + bookkeeping 只读兜底。
	ts3, err := buildWorkerToolset([]string{"retrieval", "bookkeeping"}, map[string][]string{"unified_search": {"keyword_search"}}, nil, reg, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := funcsOfDef(ts3.defs, "unified_search"); !slices.Equal(got, []string{"keyword_search"}) {
		t.Fatalf("角色 retrieval 白名单 = %v", got)
	}
	if !slices.Equal(ts3.allowed["unified_search"], []string{"keyword_search"}) {
		t.Fatalf("allowed[unified_search] = %v", ts3.allowed["unified_search"])
	}
	if got := funcsOfDef(ts3.defs, "bookkeeping"); !slices.Equal(got, bookkeepingReadOnlyNames) {
		t.Fatalf("组合组 bookkeeping 仍应只读: %v", got)
	}
	if _, ok := ts3.allowed["expose_tools"]; ok || containsToolName(ts3.defs, "expose_tools") {
		t.Fatal("角色 worker 不应下发 expose_tools")
	}
}

func TestBuildWorkerToolset_ClientWhitelistUIAndFilesDeny(t *testing.T) {
	reg := roleRegistry()
	client := []ClientTool{
		{ServerName: "fs", Name: "glob"}, {ServerName: "fs", Name: "grep"}, {ServerName: "fs", Name: "read"}, {ServerName: "fs", Name: "write"},
		{ServerName: "shell", Name: "run"},
		{ServerName: "browser", Name: "agent_browser_open"},
	}
	// ui 显式拒绝：browser 组不注入 ui.ask_user，allowed 不含 ui。
	ts, err := buildWorkerToolset([]string{"browser"}, map[string][]string{"ui": {}}, client, reg, false)
	if err != nil {
		t.Fatal(err)
	}
	if containsToolName(ts.defs, "ui") {
		t.Fatal("ui:[] 不应注入 ui")
	}
	if _, ok := ts.allowed["ui"]; ok {
		t.Fatal("ui:[] 时 allowed 不应含 ui")
	}
	if !containsToolName(ts.defs, "browser") {
		t.Fatal("browser 客户端工具应保留")
	}
	// ui 指定 ask_user：注入且 allowed 精确到函数。
	ts2, err := buildWorkerToolset([]string{"browser"}, map[string][]string{"ui": {"ask_user"}}, client, reg, false)
	if err != nil {
		t.Fatal(err)
	}
	if !containsToolName(ts2.defs, "ui") || !slices.Equal(ts2.allowed["ui"], []string{"ask_user"}) {
		t.Fatalf("ui:ask_user 注入失败: allowed=%v defs=%v", ts2.allowed["ui"], toolNames(ts2.defs))
	}
	// ui 写展示名 ui.ask_user：运行期不匹配报错。
	if _, err := buildWorkerToolset([]string{"browser"}, map[string][]string{"ui": {"ui.ask_user"}}, client, reg, false); err == nil || !strings.Contains(err.Error(), "ask_user") {
		t.Fatalf("ui 展示名应不匹配报错: %v", err)
	}
	// 未写 ui 继承 browser 组默认（含 ui）。
	ts3, err := buildWorkerToolset([]string{"browser"}, nil, client, reg, false)
	if err != nil {
		t.Fatal(err)
	}
	if !containsToolName(ts3.defs, "ui") || !slices.Equal(ts3.allowed["ui"], []string{"ask_user"}) {
		t.Fatalf("默认 browser 应含 ui: allowed=%v", ts3.allowed["ui"])
	}
	// fs 白名单过滤：只保留 glob/grep/read，allowed 精确函数。
	ts4, err := buildWorkerToolset([]string{"files"}, map[string][]string{"fs": {"glob", "grep", "read"}}, client, reg, false)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ts4.allowed["fs"], []string{"glob", "grep", "read"}) || !slices.Equal(funcsOfDef(ts4.defs, "fs"), []string{"glob", "grep", "read"}) {
		t.Fatalf("fs 角色白名单过滤失败: allowed=%v defs=%v", ts4.allowed["fs"], funcsOfDef(ts4.defs, "fs"))
	}
	// fs 显式拒绝：不再要求客户端提供 fs（只要 shell 存在即可）。
	ts5, err := buildWorkerToolset([]string{"files"}, map[string][]string{"fs": {}}, client, reg, false)
	if err != nil {
		t.Fatalf("fs:[] 应合法且不要求 fs 工具: %v", err)
	}
	if containsToolName(ts5.defs, "fs") || containsToolName(ts5.defs, "shell") == false {
		t.Fatalf("fs:[] 后应只剩 shell: %v", toolNames(ts5.defs))
	}
	if _, ok := ts5.allowed["fs"]; ok {
		t.Fatal("fs:[] 时 allowed 不应含 fs")
	}
	// fs 显式要求但客户端 0 匹配 → 运行期报错。
	if _, err := buildWorkerToolset([]string{"files"}, map[string][]string{"fs": {"nope"}}, client, reg, false); err == nil || !strings.Contains(err.Error(), "未匹配到任何函数") {
		t.Fatalf("fs 明确要求 0 匹配应报错: %v", err)
	}
	// 全部客户端 server 显式拒绝 → 不再要求客户端在线（离线也能构建）。
	onlyBk := roleRegistry()
	ts6, err := buildWorkerToolset([]string{"files"}, map[string][]string{"fs": {}, "shell": {}}, nil, onlyBk, false)
	if err != nil {
		t.Fatalf("全部客户端拒绝后离线应可构建: %v", err)
	}
	if ts6.requiresClient {
		t.Fatal("全部客户端被拒绝时 requiresClient 应为 false")
	}
}

func TestValidateWorkerGroupSpecsPanicsOnMissingPlaybook(t *testing.T) {
	old := workerGroupSpecs[workerGroupBookkeeping]
	workerGroupSpecs[workerGroupBookkeeping] = workerGroupSpec{playbook: "  "}
	defer func() { workerGroupSpecs[workerGroupBookkeeping] = old }()
	defer func() {
		r := recover()
		if r == nil || !strings.Contains(panicTextAny(r), "bookkeeping") {
			t.Fatalf("缺 playbook 应 panic 含组名, got %v", r)
		}
	}()
	ValidateWorkerGroupSpecs()
}

func TestRunSubAgent_RoleTaskBudgetOverrideAndMutualExclusion(t *testing.T) {
	convRepo, msgRepo, _, cleanup := setupSubAgentRepos(t)
	defer cleanup()
	ctx := context.Background()
	if err := convRepo.Create(ctx, &model.Conversation{ID: "main-1", UserID: "u1"}); err != nil {
		t.Fatal(err)
	}
	role := makeTestRole("reviewer", "ROLE_PB", []string{"bookkeeping"}, nil, "low", 8, 120)
	store := newFakeWorkerRoleStore(role)
	mock := &deadlineSyncMockLLM{syncMockLLM: syncMockLLM{responses: []llm.Message{{Content: `<worker_result><summary>ok</summary></worker_result>`}}}}
	orch := newSubAgentOrchestrator(mock, convRepo, msgRepo)
	orch.registry = roleRegistry()
	orch.workerRoleRepo = store
	// task 显式预算覆盖角色默认
	res := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{
		Role: "reviewer", Description: "d", Objective: "o", ParentConvID: "main-1",
		MaxIterations: 10, TimeoutSeconds: 200,
	})
	if !res.Success {
		t.Fatalf("task 预算覆盖失败: %+v", res)
	}
	extra, _ := convRepo.GetExtra(ctx, res.ConvID)
	if extra.WorkerBudget.MaxIterations != 10 || extra.WorkerBudget.TimeoutSeconds != 200 {
		t.Fatalf("task 显式预算应优先于角色默认: %+v", extra.WorkerBudget)
	}
	if !strings.Contains(mock.reqs[0].SystemPrompt, "最多执行 9 轮工具调用") || !strings.Contains(mock.reqs[0].SystemPrompt, "总时长约 200 秒") {
		t.Fatalf("prompt 预算应以 task 显式值为准: %s", mock.reqs[0].SystemPrompt)
	}
	// 直接调 RunSubAgent 时 role+tools / role+legacy 也必须拒绝
	if res := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{Role: "reviewer", Tools: []string{"bookkeeping"}, Description: "d", Objective: "o", ParentConvID: "main-1"}); res.Success || !strings.Contains(res.Error, "互斥") {
		t.Fatalf("role+tools 应拒绝: %+v", res)
	}
	if res := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{Role: "reviewer", SubAgentType: "web_explore", Description: "d", Objective: "o", ParentConvID: "main-1"}); res.Success || !strings.Contains(res.Error, "subagent_type") {
		t.Fatalf("role+legacy 应拒绝: %+v", res)
	}
}

func TestWorkerExposeDefAndPlaybookAndValidation(t *testing.T) {
	def := workerExposeDef()
	if !strings.Contains(def.Description, "bookkeeping") {
		t.Fatalf("expose_tools 描述应含由 Order 生成的 bookkeeping: %s", def.Description)
	}
	enum := def.Functions[0].Parameters["properties"].(map[string]interface{})["groups"].(map[string]interface{})["items"].(map[string]interface{})["enum"].([]string)
	if !slices.Equal(enum, tool.WorkerGroupOrder) {
		t.Fatalf("expose enum = %v", enum)
	}
	ValidateWorkerGroupSpecs()
	if !strings.Contains(bookkeepingPlaybook, "只读") || !strings.Contains(bookkeepingPlaybook, "open_questions") {
		t.Fatalf("bookkeepingPlaybook 内容不符: %s", bookkeepingPlaybook)
	}
	// 通用 worker 起始 content，运行中 enable bookkeeping → 只读 7 函数 + 非空 playbook。
	reg := roleRegistry()
	e := newWorkerEnabler([]string{"content"}, nil, reg)
	add, err := e.Enable([]string{"bookkeeping"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(funcsOfDef(add.defs, "bookkeeping"), bookkeepingReadOnlyNames) {
		t.Fatalf("enable bookkeeping defs = %v", funcsOfDef(add.defs, "bookkeeping"))
	}
	if !strings.Contains(add.message, "bookkeeping（只读）") || !strings.Contains(add.message, bookkeepingPlaybook) {
		t.Fatalf("enable 应返回非空 bookkeeping playbook: %s", add.message)
	}
	// 通用 prompt 含旧 base 指令；角色 prompt 用角色版 base + 角色 playbook + 组 playbook。
	generic := buildWorkerSystemPrompt([]string{"bookkeeping"}, 20, 600)
	if !strings.Contains(generic, workerBasePrompt) || !strings.Contains(generic, bookkeepingPlaybook) {
		t.Fatalf("通用 prompt 不符")
	}
	rolePrompt := buildWorkerRoleSystemPrompt("ROLE_PLAYBOOK", []string{"bookkeeping"}, 8, 120)
	if !strings.Contains(rolePrompt, workerRoleBasePrompt) || !strings.Contains(rolePrompt, "ROLE_PLAYBOOK") || !strings.Contains(rolePrompt, bookkeepingPlaybook) {
		t.Fatalf("角色 prompt 不符: %s", rolePrompt)
	}
	for _, banned := range []string{"expose_tools", "task brief 的 tools 参数预声明"} {
		if strings.Contains(rolePrompt, banned) {
			t.Fatalf("角色 prompt 不应含 %q", banned)
		}
	}
	if strings.Contains(workerRoleBasePrompt, "expose_tools") {
		t.Fatal("workerRoleBasePrompt 不应提 expose_tools")
	}
	if !strings.Contains(rolePrompt, "最多执行 7 轮工具调用") || !strings.Contains(rolePrompt, "第 8 轮为强制总结轮") || !strings.Contains(rolePrompt, "总时长约 120 秒") {
		t.Fatalf("角色 prompt 预算展示不符: %s", rolePrompt)
	}
	// 空组 playbook 的接线错误由 ValidateWorkerGroupSpecs 抓（正常表通过，坏表 panic 单测见 tool 包）。
}

func TestRunSubAgent_RoleNewTaskSnapshotBudgetPromptAndFlash(t *testing.T) {
	convRepo, msgRepo, _, cleanup := setupSubAgentRepos(t)
	defer cleanup()
	ctx := context.Background()
	if err := convRepo.Create(ctx, &model.Conversation{ID: "main-1", UserID: "u1"}); err != nil {
		t.Fatal(err)
	}
	role := makeTestRole("ledger_reviewer", "ROLE_PLAYBOOK_TEXT", []string{"bookkeeping", "retrieval"},
		map[string][]string{"bookkeeping": {"query_bills", "get_monthly_stats"}}, "high", 8, 120)
	roleClientRole := makeTestRole("bookkeeping_review", "只读账单复盘", []string{"bookkeeping"}, nil, "", 0, 0)
	store := newFakeWorkerRoleStore(role, roleClientRole)
	mock := &deadlineSyncMockLLM{syncMockLLM: syncMockLLM{responses: []llm.Message{{Content: `<worker_result><summary>统计完成</summary></worker_result>`}}}}
	orch := newSubAgentOrchestrator(mock, convRepo, msgRepo)
	orch.registry = roleRegistry()
	orch.workerRoleRepo = store
	orch.proClient = &countingNoCallLLM{}
	orch.subAgentReasoningEffort = "none" // 全局关思考，但角色 effort 应覆盖为 high
	res := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{
		Role: "ledger_reviewer", Description: "账单复盘", Objective: "统计本月分类支出", ParentConvID: "main-1",
	})
	if !res.Success {
		t.Fatalf("角色任务应成功: %+v", res)
	}
	if len(mock.reqs) != 1 {
		t.Fatalf("应发 1 次 worker 请求, got %d", len(mock.reqs))
	}
	req := mock.reqs[0]
	if !strings.Contains(req.SystemPrompt, "ROLE_PLAYBOOK_TEXT") || !strings.Contains(req.SystemPrompt, bookkeepingPlaybook) {
		t.Fatalf("角色 prompt 缺失 playbook: %s", req.SystemPrompt)
	}
	if !strings.Contains(req.SystemPrompt, "最多执行 7 轮工具调用") || !strings.Contains(req.SystemPrompt, "总时长约 120 秒") {
		t.Fatalf("角色预算展示不符: %s", req.SystemPrompt)
	}
	if strings.Contains(req.SystemPrompt, "expose_tools") {
		t.Fatal("角色 prompt 不应提 expose_tools")
	}
	if strings.Contains(string(mustJSON(t, req.Tools)), "create_bill") {
		t.Fatal("角色任务请求体不应含写账单函数")
	}
	if !slices.Equal(funcsOfDef(req.Tools, "bookkeeping"), []string{"query_bills", "get_monthly_stats"}) {
		t.Fatalf("角色请求 bookkeeping 函数 = %v", funcsOfDef(req.Tools, "bookkeeping"))
	}
	if containsToolName(req.Tools, "expose_tools") {
		t.Fatal("角色任务不应下发 expose_tools")
	}
	if !containsToolName(req.Tools, "unified_search") {
		t.Fatalf("retrieval 组工具应下发: %v", toolNames(req.Tools))
	}
	if req.Thinking == nil || !*req.Thinking || req.Effort != "high" {
		t.Fatalf("角色 effort 应覆盖全局: thinking=%v effort=%q", req.Thinking, req.Effort)
	}
	if len(mock.remainings) != 1 || mock.remainings[0] < 110*time.Second || mock.remainings[0] > 121*time.Second {
		t.Fatalf("角色 timeout 应生效（~120s）: %v", mock.remainings)
	}
	if pro := orch.proClient.(*countingNoCallLLM); pro.calls != 0 {
		t.Fatalf("角色固定 Flash，不应调用 pro: calls=%d", pro.calls)
	}
	extra, err := convRepo.GetExtra(ctx, res.ConvID)
	if err != nil {
		t.Fatal(err)
	}
	if extra.SubAgentType != "worker" || extra.WorkerRole != "ledger_reviewer" || !slices.Equal(extra.WorkerTools, []string{"retrieval", "bookkeeping"}) {
		t.Fatalf("Extra 基础字段 = %+v", extra)
	}
	snap := extra.WorkerRoleSnapshot
	if snap == nil || snap.Name != "ledger_reviewer" || snap.Playbook != "ROLE_PLAYBOOK_TEXT" || snap.ReasoningEffort != "high" ||
		!slices.Equal(snap.Groups, []string{"retrieval", "bookkeeping"}) || !slices.Equal(snap.Whitelist["bookkeeping"], []string{"query_bills", "get_monthly_stats"}) {
		t.Fatalf("WorkerRoleSnapshot = %+v", snap)
	}
	if extra.WorkerBudget == nil || extra.WorkerBudget.MaxIterations != 8 || extra.WorkerBudget.TimeoutSeconds != 120 {
		t.Fatalf("WorkerBudget = %+v", extra.WorkerBudget)
	}
	// 默认努力档：角色未填 effort / 预算 0 时用 low 与全局预算（fixture 6 轮 / 5s）。
	mock2 := &deadlineSyncMockLLM{syncMockLLM: syncMockLLM{responses: []llm.Message{{Content: `<worker_result><summary>ok</summary></worker_result>`}}}}
	orch2 := newSubAgentOrchestrator(mock2, convRepo, msgRepo)
	orch2.registry = roleRegistry()
	orch2.workerRoleRepo = store
	orch2.subAgentReasoningEffort = "high" // 全局 high 不应影响角色（角色空 → low）
	res2 := orch2.RunSubAgent(ctx, &tool.SubAgentRunOptions{Role: "bookkeeping_review", Description: "复盘", Objective: "统计", ParentConvID: "main-1"})
	if !res2.Success {
		t.Fatalf("内置角色任务失败: %+v", res2)
	}
	req2 := mock2.reqs[0]
	if req2.Thinking == nil || !*req2.Thinking || req2.Effort != "low" {
		t.Fatalf("角色 effort 空应固定 low（不继承全局 high）: thinking=%v effort=%q", req2.Thinking, req2.Effort)
	}
	if !strings.Contains(req2.SystemPrompt, "最多执行 5 轮工具调用") || !strings.Contains(req2.SystemPrompt, "总时长约 5 秒") {
		t.Fatalf("角色预算 0 应用全局默认: %s", req2.SystemPrompt)
	}
	extra2, _ := convRepo.GetExtra(ctx, res2.ConvID)
	if extra2.WorkerRoleSnapshot.ReasoningEffort != "low" || extra2.WorkerBudget.MaxIterations != 6 || extra2.WorkerBudget.TimeoutSeconds != 5 {
		t.Fatalf("空 effort/预算快照 = %+v / %+v", extra2.WorkerRoleSnapshot, extra2.WorkerBudget)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRunSubAgent_RoleErrors(t *testing.T) {
	convRepo, msgRepo, _, cleanup := setupSubAgentRepos(t)
	defer cleanup()
	ctx := context.Background()
	if err := convRepo.Create(ctx, &model.Conversation{ID: "main-1", UserID: "u1"}); err != nil {
		t.Fatal(err)
	}
	disabled := makeTestRole("disabled_role", "p", []string{"bookkeeping"}, nil, "low", 0, 0)
	disabled.Enabled = false
	good := makeTestRole("good_role", "p", []string{"bookkeeping"}, nil, "low", 0, 0)
	badBudget := makeTestRole("bad_budget", "p", []string{"bookkeeping"}, nil, "low", 99, 0)
	expired := makeTestRole("expired_role", "p", []string{"bookkeeping"}, map[string][]string{"bookkeeping": {"query_bills"}}, "low", 0, 0)
	clientRole := makeTestRole("files_role", "p", []string{"files"}, nil, "low", 0, 0)
	store := newFakeWorkerRoleStore(disabled, good, badBudget, expired, clientRole)
	orch := newSubAgentOrchestrator(&syncMockLLM{}, convRepo, msgRepo)
	orch.registry = roleRegistry()
	orch.workerRoleRepo = store
	// 不存在 → 列可用启用角色
	res := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{Role: "nope", Description: "d", Objective: "o", ParentConvID: "main-1"})
	if res.Success || !strings.Contains(res.Error, "不存在或已禁用") || !strings.Contains(res.Error, "good_role") || strings.Contains(res.Error, "disabled_role") {
		t.Fatalf("不存在角色错误 = %+v", res)
	}
	// 禁用
	res = orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{Role: "disabled_role", Description: "d", Objective: "o", ParentConvID: "main-1"})
	if res.Success || !strings.Contains(res.Error, "不存在或已禁用") {
		t.Fatalf("禁用角色应报错: %+v", res)
	}
	// 角色默认预算超限（运行期再校验一次）
	res = orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{Role: "bad_budget", Description: "d", Objective: "o", ParentConvID: "main-1"})
	if res.Success || !strings.Contains(res.Error, "默认预算无效") {
		t.Fatalf("角色默认预算超限应报错: %+v", res)
	}
	// 配置过期（函数不在当前 registry）
	orch2 := newSubAgentOrchestrator(&syncMockLLM{}, convRepo, msgRepo)
	orch2.registry = tool.NewRegistry() // bookkeeping 未注册
	orch2.workerRoleRepo = store
	res = orch2.RunSubAgent(ctx, &tool.SubAgentRunOptions{Role: "good_role", Description: "d", Objective: "o", ParentConvID: "main-1"})
	if res.Success || !strings.Contains(res.Error, "配置已过期") {
		t.Fatalf("组无可用工具应报配置已过期: %+v", res)
	}
	orch3 := newSubAgentOrchestrator(&syncMockLLM{}, convRepo, msgRepo)
	orch3.registry = roleRegistry()
	orch3.workerRoleRepo = store
	// 客户端离线：角色含 files 组
	res = orch3.RunSubAgent(ctx, &tool.SubAgentRunOptions{Role: "files_role", Description: "d", Objective: "o", ParentConvID: "main-1"})
	if res.Success || !strings.Contains(res.Error, "需要 macOS 客户端") {
		t.Fatalf("角色 files 离线应报错: %+v", res)
	}
	// 失败不创建子会话
	var count int64
	convRepo.DB().Model(&model.Conversation{}).Where("parent_id = ?", "main-1").Count(&count)
	if count != 0 {
		t.Fatalf("角色解析失败不应创建子会话, got %d", count)
	}
}

func TestRunSubAgent_RoleResumeSnapshotImmutableAndValidation(t *testing.T) {
	convRepo, msgRepo, _, cleanup := setupSubAgentRepos(t)
	defer cleanup()
	ctx := context.Background()
	if err := convRepo.Create(ctx, &model.Conversation{ID: "main-1", UserID: "u1"}); err != nil {
		t.Fatal(err)
	}
	role := makeTestRole("reviewer", "OLD_PLAYBOOK", []string{"bookkeeping"}, map[string][]string{"bookkeeping": {"query_bills"}}, "high", 7, 90)
	store := newFakeWorkerRoleStore(role)
	mock1 := &syncMockLLM{responses: []llm.Message{{Content: `<worker_result><summary>完成</summary></worker_result>`}}}
	orch1 := newSubAgentOrchestrator(mock1, convRepo, msgRepo)
	orch1.registry = roleRegistry()
	orch1.workerRoleRepo = store
	res1 := orch1.RunSubAgent(ctx, &tool.SubAgentRunOptions{Role: "reviewer", Description: "复盘", Objective: "第一次", ParentConvID: "main-1"})
	if !res1.Success {
		t.Fatalf("首跑失败: %+v", res1)
	}
	// 角色被修改/禁用/删除后，续跑只读快照、不查角色表。
	changed := makeTestRole("reviewer", "NEW_PLAYBOOK", []string{"content"}, nil, "none", 20, 300)
	changed.Enabled = false
	store.setRoles(changed)
	_, findsBefore := store.calls()
	mock2 := &syncMockLLM{responses: []llm.Message{{Content: `<worker_result><summary>续跑完成</summary></worker_result>`}, {Content: `<worker_result><summary>同role</summary></worker_result>`}}}
	orch2 := newSubAgentOrchestrator(mock2, convRepo, msgRepo)
	orch2.registry = roleRegistry()
	orch2.workerRoleRepo = store
	orch2.subAgentReasoningEffort = "none"
	res2 := orch2.RunSubAgent(ctx, &tool.SubAgentRunOptions{TaskID: res1.ConvID, Description: "继续", Objective: "只传 task_id 续跑", ParentConvID: "main-1"})
	if !res2.Success || res2.ConvID != res1.ConvID {
		t.Fatalf("只传 task_id 应能续跑角色快照: %+v", res2)
	}
	if _, findsAfter := store.calls(); findsAfter != findsBefore {
		t.Fatalf("续跑不应查角色表: findCalls %d -> %d", findsBefore, findsAfter)
	}
	req := mock2.reqs[len(mock2.reqs)-1]
	if !strings.Contains(req.SystemPrompt, "OLD_PLAYBOOK") || strings.Contains(req.SystemPrompt, "NEW_PLAYBOOK") {
		t.Fatalf("续跑应沿用旧 playbook: %s", req.SystemPrompt)
	}
	if !slices.Equal(funcsOfDef(req.Tools, "bookkeeping"), []string{"query_bills"}) {
		t.Fatalf("续跑工具面应沿用旧快照: %v", funcsOfDef(req.Tools, "bookkeeping"))
	}
	if req.Thinking == nil || !*req.Thinking || req.Effort != "high" {
		t.Fatalf("续跑 effort 应沿用快照 high: thinking=%v effort=%q", req.Thinking, req.Effort)
	}
	extra, _ := convRepo.GetExtra(ctx, res1.ConvID)
	if extra.WorkerBudget == nil || extra.WorkerBudget.MaxIterations != 7 || extra.WorkerBudget.TimeoutSeconds != 90 {
		t.Fatalf("续跑不应改预算快照: %+v", extra.WorkerBudget)
	}
	// 传相同 role 成功；不同 role / 任意 tools / 不同预算报错。
	if res := orch2.RunSubAgent(ctx, &tool.SubAgentRunOptions{TaskID: res1.ConvID, Role: "reviewer", Description: "继续", Objective: "同 role", ParentConvID: "main-1"}); !res.Success {
		t.Fatalf("相同 role 续跑应成功: %+v", res)
	}
	if res := orch2.RunSubAgent(ctx, &tool.SubAgentRunOptions{TaskID: res1.ConvID, Role: "other", Description: "继续", Objective: "换角色", ParentConvID: "main-1"}); res.Success || !strings.Contains(res.Error, "不能更换角色") {
		t.Fatalf("不同 role 应报错: %+v", res)
	}
	if res := orch2.RunSubAgent(ctx, &tool.SubAgentRunOptions{TaskID: res1.ConvID, Tools: []string{"retrieval"}, Description: "继续", Objective: "传 tools", ParentConvID: "main-1"}); res.Success || !strings.Contains(res.Error, "不能传 tools") {
		t.Fatalf("角色续跑传 tools 应报错: %+v", res)
	}
	if res := orch2.RunSubAgent(ctx, &tool.SubAgentRunOptions{TaskID: res1.ConvID, MaxIterations: 9, Description: "继续", Objective: "改预算", ParentConvID: "main-1"}); res.Success || !strings.Contains(res.Error, "沿用原预算") {
		t.Fatalf("角色续跑改预算应报错: %+v", res)
	}
	// 快照引用的函数在当前 registry 中已移除 → 续跑前置校验报错（不静默降级）。
	regMissing := registryWithUnifiedSearch()
	regMissing.Register(&ephemeralMockTool{
		name: "bookkeeping", fns: []string{"get_monthly_stats"}, readOnly: map[string]bool{"get_monthly_stats": true},
		catalog: &tool.CatalogEntry{ShortDesc: "b", Funcs: []string{"get_monthly_stats"}, Groups: []string{tool.WorkerGroupBookkeeping}},
	})
	orch3 := newSubAgentOrchestrator(&syncMockLLM{}, convRepo, msgRepo)
	orch3.registry = regMissing
	orch3.workerRoleRepo = store
	if res := orch3.RunSubAgent(ctx, &tool.SubAgentRunOptions{TaskID: res1.ConvID, Description: "继续", Objective: "过期函数", ParentConvID: "main-1"}); res.Success || !strings.Contains(res.Error, "配置已过期") {
		t.Fatalf("快照函数移除应报配置已过期: %+v", res)
	}
	// 旧无快照子会话传 role 报错。
	legacyMain := "main-1"
	legacyExtra, _ := json.Marshal(&model.ConversationExtra{SubAgentType: "web_explore"})
	if err := convRepo.Create(ctx, &model.Conversation{ID: "legacy-sub", UserID: "u1", ParentID: &legacyMain, Extra: string(legacyExtra)}); err != nil {
		t.Fatal(err)
	}
	if res := orch2.RunSubAgent(ctx, &tool.SubAgentRunOptions{TaskID: "legacy-sub", Role: "reviewer", Description: "继续", Objective: "旧变角色", ParentConvID: "main-1", ClientTools: testClientToolOpts()}); res.Success || !strings.Contains(res.Error, "不是角色任务") {
		t.Fatalf("旧通用子会话传 role 应报错: %+v", res)
	}
}

func TestRunSubAgent_OldSubConversationLegacyAndBudgetPersist(t *testing.T) {
	convRepo, msgRepo, _, cleanup := setupSubAgentRepos(t)
	defer cleanup()
	ctx := context.Background()
	if err := convRepo.Create(ctx, &model.Conversation{ID: "main-1", UserID: "u1"}); err != nil {
		t.Fatal(err)
	}
	mainID := "main-1"
	// 旧子会话只有 SubAgentType（无 WorkerTools/WorkerBudget）
	extraJSON, _ := json.Marshal(&model.ConversationExtra{SubAgentType: "web_explore"})
	if err := convRepo.Create(ctx, &model.Conversation{ID: "legacy-sub", UserID: "u1", ParentID: &mainID, Extra: string(extraJSON)}); err != nil {
		t.Fatal(err)
	}
	mock := &syncMockLLM{responses: []llm.Message{{Content: `<worker_result><summary>旧类型续跑</summary></worker_result>`}, {Content: `<worker_result><summary>二次续跑</summary></worker_result>`}}}
	orch := newSubAgentOrchestrator(mock, convRepo, msgRepo)
	orch.workerRoleRepo = noopWorkerRoleStore{}
	orch.registry = runtimeRegistryForBrowser()
	// 只传 task_id（不传 tools / role）也能恢复旧类型并落预算快照。
	res := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{
		TaskID: "legacy-sub", Description: "继续", Objective: "继续旧任务", ParentConvID: "main-1",
		ClientTools: testClientToolOpts(),
	})
	if !res.Success {
		t.Fatalf("旧类型 task_id-only 续跑应成功: %+v", res)
	}
	extra, err := convRepo.GetExtra(ctx, "legacy-sub")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(extra.WorkerTools, []string{"browser"}) {
		t.Fatalf("旧类型组未恢复: %+v", extra.WorkerTools)
	}
	if extra.WorkerBudget == nil || extra.WorkerBudget.MaxIterations != 6 || extra.WorkerBudget.TimeoutSeconds != 5 {
		t.Fatalf("首次续跑应落预算快照（全局默认）: %+v", extra.WorkerBudget)
	}
	// 二次续跑：相同预算/省略预算成功；不同预算报错。
	if res := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{
		TaskID: "legacy-sub", Description: "继续", Objective: "再次续跑", ParentConvID: "main-1",
		ClientTools: testClientToolOpts(),
	}); !res.Success {
		t.Fatalf("二次续跑应沿用快照预算: %+v", res)
	}
	if res := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{
		TaskID: "legacy-sub", MaxIterations: 9, Description: "继续", Objective: "改预算", ParentConvID: "main-1",
		ClientTools: testClientToolOpts(),
	}); res.Success || !strings.Contains(res.Error, "沿用原预算") {
		t.Fatalf("二次续跑改预算应报错: %+v", res)
	}
	// 旧坏数据（无 WorkerTools/无合法旧类型）task_id-only 报缺少工具组信息。
	brokenExtra, _ := json.Marshal(&model.ConversationExtra{SubAgentType: "worker"})
	if err := convRepo.Create(ctx, &model.Conversation{ID: "broken-sub", UserID: "u1", ParentID: &mainID, Extra: string(brokenExtra)}); err != nil {
		t.Fatal(err)
	}
	if res := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{TaskID: "broken-sub", Description: "继续", Objective: "坏数据", ParentConvID: "main-1"}); res.Success || !strings.Contains(res.Error, "缺少工具组信息") {
		t.Fatalf("旧坏数据应报缺少工具组信息: %+v", res)
	}
}

func runtimeRegistryForBrowser() *tool.Registry {
	reg := tool.NewRegistry()
	registerDocStub(reg)
	return reg
}

func TestRunSubAgent_GenericBudgetTaskOverrideAndResume(t *testing.T) {
	convRepo, msgRepo, _, cleanup := setupSubAgentRepos(t)
	defer cleanup()
	ctx := context.Background()
	if err := convRepo.Create(ctx, &model.Conversation{ID: "main-1", UserID: "u1"}); err != nil {
		t.Fatal(err)
	}
	mock := &deadlineSyncMockLLM{syncMockLLM: syncMockLLM{responses: []llm.Message{
		{Content: `<worker_result><summary>首跑</summary></worker_result>`},
		{Content: `<worker_result><summary>续跑</summary></worker_result>`},
	}}}
	orch := newSubAgentOrchestrator(mock, convRepo, msgRepo)
	orch.workerRoleRepo = noopWorkerRoleStore{}
	orch.registry = registryWithUnifiedSearch()
	res := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{
		Tools: []string{"retrieval"}, Description: "查", Objective: "首跑", ParentConvID: "main-1",
		MaxIterations: 12, TimeoutSeconds: 45,
	})
	if !res.Success {
		t.Fatalf("通用 worker 显式预算失败: %+v", res)
	}
	extra, _ := convRepo.GetExtra(ctx, res.ConvID)
	if extra.WorkerBudget == nil || extra.WorkerBudget.MaxIterations != 12 || extra.WorkerBudget.TimeoutSeconds != 45 {
		t.Fatalf("显式预算快照 = %+v", extra.WorkerBudget)
	}
	if len(mock.remainings) != 1 || mock.remainings[0] < 40*time.Second || mock.remainings[0] > 46*time.Second {
		t.Fatalf("ctx deadline 应约 45s: %v", mock.remainings)
	}
	if !strings.Contains(mock.reqs[0].SystemPrompt, "最多执行 11 轮工具调用") || !strings.Contains(mock.reqs[0].SystemPrompt, "总时长约 45 秒") {
		t.Fatalf("prompt 预算展示不符: %s", mock.reqs[0].SystemPrompt)
	}
	// 续跑沿用快照（不同值报错）
	if res := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{
		TaskID: res.ConvID, Tools: []string{"retrieval"}, Description: "继续", Objective: "续跑", ParentConvID: "main-1",
		MaxIterations: 12, TimeoutSeconds: 45,
	}); !res.Success {
		t.Fatalf("同预算续跑应成功: %+v", res)
	}
	if res := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{
		TaskID: res.ConvID, Tools: []string{"retrieval"}, Description: "继续", Objective: "续跑", ParentConvID: "main-1",
		TimeoutSeconds: 60,
	}); res.Success || !strings.Contains(res.Error, "沿用原预算") {
		t.Fatalf("不同 timeout 应报错: %+v", res)
	}
}

// ---- Orchestrator 角色清单接入 ----

type recordingStreamLLM struct {
	mu   sync.Mutex
	reqs []*llm.ChatRequest
}

func (m *recordingStreamLLM) Chat(ctx context.Context, req *llm.ChatRequest) (<-chan *llm.StreamEvent, error) {
	m.mu.Lock()
	m.reqs = append(m.reqs, req)
	m.mu.Unlock()
	ch := make(chan *llm.StreamEvent, 4)
	ch <- &llm.StreamEvent{Type: "done", Content: `{"reply":"ok"}`}
	close(ch)
	return ch, nil
}
func (m *recordingStreamLLM) ChatSync(ctx context.Context, req *llm.ChatRequest) (llm.Message, error) {
	return llm.Message{}, nil
}
func (m *recordingStreamLLM) ChatWithRawJSON(ctx context.Context, body json.RawMessage) (llm.Message, error) {
	return llm.Message{}, nil
}
func (m *recordingStreamLLM) BuildSystemPrompt(base string, tools []llm.ToolDefinition) string {
	return base
}
func (m *recordingStreamLLM) ModelName() string { return "mock" }

func TestOrchestrator_NewRequiresWorkerRoleRepo(t *testing.T) {
	defer func() {
		if r := recover(); r == nil || !strings.Contains(strings.TrimSpace(panicTextAny(r)), "WorkerRoleRepo") {
			t.Fatalf("缺 WorkerRoleRepo 应 panic, got %v", r)
		}
	}()
	New(&OrchestratorConfig{})
}

func TestOrchestrator_WorkerRolesQueryPassAndDegrade(t *testing.T) {
	// 1) 每次 Run 恰好查询一次，角色按 name 排序进入 BuildOptions。
	store := newFakeWorkerRoleStore(
		makeTestRole("zeta", "d", []string{"content"}, nil, "low", 0, 0),
		makeTestRole("alpha", "d", []string{"bookkeeping"}, nil, "low", 0, 0),
	)
	roleDisabled := makeTestRole("hidden", "d", []string{"content"}, nil, "low", 0, 0)
	roleDisabled.Enabled = false
	store.roles["u1"] = append(store.roles["u1"], roleDisabled)
	capPB := &captureBuildOptionsPB{}
	o := newTestOrchestrator(&mockMsgRepo{}, &mockConvRepo{})
	o.workerRoleRepo = store
	o.systemPromptBuilder = capPB
	o.flashClient = &mockLLMClient{responses: []mockLLMResponse{{events: append(makeTextDeltas("ok"), makeDone())}}}
	events, err := o.Run(context.Background(), &RunRequest{ConversationID: "c1", UserID: "u1", UserMessageContent: "hi", SkipRetrieval: true})
	if err != nil {
		t.Fatal(err)
	}
	for range events {
	}
	if listCalls, _ := store.calls(); listCalls != 1 {
		t.Fatalf("每次 Run 应只查角色一次: %d", listCalls)
	}
	if len(capPB.opts.WorkerRoles) != 2 || capPB.opts.WorkerRoles[0].Name != "alpha" || capPB.opts.WorkerRoles[1].Name != "zeta" {
		t.Fatalf("BuildOptions.WorkerRoles = %+v", capPB.opts.WorkerRoles)
	}
	// 2) 查询失败：只记录一次错误日志并降级（不阻断聊天、无角色节）。
	errStore := newFakeWorkerRoleStore()
	errStore.listErr = context.DeadlineExceeded
	o2 := newTestOrchestrator(&mockMsgRepo{}, &mockConvRepo{})
	o2.workerRoleRepo = errStore
	capPB2 := &captureBuildOptionsPB{}
	o2.systemPromptBuilder = capPB2
	o2.flashClient = &mockLLMClient{responses: []mockLLMResponse{{events: append(makeTextDeltas("ok"), makeDone())}}}
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	events2, err := o2.Run(context.Background(), &RunRequest{ConversationID: "c2", UserID: "u1", UserMessageContent: "hi", SkipRetrieval: true})
	log.SetOutput(old)
	if err != nil {
		t.Fatalf("角色查询失败不应阻断聊天: %v", err)
	}
	for range events2 {
	}
	if len(capPB2.opts.WorkerRoles) != 0 {
		t.Fatalf("失败降级应无角色: %+v", capPB2.opts.WorkerRoles)
	}
	if n := strings.Count(buf.String(), "list worker roles failed"); n != 1 {
		t.Fatalf("查询失败应只记一次日志, got %d: %s", n, buf.String())
	}
	// 3) 空列表不记错误日志。
	emptyStore := newFakeWorkerRoleStore()
	o3 := newTestOrchestrator(&mockMsgRepo{}, &mockConvRepo{})
	o3.workerRoleRepo = emptyStore
	capPB3 := &captureBuildOptionsPB{}
	o3.systemPromptBuilder = capPB3
	o3.flashClient = &mockLLMClient{responses: []mockLLMResponse{{events: append(makeTextDeltas("ok"), makeDone())}}}
	buf.Reset()
	log.SetOutput(&buf)
	events3, _ := o3.Run(context.Background(), &RunRequest{ConversationID: "c3", UserID: "u1", UserMessageContent: "hi", SkipRetrieval: true})
	log.SetOutput(old)
	for range events3 {
	}
	if len(capPB3.opts.WorkerRoles) != 0 || strings.Contains(buf.String(), "list worker roles failed") {
		t.Fatalf("空列表降级不符: roles=%v logs=%s", capPB3.opts.WorkerRoles, buf.String())
	}
}

func TestOrchestrator_CrossUserRolesAndStableToolsBytes(t *testing.T) {
	alpha := makeTestRole("alpha", "p", []string{"content"}, nil, "low", 0, 0)
	alpha.Description = "desc-v1"
	u2Role := makeTestRole("beta", "p", []string{"bookkeeping"}, nil, "high", 0, 0)
	u2Role.Description = "desc"
	u2Role.UserID = "u2"
	store := newFakeWorkerRoleStore(alpha, u2Role)
	store.roles["u2"] = []model.WorkerRole{u2Role}

	reg := tool.NewRegistry()
	reg.Register(&ephemeralMockTool{
		name: "task", fns: []string{"run"},
		catalog: &tool.CatalogEntry{ShortDesc: "子任务", Funcs: []string{"run"}},
	})
	pb := promptbuilder.NewPromptBuilder("BASE", reg, nil, false)
	rec := &recordingStreamLLM{}
	o := newTestOrchestrator(&mockMsgRepo{}, &mockConvRepo{})
	o.workerRoleRepo = store
	o.registry = reg
	o.systemPromptBuilder = pb
	o.flashClient = rec
	run := func(userID string) {
		events, err := o.Run(context.Background(), &RunRequest{ConversationID: "c-" + userID, UserID: userID, UserMessageContent: "hi", SkipRetrieval: true})
		if err != nil {
			t.Fatal(err)
		}
		for range events {
		}
	}
	run("u1")
	run("u2")
	if len(rec.reqs) != 2 {
		t.Fatalf("应发 2 次请求, got %d", len(rec.reqs))
	}
	if !strings.Contains(rec.reqs[0].SystemPrompt, "- alpha：desc-v1（允许组：content；effort：low）") || strings.Contains(rec.reqs[0].SystemPrompt, "beta") {
		t.Fatalf("u1 prompt 角色清单不符: %s", rec.reqs[0].SystemPrompt)
	}
	if !strings.Contains(rec.reqs[1].SystemPrompt, "- beta：desc（允许组：bookkeeping；effort：high）") || strings.Contains(rec.reqs[1].SystemPrompt, "alpha") {
		t.Fatalf("u2 prompt 角色清单不符: %s", rec.reqs[1].SystemPrompt)
	}
	// 角色编辑后：system prompt 变化，但请求体 tools 定义字节不变（task 无 enum）。
	store.roles["u1"][0].Description = "desc-v2"
	run("u1")
	if len(rec.reqs) != 3 {
		t.Fatalf("应发 3 次请求, got %d", len(rec.reqs))
	}
	if !strings.Contains(rec.reqs[2].SystemPrompt, "desc-v2") {
		t.Fatalf("角色编辑后 prompt 应更新: %s", rec.reqs[2].SystemPrompt)
	}
	if !bytes.Equal(mustJSON(t, rec.reqs[0].Tools), mustJSON(t, rec.reqs[2].Tools)) {
		t.Fatalf("角色编辑不应改变请求体 tools 定义字节")
	}
}

func panicTextAny(r any) string {
	switch v := r.(type) {
	case error:
		return v.Error()
	case string:
		return v
	default:
		return ""
	}
}

func TestBuildWorkerToolset_ExplicitDenyContentAndHelpers(t *testing.T) {
	reg := roleRegistry()
	// 非白名单组（base nil）的显式拒绝 []：合法不下发。
	ts, err := buildWorkerToolset([]string{"content"}, map[string][]string{"document": {}}, nil, reg, false)
	if err != nil {
		t.Fatalf("document:[] 显式拒绝应合法: %v", err)
	}
	if containsToolName(ts.defs, "document") {
		t.Fatal("document:[] 不应下发")
	}
	if _, ok := ts.allowed["document"]; ok {
		t.Fatal("document:[] 不应在 allowed")
	}
	// 非白名单组指名不存在函数
	if _, err := buildWorkerToolset([]string{"content"}, map[string][]string{"document": {"nope"}}, nil, reg, false); err == nil || !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("不存在函数应报错: %v", err)
	}
	// 直接单测 helper 分支
	if toolHasFunction(reg, "missing_tool", "x") {
		t.Fatal("missing_tool 应返回 false")
	}
	if _, err := resolveServerFuncs(reg, "missing_tool", []string{"x"}); err == nil || !strings.Contains(err.Error(), "未注册") {
		t.Fatalf("resolveServerFuncs 未注册应报错: %v", err)
	}
	if _, err := resolveServerFuncs(reg, "document", []string{"nope"}); err == nil || !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("resolveServerFuncs 函数不存在应报错: %v", err)
	}
	// 角色白名单与组级客户端白名单交集分支（当前生产组 base 均为 nil；临时注入测试元数据覆盖）
	orig := tool.WorkerGroupMetas
	metas := make(map[string]tool.WorkerGroupMeta, len(orig)+1)
	for k, v := range orig {
		metas[k] = v
	}
	metas["tclient"] = tool.WorkerGroupMeta{
		ID: "tclient", Label: "tclient", RequiresClient: true,
		ClientWhitelist: map[string][]string{"fs": {"glob", "read"}},
		ClientTools:     []tool.WorkerClientToolMeta{{ServerName: "fs", Name: "fs", ShortDesc: "fs"}},
	}
	tool.WorkerGroupMetas = metas
	defer func() { tool.WorkerGroupMetas = orig }()
	client := []ClientTool{{ServerName: "fs", Name: "glob"}, {ServerName: "fs", Name: "read"}, {ServerName: "fs", Name: "write"}}
	tsC, err := buildWorkerToolset([]string{"tclient"}, map[string][]string{"fs": {"glob", "read"}}, client, reg, false)
	if err != nil || !slices.Equal(tsC.allowed["fs"], []string{"glob", "read"}) {
		t.Fatalf("组级客户端白名单交集失败: %v allowed=%v", err, tsC.allowed["fs"])
	}
	if _, err := buildWorkerToolset([]string{"tclient"}, map[string][]string{"fs": {"write"}}, client, reg, false); err == nil || !strings.Contains(err.Error(), "交集为空") {
		t.Fatalf("组级客户端白名单交集为空应报错: %v", err)
	}
}

func TestWorkerGroupPlaybookMissingBranches(t *testing.T) {
	// Enable 取不到 playbook → 错误分支
	orig := workerGroupSpecs[workerGroupBookkeeping]
	workerGroupSpecs[workerGroupBookkeeping] = workerGroupSpec{playbook: " "}
	defer func() { workerGroupSpecs[workerGroupBookkeeping] = orig }()
	reg := roleRegistry()
	e := newWorkerEnabler([]string{"content"}, nil, reg)
	if _, err := e.Enable([]string{"bookkeeping"}); err == nil || !strings.Contains(err.Error(), "缺少 playbook") {
		t.Fatalf("缺 playbook 的 enable 应报错: %v", err)
	}
	// buildWorkerSystemPrompt / buildWorkerRoleSystemPrompt 缺 playbook → panic
	for _, fn := range []func(){
		func() { _ = buildWorkerSystemPrompt([]string{"bookkeeping"}, 10, 100) },
		func() { _ = buildWorkerRoleSystemPrompt("p", []string{"bookkeeping"}, 10, 100) },
	} {
		func() {
			defer func() {
				if r := recover(); r == nil || !strings.Contains(panicTextAny(r), "missing playbook") {
					t.Fatalf("缺 playbook 应 panic, got %v", r)
				}
			}()
			fn()
		}()
	}
}

func TestRunSubAgent_RoleBudgetAndParseErrorBranches(t *testing.T) {
	convRepo, msgRepo, _, cleanup := setupSubAgentRepos(t)
	defer cleanup()
	ctx := context.Background()
	if err := convRepo.Create(ctx, &model.Conversation{ID: "main-1", UserID: "u1"}); err != nil {
		t.Fatal(err)
	}
	badGroups := makeTestRole("bad_groups", "p", []string{"bookkeeping"}, nil, "low", 0, 0)
	badGroups.GroupsJSON = "{bad"
	badWL := makeTestRole("bad_wl", "p", []string{"bookkeeping"}, nil, "low", 0, 0)
	badWL.WhitelistJSON = "[]"
	badTimeout := makeTestRole("bad_timeout", "p", []string{"bookkeeping"}, nil, "low", 0, 10)
	emptyEffort := makeTestRole("empty_effort", "p", []string{"bookkeeping"}, nil, "", 0, 0)
	browserRole := makeTestRole("browser_role", "p", []string{"browser"}, nil, "low", 0, 0)
	store := newFakeWorkerRoleStore(badGroups, badWL, badTimeout, emptyEffort, browserRole)
	orch := newSubAgentOrchestrator(&syncMockLLM{responses: []llm.Message{{Content: `<worker_result><summary>ok</summary></worker_result>`}}}, convRepo, msgRepo)
	orch.registry = roleRegistry()
	orch.workerRoleRepo = store
	for _, tc := range []struct {
		role string
		want string
	}{
		{"bad_groups", "解析失败"},
		{"bad_wl", "解析失败"},
		{"bad_timeout", "默认预算无效"},
	} {
		res := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{Role: tc.role, Description: "d", Objective: "o", ParentConvID: "main-1"})
		if res.Success || !strings.Contains(res.Error, tc.want) {
			t.Fatalf("%s 应报错含 %q: %+v", tc.role, tc.want, res)
		}
	}
	// 角色 effort 空 → 快照 low
	if res := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{Role: "empty_effort", Description: "d", Objective: "o", ParentConvID: "main-1"}); !res.Success {
		t.Fatalf("空 effort 角色应可运行: %+v", res)
	} else {
		extra, _ := convRepo.GetExtra(ctx, res.ConvID)
		if extra.WorkerRoleSnapshot.ReasoningEffort != "low" {
			t.Fatalf("空 effort 快照应规范化为 low: %+v", extra.WorkerRoleSnapshot)
		}
	}
	// 角色需要客户端但 bridge 为 nil
	orchNoBridge := newSubAgentOrchestrator(&syncMockLLM{}, convRepo, msgRepo)
	orchNoBridge.registry = roleRegistry()
	orchNoBridge.workerRoleRepo = store
	orchNoBridge.clientBridge = nil
	if res := orchNoBridge.RunSubAgent(ctx, &tool.SubAgentRunOptions{Role: "browser_role", Description: "d", Objective: "o", ParentConvID: "main-1", ClientTools: testClientToolOpts()}); res.Success || !strings.Contains(res.Error, "客户端工具桥未就绪") {
		t.Fatalf("bridge nil 应报错: %+v", res)
	}
	// fake repo 错误路径
	errStore := newFakeWorkerRoleStore()
	errStore.findErr = context.DeadlineExceeded
	orchErr := newSubAgentOrchestrator(&syncMockLLM{}, convRepo, msgRepo)
	orchErr.registry = roleRegistry()
	orchErr.workerRoleRepo = errStore
	if res := orchErr.RunSubAgent(ctx, &tool.SubAgentRunOptions{Role: "x", Description: "d", Objective: "o", ParentConvID: "main-1"}); res.Success || !strings.Contains(res.Error, "deadline") {
		t.Fatalf("FindByName 错误应返回: %+v", res)
	}
	errStore2 := newFakeWorkerRoleStore()
	errStore2.listErr = context.DeadlineExceeded
	orchErr.workerRoleRepo = errStore2
	if res := orchErr.RunSubAgent(ctx, &tool.SubAgentRunOptions{Role: "x", Description: "d", Objective: "o", ParentConvID: "main-1"}); res.Success || !strings.Contains(res.Error, "不存在或已禁用") {
		t.Fatalf("ListEnabledByUser 错误降级提示: %+v", res)
	}
	// 通用新建预算非法 / 无 tools 错误
	orch3 := newSubAgentOrchestrator(&syncMockLLM{}, convRepo, msgRepo)
	orch3.workerRoleRepo = noopWorkerRoleStore{}
	orch3.registry = roleRegistry()
	if res := orch3.RunSubAgent(ctx, &tool.SubAgentRunOptions{Description: "d", Objective: "o", ParentConvID: "main-1"}); res.Success || !strings.Contains(res.Error, "tools 不能为空") {
		t.Fatalf("无 tools 应报错: %+v", res)
	}
	if res := orch3.RunSubAgent(ctx, &tool.SubAgentRunOptions{Tools: []string{"content"}, MaxIterations: 1, Description: "d", Objective: "o", ParentConvID: "main-1"}); res.Success || !strings.Contains(res.Error, "max_iterations") {
		t.Fatalf("非法 max_iterations 应报错: %+v", res)
	}
	if res := orch3.RunSubAgent(ctx, &tool.SubAgentRunOptions{Tools: []string{"content"}, TimeoutSeconds: 10, Description: "d", Objective: "o", ParentConvID: "main-1"}); res.Success || !strings.Contains(res.Error, "timeout_seconds") {
		t.Fatalf("非法 timeout_seconds 应报错: %+v", res)
	}
	if res := orch3.RunSubAgent(ctx, &tool.SubAgentRunOptions{Tools: []string{"bogus"}, Description: "d", Objective: "o", ParentConvID: "main-1"}); res.Success || !strings.Contains(res.Error, "未知工具组") {
		t.Fatalf("非法 tools 应报错: %+v", res)
	}
}

func TestRunSubAgent_ResumeValidationBranches(t *testing.T) {
	convRepo, msgRepo, _, cleanup := setupSubAgentRepos(t)
	defer cleanup()
	ctx := context.Background()
	if err := convRepo.Create(ctx, &model.Conversation{ID: "main-1", UserID: "u1"}); err != nil {
		t.Fatal(err)
	}
	mainID := "main-1"
	createSub := func(id string, extra *model.ConversationExtra) {
		b, _ := json.Marshal(extra)
		if err := convRepo.Create(ctx, &model.Conversation{ID: id, UserID: "u1", ParentID: &mainID, Extra: string(b)}); err != nil {
			t.Fatal(err)
		}
	}
	createSub("g-sub", &model.ConversationExtra{SubAgentType: "worker", WorkerTools: []string{"retrieval"}})
	createSub("legacy-sub", &model.ConversationExtra{SubAgentType: "web_explore"})
	createSub("bad-tools-sub", &model.ConversationExtra{SubAgentType: "worker", WorkerTools: []string{"web"}})
	createSub("bad-budget-sub", &model.ConversationExtra{SubAgentType: "worker", WorkerTools: []string{"retrieval"}, WorkerBudget: &model.WorkerBudget{MaxIterations: 6, TimeoutSeconds: 5}})
	roleSnapNoEffort := &model.ConversationExtra{
		SubAgentType: "worker", WorkerRole: "r",
		WorkerRoleSnapshot: &model.WorkerRoleSnapshot{Name: "r", Playbook: "p", Groups: []string{"bookkeeping"}, Whitelist: map[string][]string{}},
		WorkerBudget:       &model.WorkerBudget{MaxIterations: 6, TimeoutSeconds: 5},
	}
	createSub("role-snap-noeffort", roleSnapNoEffort)
	roleSnapZeroBudget := &model.ConversationExtra{
		SubAgentType: "worker", WorkerRole: "r",
		WorkerRoleSnapshot: &model.WorkerRoleSnapshot{Name: "r", Playbook: "p", Groups: []string{"bookkeeping"}, ReasoningEffort: "low"},
		WorkerBudget:       &model.WorkerBudget{MaxIterations: 0, TimeoutSeconds: 0},
	}
	createSub("role-snap-zero-budget", roleSnapZeroBudget)
	mock := &syncMockLLM{responses: []llm.Message{
		{Content: `<worker_result><summary>1</summary></worker_result>`},
		{Content: `<worker_result><summary>2</summary></worker_result>`},
	}}
	orch := newSubAgentOrchestrator(mock, convRepo, msgRepo)
	orch.workerRoleRepo = noopWorkerRoleStore{}
	orch.registry = roleRegistry()
	// 通用续跑非法 tools / 非法旧类型 / 坏 WorkerTools
	if res := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{TaskID: "g-sub", Tools: []string{"bogus"}, Description: "d", Objective: "o", ParentConvID: "main-1"}); res.Success || !strings.Contains(res.Error, "未知工具组") {
		t.Fatalf("续跑非法 tools 应报错: %+v", res)
	}
	if res := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{TaskID: "legacy-sub", SubAgentType: "bogus", Description: "d", Objective: "o", ParentConvID: "main-1"}); res.Success || !strings.Contains(res.Error, "未知子任务类型") {
		t.Fatalf("续跑非法旧类型应报错: %+v", res)
	}
	if res := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{TaskID: "bad-tools-sub", Description: "d", Objective: "o", ParentConvID: "main-1"}); res.Success || !strings.Contains(res.Error, "缺少工具组信息") {
		t.Fatalf("续跑坏 WorkerTools 应报错: %+v", res)
	}
	if res := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{TaskID: "bad-budget-sub", TimeoutSeconds: 99, Description: "d", Objective: "o", ParentConvID: "main-1"}); res.Success || !strings.Contains(res.Error, "沿用原预算") {
		t.Fatalf("续跑改 timeout 应报错: %+v", res)
	}
	// 角色快照 effort 空 → 续跑默认 low；预算 0 → 补默认
	if res := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{TaskID: "role-snap-noeffort", Description: "d", Objective: "o", ParentConvID: "main-1"}); !res.Success {
		t.Fatalf("角色快照空 effort 续跑应成功: %+v", res)
	}
	if len(mock.reqs) == 0 || mock.reqs[len(mock.reqs)-1].Effort != "low" {
		t.Fatalf("空 effort 续跑应默认 low: %+v", mock.reqs[len(mock.reqs)-1])
	}
	if res := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{TaskID: "role-snap-zero-budget", Description: "d", Objective: "o", ParentConvID: "main-1"}); !res.Success {
		t.Fatalf("角色快照 0 预算续跑应成功: %+v", res)
	}
	// 旧通用会话无预算且本次预算非法（走 resolveNewWorkerBudget 错误分支）
	if res := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{TaskID: "g-sub", MaxIterations: 1, Description: "d", Objective: "o", ParentConvID: "main-1"}); res.Success || !strings.Contains(res.Error, "max_iterations") {
		t.Fatalf("旧会话非法预算应报错: %+v", res)
	}
}

func TestOrchestrator_WorkerRoleInvalidSkippedAndNilPanic(t *testing.T) {
	bad := makeTestRole("bad", "p", []string{"content"}, nil, "low", 0, 0)
	bad.GroupsJSON = "{bad"
	good := makeTestRole("good", "p", []string{"content"}, nil, "", 0, 0)
	store := newFakeWorkerRoleStore(bad, good)
	capPB := &captureBuildOptionsPB{}
	o := newTestOrchestrator(&mockMsgRepo{}, &mockConvRepo{})
	o.workerRoleRepo = store
	o.systemPromptBuilder = capPB
	o.flashClient = &mockLLMClient{responses: []mockLLMResponse{{events: append(makeTextDeltas("ok"), makeDone())}}}
	events, err := o.Run(context.Background(), &RunRequest{ConversationID: "c1", UserID: "u1", UserMessageContent: "hi", SkipRetrieval: true})
	if err != nil {
		t.Fatal(err)
	}
	for range events {
	}
	if len(capPB.opts.WorkerRoles) != 1 || capPB.opts.WorkerRoles[0].Name != "good" || capPB.opts.WorkerRoles[0].ReasoningEffort != "low" {
		t.Fatalf("坏角色应跳过、空 effort 应补 low: %+v", capPB.opts.WorkerRoles)
	}
	defer func() {
		if r := recover(); r == nil || !strings.Contains(panicTextAny(r), "workerRoleRepo is nil") {
			t.Fatalf("nil workerRoleRepo 应 panic: %v", r)
		}
	}()
	(&Orchestrator{}).loadWorkerRoleSummaries(context.Background(), "u1")
}
