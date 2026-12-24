package agent

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/llmcost"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

type profileConsumerEnv struct {
	db     *gorm.DB
	conv   *service.ConversationRepo
	msg    *service.MessageRepo
	facts  *service.UserProfileFactRepo
	legacy *service.UserProfileRepo
	state  *service.PostProcessStateRepo
	worker *UserProfileWorker
	mock   *syncMockLLM
}

func newProfileConsumerEnv(t *testing.T) *profileConsumerEnv {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "profile.db")+"?_busy_timeout=5000"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Conversation{}, &model.Message{}, &model.UserProfile{}, &model.UserProfileFact{},
		&model.PostProcessState{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	mock := &syncMockLLM{}
	msgRepo := service.NewMessageRepo(db, service.NewConversationRuntime())
	factRepo := service.NewUserProfileFactRepo(db)
	legacyRepo := service.NewUserProfileRepo(db)
	worker := &UserProfileWorker{
		flashClient: mock,
		registry:    noopRegistry(),
		profileRepo: legacyRepo,
		factRepo:    factRepo,
		msgRepo:     msgRepo,
	}
	return &profileConsumerEnv{
		db: db, conv: service.NewConversationRepo(db, service.NewConversationRuntime()), msg: msgRepo, facts: factRepo,
		legacy: legacyRepo, state: service.NewPostProcessStateRepo(db), worker: worker, mock: mock,
	}
}

func seedConsumerMsg(t *testing.T, db *gorm.DB, m model.Message) {
	t.Helper()
	if m.Status == 0 {
		m.Status = model.MsgStatusNormal
	}
	if err := db.Create(&m).Error; err != nil {
		t.Fatalf("seed msg %s: %v", m.ID, err)
	}
}

func TestProfileConsumer_RunFiltersAndAdvances(t *testing.T) {
	env := newProfileConsumerEnv(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	// 已有 active 事实 → 走正常增量提取
	if err := env.db.Create(&model.UserProfileFact{ID: "f0", UserID: "u1", Field: "称呼", Value: "旧称呼", Status: model.FactStatusActive, Source: model.FactSourceUser}).Error; err != nil {
		t.Fatal(err)
	}
	seedConsumerMsg(t, env.db, model.Message{ID: "m1", ConversationID: "c1", UserID: "u1", Role: "user", Content: "我是小明", CreatedAt: base})
	seedConsumerMsg(t, env.db, model.Message{ID: "m2", ConversationID: "c1", UserID: "u1", Role: "assistant", Content: "回答", CreatedAt: base.Add(time.Second)})
	seedConsumerMsg(t, env.db, model.Message{ID: "m3", ConversationID: "c1", UserID: "u1", Role: "user", Content: "内部", IsInternal: true, CreatedAt: base.Add(2 * time.Second)})
	seedConsumerMsg(t, env.db, model.Message{ID: "m4", ConversationID: "c1", UserID: "u1", Role: "user", Content: "子代理", IsSubAgent: true, CreatedAt: base.Add(3 * time.Second)})
	seedConsumerMsg(t, env.db, model.Message{ID: "m5", ConversationID: "c1", UserID: "u1", Role: "user", Content: "已删", Status: model.MsgStatusDeleted, CreatedAt: base.Add(4 * time.Second)})
	seedConsumerMsg(t, env.db, model.Message{ID: "m6", ConversationID: "c1", UserID: "u1", Role: "tool", Content: "工具", CreatedAt: base.Add(5 * time.Second)})
	seedConsumerMsg(t, env.db, model.Message{ID: "m7", ConversationID: "c1", UserID: "u1", Role: "user", Content: "第二问", CreatedAt: base.Add(6 * time.Second)})
	seedConsumerMsg(t, env.db, model.Message{ID: "other", ConversationID: "c2", UserID: "u1", Role: "user", Content: "别会话", CreatedAt: base.Add(7 * time.Second)})

	// 空批：无新消息不调 LLM
	env.mock.responses = []llm.Message{{Content: `{}`}}
	next, err := env.worker.Run(ctx, PostProcessRun{Scope: PostProcessScope{Type: ScopeConversation, ID: "c1"}, Cursor: "", UserID: "u1", TriggerConvID: "c1"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if env.mock.callCount != 1 {
		t.Fatalf("expected 1 LLM call, got %d", env.mock.callCount)
	}
	xml := env.mock.reqs[0].Messages[0].Content
	for _, want := range []string{"我是小明", "第二问"} {
		if !strings.Contains(xml, want) {
			t.Fatalf("eligible user msg missing %q: %s", want, xml)
		}
	}
	for _, bad := range []string{"内部", "子代理", "已删", "工具", "别会话", "回答"} {
		if strings.Contains(xml, bad) {
			t.Fatalf("ineligible msg leaked %q: %s", bad, xml)
		}
	}
	if len(env.mock.scenarios) == 0 {
		t.Fatal("normal extract scenario not recorded")
	}
	nsc := env.mock.scenarios[len(env.mock.scenarios)-1]
	if nsc.Category != llmcost.CategoryPostChat || nsc.SubCategory != llmcost.SubProfileExtract || nsc.ConvID != "c1" || nsc.UserID != "u1" {
		t.Fatalf("normal extract scenario wrong: %+v", nsc)
	}
	last, err := service.DecodeMessageCursor(next)
	if err != nil || last.ID != "m7" {
		t.Fatalf("next cursor wrong: %+v err=%v next=%s", last, err, next)
	}
	// 再次运行无新消息 → 原 cursor，不调 LLM
	next2, err := env.worker.Run(ctx, PostProcessRun{Scope: PostProcessScope{Type: ScopeConversation, ID: "c1"}, Cursor: next, UserID: "u1", TriggerConvID: "c1"})
	if err != nil || next2 != next || env.mock.callCount != 1 {
		t.Fatalf("empty batch should no-op: next2=%q err=%v calls=%d", next2, err, env.mock.callCount)
	}
	// 非法 scope / 缺 userID
	if _, err := env.worker.Run(ctx, PostProcessRun{Scope: PostProcessScope{Type: ScopeUser, ID: "u1"}}); err == nil {
		t.Fatal("invalid scope should error")
	}
	if _, err := env.worker.Run(ctx, PostProcessRun{Scope: PostProcessScope{Type: ScopeConversation, ID: "c1"}}); err == nil {
		t.Fatal("missing user id should error")
	}
}

func TestProfileConsumer_ErrorsKeepCursor(t *testing.T) {
	env := newProfileConsumerEnv(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	if err := env.db.Create(&model.UserProfileFact{ID: "f0", UserID: "u1", Field: "称呼", Value: "旧称呼", Status: model.FactStatusActive, Source: model.FactSourceUser}).Error; err != nil {
		t.Fatal(err)
	}
	seedConsumerMsg(t, env.db, model.Message{ID: "m1", ConversationID: "c1", UserID: "u1", Role: "user", Content: "我是小明", CreatedAt: base})

	// cursor 损坏 → error，不从头重抽
	if _, err := env.worker.Run(ctx, PostProcessRun{Scope: PostProcessScope{Type: ScopeConversation, ID: "c1"}, Cursor: "not-json", UserID: "u1"}); err == nil || !strings.Contains(err.Error(), "decode cursor") {
		t.Fatalf("corrupt cursor error = %v", err)
	}
	// LLM 无响应（transport 错误）→ 原 cursor + error
	env.mock.responses = nil
	cur, err := env.worker.Run(ctx, PostProcessRun{Scope: PostProcessScope{Type: ScopeConversation, ID: "c1"}, Cursor: "", UserID: "u1"})
	if err == nil || cur != "" {
		t.Fatalf("transport error should keep cursor: cur=%q err=%v", cur, err)
	}
	facts, _ := env.facts.ListAllByUser(ctx, "u1")
	if len(facts) != 1 {
		t.Fatalf("failed run must not write facts: %+v", facts)
	}
	// JSON 解析失败 → error（不再静默 nil）
	env.mock = &syncMockLLM{responses: []llm.Message{{Content: "{not-json"}}}
	env.worker.flashClient = env.mock
	cur, err = env.worker.Run(ctx, PostProcessRun{Scope: PostProcessScope{Type: ScopeConversation, ID: "c1"}, Cursor: "", UserID: "u1"})
	if err == nil || cur != "" {
		t.Fatalf("parse failure should keep cursor: cur=%q err=%v", cur, err)
	}
	// DB 查询错误（删表）带语境
	if err := env.db.Migrator().DropTable(&model.UserProfileFact{}); err != nil {
		t.Fatal(err)
	}
	if _, err := env.worker.Run(ctx, PostProcessRun{Scope: PostProcessScope{Type: ScopeConversation, ID: "c1"}, Cursor: "", UserID: "u1"}); err == nil || !strings.Contains(err.Error(), "profile") {
		t.Fatalf("db error should be wrapped: %v", err)
	}
}

func TestProfileConsumer_ColdStartErrorAndScenario(t *testing.T) {
	env := newProfileConsumerEnv(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	seedConsumerMsg(t, env.db, model.Message{ID: "m1", ConversationID: "c1", UserID: "u1", Role: "user", Content: "我是小明", CreatedAt: base})

	// 冷启动解析失败 → error
	env.mock.responses = []llm.Message{{Content: "{not-json"}}
	cur, err := env.worker.Run(ctx, PostProcessRun{Scope: PostProcessScope{Type: ScopeConversation, ID: "c1"}, Cursor: "", UserID: "u1", TriggerConvID: "c1"})
	if err == nil || cur != "" {
		t.Fatalf("cold start parse failure should return error: cur=%q err=%v", cur, err)
	}
	// 冷启动成功：scenario SubProfileColdStart + ConvID
	env.mock = &syncMockLLM{responses: []llm.Message{{Content: `{"籍贯":["河南焦作"]}`}}}
	env.worker.flashClient = env.mock
	next, err := env.worker.Run(ctx, PostProcessRun{Scope: PostProcessScope{Type: ScopeConversation, ID: "c1"}, Cursor: "", UserID: "u1", TriggerConvID: "c1"})
	if err != nil {
		t.Fatalf("cold start success: %v", err)
	}
	if next == "" {
		t.Fatal("successful run should advance cursor")
	}
	if len(env.mock.scenarios) == 0 {
		t.Fatal("scenario not recorded")
	}
	sc := env.mock.scenarios[len(env.mock.scenarios)-1]
	if sc.Category != llmcost.CategoryPostChat || sc.SubCategory != llmcost.SubProfileColdStart || sc.ConvID != "c1" || sc.UserID != "u1" {
		t.Fatalf("cold start scenario wrong: %+v", sc)
	}
	facts, _ := env.facts.GetActiveByField(ctx, "u1", "籍贯")
	if len(facts) != 1 || facts[0].Value != "河南焦作" {
		t.Fatalf("cold start facts wrong: %+v", facts)
	}
}

func TestProfileConsumer_ApplyAtomicErrorAndCleanupDegrade(t *testing.T) {
	env := newProfileConsumerEnv(t)
	ctx := context.Background()
	// 用 SQLite trigger 让第二个字段失败 → applyExtracted 返回 error
	if err := env.db.Exec(`CREATE TRIGGER fail_field BEFORE INSERT ON user_profile_facts
		WHEN NEW.field = '职业阶段' BEGIN SELECT RAISE(ABORT, 'boom'); END;`).Error; err != nil {
		t.Fatal(err)
	}
	err := env.worker.applyExtracted(ctx, "u1", map[string][]string{
		"称呼":   {"小明"},
		"职业阶段": {"后端工程师"},
	}, "我是小明，后端工程师")
	if err == nil || !strings.Contains(err.Error(), "reconcile") {
		t.Fatalf("applyExtracted should error: %v", err)
	}
	facts, _ := env.facts.ListAllByUser(ctx, "u1")
	if len(facts) != 0 {
		t.Fatalf("atomic apply should roll back all fields: %+v", facts)
	}
	if err := env.db.Exec("DROP TRIGGER fail_field").Error; err != nil {
		t.Fatal(err)
	}
	// CleanupOutdated 失败仅日志，不返回 error
	if err := env.db.Callback().Delete().Before("gorm:delete").Register("fail_cleanup", func(tx *gorm.DB) {
		if tx.Statement.Table == "user_profile_facts" {
			tx.AddError(errors.New("cleanup boom"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := env.worker.applyExtracted(ctx, "u1", map[string][]string{"称呼": {"小明"}}, "我是小明"); err != nil {
		t.Fatalf("CleanupOutdated failure must not bubble: %v", err)
	}
	facts, _ = env.facts.ListAllByUser(ctx, "u1")
	if len(facts) != 1 {
		t.Fatalf("fact should be written despite cleanup error: %+v", facts)
	}
}

func TestProfileConsumer_InitCursorsChunkAndEmpty(t *testing.T) {
	env := newProfileConsumerEnv(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	const n = 205
	msgs := make([]model.Message, 0, n)
	for i := 0; i < n; i++ {
		convID := "c" + pad3(i)
		msgs = append(msgs, model.Message{ID: "m" + pad3(i), ConversationID: convID, UserID: "u1", Role: "user", Content: "q", Status: 1, CreatedAt: base.Add(time.Duration(i) * time.Second)})
	}
	// 额外一条 assistant 不应被当作 cursor
	msgs = append(msgs, model.Message{ID: "a-extra", ConversationID: "c000", UserID: "u1", Role: "assistant", Content: "a", Status: 1, CreatedAt: base.Add(999 * time.Second)})
	if err := env.db.Create(&msgs).Error; err != nil {
		t.Fatal(err)
	}
	queries := 0
	if err := env.db.Callback().Query().Before("gorm:query").Register("count_msgs", func(tx *gorm.DB) {
		if strings.Contains(strings.ToLower(tx.Statement.SQL.String()), "from messages") {
			queries++
		}
	}); err != nil {
		t.Fatal(err)
	}
	scopes := make([]PostProcessScope, 0, n+1)
	for i := 0; i < n; i++ {
		scopes = append(scopes, PostProcessScope{Type: ScopeConversation, ID: "c" + pad3(i)})
	}
	scopes = append(scopes, PostProcessScope{Type: ScopeConversation, ID: "empty-conv"})
	out, err := env.worker.InitCursors(ctx, scopes)
	if err != nil {
		t.Fatalf("InitCursors: %v", err)
	}
	if len(out) != n+1 {
		t.Fatalf("map len = %d, want %d", len(out), n+1)
	}
	if out["empty-conv"] != "" {
		t.Fatalf("empty conv should map to empty cursor, got %q", out["empty-conv"])
	}
	coord, err := service.DecodeMessageCursor(out["c000"])
	if err != nil || coord.ID != "m000" {
		t.Fatalf("c000 cursor wrong: %+v err=%v", coord, err)
	}
	if queries > 2 {
		t.Fatalf("InitCursors should chunk into <=2 message queries, got %d", queries)
	}
	single, err := env.worker.InitCursor(ctx, PostProcessScope{Type: ScopeConversation, ID: "empty-conv"})
	if err != nil || single != "" {
		t.Fatalf("InitCursor empty: %q err=%v", single, err)
	}
	if _, err := env.worker.InitCursors(ctx, []PostProcessScope{{Type: ScopeConversation, ID: "c000"}}); err != nil {
		t.Fatalf("InitCursors single: %v", err)
	}
	// 错误路径：闭库
	sqlDB, _ := env.db.DB()
	_ = sqlDB.Close()
	if _, err := env.worker.InitCursors(ctx, scopes[:1]); err == nil {
		t.Fatal("InitCursors closed db should error")
	}
	if _, err := env.worker.InitCursor(ctx, scopes[0]); err == nil {
		t.Fatal("InitCursor closed db should error")
	}
}

func TestProfileConsumer_RunnerSaveSuccessFailureAtLeastOnce(t *testing.T) {
	env := newProfileConsumerEnv(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	if err := env.db.Create(&model.Conversation{ID: "c1", UserID: "u1"}).Error; err != nil {
		t.Fatal(err)
	}
	seedConsumerMsg(t, env.db, model.Message{ID: "m1", ConversationID: "c1", UserID: "u1", Role: "user", Content: "我是小明", CreatedAt: base})
	if err := env.db.Create(&model.UserProfileFact{ID: "f0", UserID: "u1", Field: "称呼", Value: "小明", Status: model.FactStatusActive, Source: model.FactSourceUserStated, EvidenceCount: 1}).Error; err != nil {
		t.Fatal(err)
	}
	env.mock.responses = []llm.Message{{Content: `{"称呼":["小明"]}`}, {Content: `{"称呼":["小明"]}`}}
	runner := NewPostProcessRunner(&PostProcessRunnerConfig{
		Runtime:  service.NewConversationRuntime(),
		ConvRepo: env.conv, StateRepo: env.state,
		Registry: NewPostProcessRegistry(env.worker),
		Purge:    &fakePurger{ephemeral: false},
	})
	// 第一次 SaveSuccess 失败：Run 成功但水位未推进
	failSave := true
	if err := env.db.Callback().Create().Before("gorm:create").Register("fail_state_save", func(tx *gorm.DB) {
		if !failSave {
			return
		}
		if st, ok := tx.Statement.Dest.(*model.PostProcessState); ok && st.Consumer == profileConsumerName {
			tx.AddError(errors.New("state save boom"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := runner.ProcessConversationIdle(ctx, "c1", "u1"); err == nil || !strings.Contains(err.Error(), "save success") {
		t.Fatalf("expected save success error, got %v", err)
	}
	if st, _ := env.state.Get(ctx, profileConsumerName, scopeTypeConversation, "c1"); st != nil {
		t.Fatalf("state must not advance on SaveSuccess failure: %+v", st)
	}
	var row model.UserProfileFact
	if err := env.db.Where("id = ?", "f0").First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.EvidenceCount != 2 {
		t.Fatalf("first run should +1 evidence: %d", row.EvidenceCount)
	}
	// 重试：重放同一批 → evidence_count 再 +1（at-least-once 已知行为），之后 SaveSuccess 推进
	failSave = false
	if err := runner.ProcessConversationIdle(ctx, "c1", "u1"); err != nil {
		t.Fatalf("retry should succeed: %v", err)
	}
	if env.mock.callCount != 2 {
		t.Fatalf("retry should re-call LLM, calls=%d", env.mock.callCount)
	}
	if err := env.db.Where("id = ?", "f0").First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.EvidenceCount != 3 {
		t.Fatalf("at-least-once replay should +1 evidence again: got %d want 3", row.EvidenceCount)
	}
	st, _ := env.state.Get(ctx, profileConsumerName, scopeTypeConversation, "c1")
	if st == nil || st.Cursor == "" {
		t.Fatalf("final state should advance: %+v", st)
	}
}

func TestProfileConsumer_ColdStartApplyErrorKeepsCursor(t *testing.T) {
	env := newProfileConsumerEnv(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	seedConsumerMsg(t, env.db, model.Message{ID: "m1", ConversationID: "c1", UserID: "u1", Role: "user", Content: "我是小明", CreatedAt: base})
	if err := env.db.Exec(`CREATE TRIGGER fail_cold_insert BEFORE INSERT ON user_profile_facts
		BEGIN SELECT RAISE(ABORT, 'cold apply boom'); END;`).Error; err != nil {
		t.Fatal(err)
	}
	env.mock.responses = []llm.Message{{Content: `{"籍贯":["河南焦作"]}`}}
	cur, err := env.worker.Run(ctx, PostProcessRun{Scope: PostProcessScope{Type: ScopeConversation, ID: "c1"}, Cursor: "", UserID: "u1", TriggerConvID: "c1"})
	if err == nil || !strings.Contains(err.Error(), "cold start apply") || cur != "" {
		t.Fatalf("cold start apply failure should error and keep cursor: cur=%q err=%v", cur, err)
	}
}

func TestProfileConsumer_ParseExtractedFactsSkipsInvalidValues(t *testing.T) {
	got, err := parseExtractedFacts(`{"称呼":123,"籍贯":["河南"],"职业阶段":"工程师","偏好":{"a":1}}`)
	if err != nil {
		t.Fatalf("parseExtractedFacts: %v", err)
	}
	if _, ok := got["称呼"]; ok {
		t.Fatalf("non-string/non-array field should be skipped: %+v", got)
	}
	if _, ok := got["偏好"]; ok {
		t.Fatalf("object field should be skipped: %+v", got)
	}
	if len(got["籍贯"]) != 1 || got["籍贯"][0] != "河南" {
		t.Fatalf("array field wrong: %+v", got)
	}
	if len(got["职业阶段"]) != 1 || got["职业阶段"][0] != "工程师" {
		t.Fatalf("string field wrong: %+v", got)
	}
	if _, err := parseExtractedFacts("{not-json"); err == nil {
		t.Fatal("invalid json should error")
	}
}

func TestProfileConsumer_ExtractNormalAndXMLBranches(t *testing.T) {
	ctx := context.Background()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.UserProfile{}, &model.UserProfileFact{}); err != nil {
		t.Fatal(err)
	}
	legacyRepo := service.NewUserProfileRepo(db)
	factRepo := service.NewUserProfileFactRepo(db)
	mock := &syncMockLLM{responses: []llm.Message{{Content: `{}`}}}
	w := newTestProfileWorker(mock, legacyRepo, factRepo)

	// 空消息直接 no-op
	if err := w.extractNormal(ctx, "u1", "c1", nil, false); err != nil {
		t.Fatalf("empty messages should no-op: %v", err)
	}
	if mock.callCount != 0 {
		t.Fatalf("empty messages should not call LLM, calls=%d", mock.callCount)
	}
	// 同一 DB 无法分别删两张表且保留另一张：先测 legacy 表缺失
	if err := db.Migrator().DropTable(&model.UserProfile{}); err != nil {
		t.Fatal(err)
	}
	if err := w.extractNormal(ctx, "u1", "c1", testMsgs("你好"), true); err == nil || !strings.Contains(err.Error(), "GetByUser(legacy)") {
		t.Fatalf("legacy GetByUser error = %v", err)
	}
	if _, err := w.buildExtractionXML(ctx, "u1", testMsgs("你好"), true); err == nil || !strings.Contains(err.Error(), "GetByUser(legacy)") {
		t.Fatalf("buildExtractionXML legacy error = %v", err)
	}
	// 再测 fact 表缺失
	if err := db.Migrator().DropTable(&model.UserProfileFact{}); err != nil {
		t.Fatal(err)
	}
	if err := w.extractNormal(ctx, "u1", "c1", testMsgs("你好"), false); err == nil || !strings.Contains(err.Error(), "GetActiveByUser") {
		t.Fatalf("fact GetActiveByUser error = %v", err)
	}
	if _, err := w.buildExtractionXML(ctx, "u1", testMsgs("你好"), false); err == nil || !strings.Contains(err.Error(), "GetActiveByUser") {
		t.Fatalf("buildExtractionXML fact error = %v", err)
	}
}
