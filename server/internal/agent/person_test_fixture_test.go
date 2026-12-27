package agent

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/config"
	"xhan-helper/internal/idgen"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/tool"
)

// personTestEmbedder 可控向量（默认 [1,0]），用于 topic 归并测试。
type personTestEmbedder struct {
	vec     []float64
	err     error
	onEmbed func(text string) ([]float64, error)
}

func (e *personTestEmbedder) Embed(_ context.Context, text string) ([]float64, error) {
	if e.onEmbed != nil {
		return e.onEmbed(text)
	}
	if e.err != nil {
		return nil, e.err
	}
	if e.vec == nil {
		return []float64{1, 0}, nil
	}
	return e.vec, nil
}
func (e *personTestEmbedder) ModelName() string { return "person-test" }

// personTestFakeLLM 脚本化 LLM：按调用序号返回预设响应，可注入错误与回调。
type personTestFakeLLM struct {
	script  []llm.Message
	errs    map[int]error
	onCall  func(idx int, req *llm.ChatRequest) (llm.Message, error, bool)
	calls   int
	reqs    []*llm.ChatRequest
	ctxs    []context.Context
	lastReq *llm.ChatRequest
}

func (f *personTestFakeLLM) ChatSync(ctx context.Context, req *llm.ChatRequest) (llm.Message, error) {
	idx := f.calls
	f.calls++
	f.reqs = append(f.reqs, req)
	f.ctxs = append(f.ctxs, ctx)
	f.lastReq = req
	if f.onCall != nil {
		if msg, err, ok := f.onCall(idx, req); ok {
			return msg, err
		}
	}
	if err := f.errs[idx]; err != nil {
		return llm.Message{}, err
	}
	if idx >= len(f.script) {
		return llm.Message{}, errors.New("personTestFakeLLM: no scripted response")
	}
	return f.script[idx], nil
}

func (f *personTestFakeLLM) Chat(context.Context, *llm.ChatRequest) (<-chan *llm.StreamEvent, error) {
	return nil, errors.New("not implemented")
}
func (f *personTestFakeLLM) ChatWithRawJSON(context.Context, json.RawMessage) (llm.Message, error) {
	return llm.Message{}, errors.New("not implemented")
}
func (f *personTestFakeLLM) BuildSystemPrompt(base string, _ []llm.ToolDefinition) string {
	return base
}
func (f *personTestFakeLLM) ModelName() string { return "person-test" }

func personTestToolCall(id, name, args string) llm.ToolCall {
	return llm.ToolCall{ID: id, Function: llm.ToolCallFunction{Name: name, Arguments: args}}
}

// personTestEnv 自建 SQLite 单测环境（每测试独立临时库，嵌套事务/异步可用）。
type personTestEnv struct {
	t        *testing.T
	db       *gorm.DB
	people   *service.PersonRepo
	facts    *service.PersonFactRepo
	topics   *service.PersonTopicRepo
	msgs     *service.MessageRepo
	convs    *service.ConversationRepo
	memories *service.UserMemoryRepo
	events   *service.EventRepo
	profile  *service.UserProfileFactRepo
	runs     *service.PersonBuildRunRepo
	raw      *service.RawContentRepo
	embedder *personTestEmbedder
	now      time.Time
}

func newPersonTestEnv(t *testing.T) *personTestEnv {
	t.Helper()
	if err := idgen.Init(1); err != nil {
		t.Fatalf("idgen init: %v", err)
	}
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "person-test.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&model.Person{}, &model.PersonFact{}, &model.PersonTopic{}, &model.PersonBuildRun{},
		&model.Message{}, &model.Conversation{}, &model.UserMemory{}, &model.Event{}, &model.UserProfileFact{}, &model.RawContent{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	rt := service.NewConversationRuntime()
	now := time.Date(2026, 12, 27, 8, 0, 0, 0, time.UTC)
	return &personTestEnv{
		t: t, db: db,
		people:   service.NewPersonRepo(db),
		facts:    service.NewPersonFactRepo(db),
		topics:   service.NewPersonTopicRepo(db),
		msgs:     service.NewMessageRepo(db, rt),
		convs:    service.NewConversationRepo(db, rt),
		memories: service.NewUserMemoryRepo(db),
		events:   service.NewEventRepo(db),
		profile:  service.NewUserProfileFactRepo(db),
		runs:     service.NewPersonBuildRunRepo(db),
		raw:      service.NewRawContentRepo(db),
		embedder: &personTestEmbedder{},
		now:      now,
	}
}

func (e *personTestEnv) seedPerson(p model.Person) model.Person {
	e.t.Helper()
	if p.ID == "" {
		p.ID = idgen.Next()
	}
	if p.UserID == "" {
		p.UserID = "u1"
	}
	if p.Aliases == "" {
		p.Aliases = "[]"
	}
	if p.Status == "" {
		p.Status = model.PersonStatusActive
	}
	if p.CreatedAt.IsZero() {
		p.CreatedAt = e.now
	}
	if p.UpdatedAt.IsZero() {
		p.UpdatedAt = e.now
	}
	if err := e.db.Create(&p).Error; err != nil {
		e.t.Fatalf("seed person: %v", err)
	}
	return p
}

func (e *personTestEnv) seedFact(f model.PersonFact) model.PersonFact {
	e.t.Helper()
	if f.ID == "" {
		f.ID = idgen.Next()
	}
	if f.UserID == "" {
		f.UserID = "u1"
	}
	if f.UserID == "u1" && f.PersonID == "" {
		e.t.Fatal("seed fact: person id required")
	}
	if f.QuoteHash == "" {
		f.QuoteHash = service.PersonQuoteHash(f.Quote)
	}
	if f.Topic == "" {
		f.Topic = "其它"
	}
	if f.SaidAt.IsZero() {
		f.SaidAt = e.now
	}
	if f.SourceType == "" {
		f.SourceType = model.PersonSourceMessage
	}
	if f.Status == "" {
		f.Status = model.PersonFactStatusActive
	}
	if f.CreatedAt.IsZero() {
		f.CreatedAt = f.SaidAt
	}
	if f.UpdatedAt.IsZero() {
		f.UpdatedAt = f.SaidAt
	}
	if err := e.db.Create(&f).Error; err != nil {
		e.t.Fatalf("seed fact: %v", err)
	}
	return f
}

func (e *personTestEnv) seedConversation(id string, ephemeral bool) {
	e.t.Helper()
	extra := "{}"
	if ephemeral {
		extra = `{"ephemeral":true}`
	}
	c := &model.Conversation{ID: id, UserID: "u1", Title: "测试", Extra: extra}
	if err := e.convs.Create(context.Background(), c); err != nil {
		e.t.Fatalf("seed conversation: %v", err)
	}
}

func (e *personTestEnv) seedMessage(m model.Message) model.Message {
	e.t.Helper()
	if m.ID == "" {
		m.ID = idgen.Next()
	}
	if m.UserID == "" {
		m.UserID = "u1"
	}
	if m.Role == "" {
		m.Role = "user"
	}
	if m.Status == 0 {
		m.Status = model.MsgStatusNormal
	}
	if m.CreatedAt.IsZero() {
		m.CreatedAt = e.now
	}
	if err := e.msgs.Create(context.Background(), &m); err != nil {
		e.t.Fatalf("seed message: %v", err)
	}
	return m
}

func (e *personTestEnv) seedMemory(m model.UserMemory) model.UserMemory {
	e.t.Helper()
	if m.ID == "" {
		m.ID = idgen.Next()
	}
	if m.UserID == "" {
		m.UserID = "u1"
	}
	if m.MemoryKey == "" {
		m.MemoryKey = "k"
	}
	if m.ContentHash == "" {
		m.ContentHash = m.ID
	}
	if m.Source == "" {
		m.Source = "conversation"
	}
	if m.CreatedAt.IsZero() {
		m.CreatedAt = e.now
	}
	if err := e.memories.Create(context.Background(), &m); err != nil {
		e.t.Fatalf("seed memory: %v", err)
	}
	return m
}

func (e *personTestEnv) seedEvent(ev model.Event) model.Event {
	e.t.Helper()
	if ev.ID == "" {
		ev.ID = idgen.Next()
	}
	if ev.UserID == "" {
		ev.UserID = "u1"
	}
	if ev.CreatedAt.IsZero() {
		ev.CreatedAt = e.now
	}
	if err := e.events.Create(context.Background(), &ev); err != nil {
		e.t.Fatalf("seed event: %v", err)
	}
	return ev
}

func (e *personTestEnv) seedProfileFact(f model.UserProfileFact) model.UserProfileFact {
	e.t.Helper()
	if f.ID == "" {
		f.ID = idgen.Next()
	}
	if f.UserID == "" {
		f.UserID = "u1"
	}
	if f.Status == "" {
		f.Status = model.FactStatusActive
	}
	if f.BatchID == "" {
		f.BatchID = "batch-seed"
	}
	if f.Source == "" {
		f.Source = model.FactSourceInferred
	}
	if f.EvidenceCount == 0 {
		f.EvidenceCount = 1
	}
	if f.CreatedAt.IsZero() {
		f.CreatedAt = e.now
	}
	if err := e.db.Create(&f).Error; err != nil {
		e.t.Fatalf("seed profile fact: %v", err)
	}
	return f
}

func (e *personTestEnv) loopDeps(flash, bg llm.LLMClient) *PersonLoopDeps {
	if flash == nil {
		flash = &personTestFakeLLM{}
	}
	return &PersonLoopDeps{
		FlashLLM: flash, LLMBG: bg, People: e.people, Facts: e.facts, Topics: e.topics,
		MsgRepo: e.msgs, Embedder: e.embedder, RawContent: e.raw,
	}
}

func (e *personTestEnv) newPersonLoop(cfg config.PersonConfig, flash, bg llm.LLMClient) *PersonLoop {
	return NewPersonLoop(e.loopDeps(flash, bg), cfg)
}

func (e *personTestEnv) newPersonLoopState(cfg config.PersonConfig, userID, convID, userMsgID string, cand tool.PersonCandidate, facts []string, saidAt time.Time) *personLoopState {
	return newPersonLoopState(e.loopDeps(nil, nil), cfg.Effective(), userID, convID, userMsgID, cand, facts, saidAt)
}

func (e *personTestEnv) newBuilder(cfg config.PersonConfig, fake llm.LLMClient) *PersonBuilder {
	if fake == nil {
		fake = &personTestFakeLLM{}
	}
	return NewPersonBuilder(&PersonBuilderDeps{
		FlashLLM: fake, People: e.people, Facts: e.facts, Topics: e.topics, Profile: e.profile,
		Memories: e.memories, Events: e.events, Messages: e.msgs, Conversations: e.convs,
		Runs: e.runs, Embedder: e.embedder,
	}, cfg)
}

func (e *personTestEnv) newBuildState(seed service.BuildSeed, tier string, cap int, res *BuildEnrichResult) *buildLoopState {
	if res == nil {
		res = &BuildEnrichResult{Seed: seed, Tier: tier}
	}
	return &buildLoopState{
		deps: &PersonBuilderDeps{
			FlashLLM: &personTestFakeLLM{}, People: e.people, Facts: e.facts, Topics: e.topics,
			Profile: e.profile, Memories: e.memories, Events: e.events, Messages: e.msgs,
			Conversations: e.convs, Runs: e.runs, Embedder: e.embedder,
		},
		userID: "u1", seed: seed, tier: tier, acceptCap: cap, res: res,
		sourceCache: map[string]buildSourceCacheEntry{}, knownAliases: map[string]bool{},
		topics: map[string]string{},
	}
}

func personTestExecState(st *personLoopState, fn string, args any) *tool.Result {
	raw := personTestRawArgs(args)
	return st.Execute(&tool.ExecuteContext{Ctx: context.Background(), UserID: st.userID, ConvID: st.convID}, fn, raw)
}

func personTestExecBuild(st *buildLoopState, fn string, args any) *tool.Result {
	raw := personTestRawArgs(args)
	return st.Execute(&tool.ExecuteContext{Ctx: context.Background(), UserID: st.userID}, fn, raw)
}

func personTestRawArgs(args any) json.RawMessage {
	switch v := args.(type) {
	case nil:
		return nil
	case json.RawMessage:
		return v
	case string:
		return json.RawMessage(v)
	default:
		b, err := json.Marshal(v)
		if err != nil {
			panic(err)
		}
		return b
	}
}

func personTestResultMap(t *testing.T, res *tool.Result) map[string]any {
	t.Helper()
	if res == nil {
		t.Fatal("nil result")
	}
	if !res.Success {
		t.Fatalf("tool failed: %s", res.Error)
	}
	var out map[string]any
	if err := json.Unmarshal(res.Data, &out); err != nil {
		t.Fatalf("decode result %s: %v", res.Data, err)
	}
	return out
}

func personTestResultAllowFail(t *testing.T, res *tool.Result) map[string]any {
	t.Helper()
	if res == nil {
		return nil
	}
	var out map[string]any
	if len(res.Data) > 0 {
		if err := json.Unmarshal(res.Data, &out); err != nil {
			t.Fatalf("decode result %s: %v", res.Data, err)
		}
	}
	return out
}

func personTestAliases(t *testing.T, raw string) []string {
	t.Helper()
	out, err := service.DecodePersonAliases(raw)
	if err != nil {
		t.Fatalf("decode aliases %q: %v", raw, err)
	}
	return out
}
