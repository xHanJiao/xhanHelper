package agent

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/agent/retrieval"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

func TestBuildMessagesForFlash_ForkLegacyReplay(t *testing.T) {
	at := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	orig := "原始问题"
	replayExtra := `{"fork_legacy_replay":true}`
	user := model.Message{ID: "fu", Role: "user", Content: "当前问题", OriginalContent: &orig, XMLContext: nil, Extra: &replayExtra, CreatedAt: at}
	plain := model.Message{ID: "pu", Role: "user", Content: "纯文本", CreatedAt: at}
	// fork 保留的 legacy plan notice XML：仍按 legacy 重放（SimpleUserContent）
	noticeXML := "<ctx>当前处于计划模式（只读讨论状态）</ctx>"
	notice := model.Message{ID: "nu", Role: "user", Content: "计划", XMLContext: &noticeXML, CreatedAt: at}
	// 非 user 带 marker 不触发 user 重放分支
	assistant := model.Message{ID: "fa", Role: "assistant", Content: "回答", Extra: &replayExtra, CreatedAt: at}
	// 非 fork 的普通 user（带 irrelevant extra）保持原文
	unrelated := `{"envelope_v":0}`
	normal := model.Message{ID: "normal", Role: "user", Content: "普通", Extra: &unrelated, CreatedAt: at}
	// 损坏 extra 不清空 content、降级为原文
	badExtra := "{bad"
	corrupt := model.Message{ID: "bu", Role: "user", Content: "损坏", Extra: &badExtra, CreatedAt: at}
	// 空 XML + marker 但非 user → 原文
	assistantNoXML := model.Message{ID: "ba", Role: "assistant", Content: "助手", XMLContext: nil, CreatedAt: at}

	history := []model.Message{user, plain, notice, assistant, normal, corrupt, assistantNoXML}
	msgs := BuildMessagesForFlash(history, true)
	if len(msgs) != len(history) {
		t.Fatalf("message count = %d, want %d", len(msgs), len(history))
	}
	if msgs[0].Content != SimpleUserContent(&user) || !strings.Contains(msgs[0].Content, orig) {
		t.Fatalf("fork legacy user should replay SimpleUserContent: %q want %q", msgs[0].Content, SimpleUserContent(&user))
	}
	if msgs[1].Content != "纯文本" {
		t.Fatalf("plain user changed: %q", msgs[1].Content)
	}
	if msgs[2].Content != SimpleUserContent(&notice) {
		t.Fatalf("legacy plan notice should use SimpleUserContent: %q", msgs[2].Content)
	}
	if msgs[3].Content != "回答" {
		t.Fatalf("assistant with replay marker should stay raw: %q", msgs[3].Content)
	}
	if msgs[4].Content != "普通" || msgs[5].Content != "损坏" || msgs[6].Content != "助手" {
		t.Fatalf("non-fork messages changed: %q %q %q", msgs[4].Content, msgs[5].Content, msgs[6].Content)
	}
	// fork 标记但空 XML、原消息没有 OriginalContent → 回退 Content
	fallbackExtra := `{"fork_legacy_replay":true}`
	fb := model.Message{ID: "fb", Role: "user", Content: "没有原文", XMLContext: nil, Extra: &fallbackExtra, CreatedAt: at}
	fbm := BuildMessagesForFlash([]model.Message{fb}, true)
	if len(fbm) != 1 || !strings.Contains(fbm[0].Content, "没有原文") {
		t.Fatalf("fork legacy replay fallback wrong: %+v", fbm)
	}
}

func setupAgentCASDB(t *testing.T) (*gorm.DB, *service.ConversationRuntime, *service.ConversationRepo, *service.PostProcessStateRepo) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(t.TempDir()+"/agent_cas.db"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Conversation{}, &model.Message{}, &model.PostProcessState{}, &model.DelayedTask{},
		&model.ConversationCompaction{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	rt := service.NewConversationRuntime()
	return db, rt, service.NewConversationRepo(db, rt), service.NewPostProcessStateRepo(db)
}

func TestPostProcessRunner_MissingStateAndLockBoundary(t *testing.T) {
	db, rt, convRepo, stateRepo := setupAgentCASDB(t)
	ctx := context.Background()
	if err := db.Create(&model.Conversation{ID: "c1", UserID: "u1", Extra: "{}"}).Error; err != nil {
		t.Fatal(err)
	}
	lockedDuringRun := make(chan bool, 1)
	consumer := &testPostProcessConsumer{name: "profile_extract", scope: ScopeConversation, run: func(ctx context.Context, run PostProcessRun) (string, error) {
		// runner 在运行 consumer 期间不得持 opLock：另起 goroutine 应能拿到锁。
		acquired := make(chan struct{})
		go func() {
			unlock := rt.Lock("c1")
			close(acquired)
			unlock()
		}()
		select {
		case <-acquired:
			lockedDuringRun <- true
		case <-time.After(time.Second):
			lockedDuringRun <- false
		}
		return "cursor-1", nil
	}}
	runner := NewPostProcessRunner(&PostProcessRunnerConfig{
		ConvRepo: convRepo, StateRepo: stateRepo,
		Registry: NewPostProcessRegistry(consumer), Purge: &fakePurger{}, Runtime: rt,
	})
	if err := runner.ProcessConversationIdle(ctx, "c1", "u1"); err != nil {
		t.Fatalf("ProcessConversationIdle: %v", err)
	}
	if !<-lockedDuringRun {
		t.Fatal("opLock must not be held while consumer runs")
	}
	st, _ := stateRepo.Get(ctx, "profile_extract", "conversation", "c1")
	if st == nil || st.Cursor != "cursor-1" || st.Revision != 1 {
		t.Fatalf("missing state insert should use revision=1: %+v", st)
	}
}

func TestPostProcessRunner_CASStaleNoOpSuccessAndError(t *testing.T) {
	db, rt, convRepo, stateRepo := setupAgentCASDB(t)
	ctx := context.Background()
	if err := db.Create(&model.Conversation{ID: "c1", UserID: "u1", Extra: "{}"}).Error; err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	cursor1 := service.EncodeMessageCursor(at, "rewound-1")
	cursor2 := service.EncodeMessageCursor(at, "rewound-0") // 早于 cursor1：rewind 回退到更早游标
	rewindState := func(convID, cursor string) {
		coord, err := service.DecodeMessageCursor(cursor)
		if err != nil {
			t.Fatal(err)
		}
		tx := db.Begin()
		if tx.Error != nil {
			t.Fatal(tx.Error)
		}
		if err := stateRepo.SaveRewindProfileStateTx(tx, convID, cursor, coord.Time, coord.ID, time.Now()); err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
		if err := tx.Commit().Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Create(&model.PostProcessState{
		Consumer: "profile_extract", ScopeType: "conversation", ScopeID: "c1", Cursor: "old", Revision: 1,
	}).Error; err != nil {
		t.Fatal(err)
	}

	// 成功路径：消费期间 rewind 递增 revision → 旧快照 CAS 失败 → no-op 成功返回，不覆盖 rewind 结果。
	calls := 0
	successConsumer := &testPostProcessConsumer{name: "profile_extract", scope: ScopeConversation, run: func(ctx context.Context, run PostProcessRun) (string, error) {
		calls++
		if run.Cursor != "old" {
			t.Fatalf("snapshot cursor = %q, want old", run.Cursor)
		}
		rewindState("c1", cursor1)
		return "stale-cursor", nil
	}}
	runner := NewPostProcessRunner(&PostProcessRunnerConfig{
		ConvRepo: convRepo, StateRepo: stateRepo,
		Registry: NewPostProcessRegistry(successConsumer), Purge: &fakePurger{}, Runtime: rt,
	})
	if err := runner.ProcessConversationIdle(ctx, "c1", "u1"); err != nil {
		t.Fatalf("stale CAS success should be no-op success, got %v", err)
	}
	if calls != 1 {
		t.Fatalf("consumer calls = %d, want 1", calls)
	}
	st, _ := stateRepo.Get(ctx, "profile_extract", "conversation", "c1")
	if st == nil || st.Cursor != cursor1 || st.Revision != 2 {
		t.Fatalf("rewind state must not be overwritten by stale CAS: %+v", st)
	}

	// 失败路径：消费期间 rewind 递增 revision，consumer 返回错误 → SaveErrorIfRevision 失败 → no-op 成功返回，
	// 不写 last_error，不清 cursor。
	if err := db.Model(&model.PostProcessState{}).
		Where("consumer = ? AND scope_type = ? AND scope_id = ?", "profile_extract", "conversation", "c1").
		Updates(map[string]any{"last_error": "prior", "revision": 5}).Error; err != nil {
		t.Fatal(err)
	}
	errConsumer := &testPostProcessConsumer{name: "profile_extract", scope: ScopeConversation, run: func(ctx context.Context, run PostProcessRun) (string, error) {
		rewindState("c1", cursor2)
		return "", errors.New("consumer boom")
	}}
	runnerErr := NewPostProcessRunner(&PostProcessRunnerConfig{
		ConvRepo: convRepo, StateRepo: stateRepo,
		Registry: NewPostProcessRegistry(errConsumer), Purge: &fakePurger{}, Runtime: rt,
	})
	if err := runnerErr.ProcessConversationIdle(ctx, "c1", "u1"); err != nil {
		t.Fatalf("stale CAS error should be no-op success, got %v", err)
	}
	st, _ = stateRepo.Get(ctx, "profile_extract", "conversation", "c1")
	if st == nil || st.Cursor != cursor2 || st.LastError != "prior" || st.Revision != 6 {
		t.Fatalf("stale error CAS must not mutate state: %+v", st)
	}
}

func TestPostProcessRunner_ConcurrentRunnersSingleCASWinner(t *testing.T) {
	db, rt, convRepo, stateRepo := setupAgentCASDB(t)
	ctx := context.Background()
	if err := db.Create(&model.Conversation{ID: "c-conc", UserID: "u1", Extra: "{}"}).Error; err != nil {
		t.Fatal(err)
	}
	// 两个 runner 都先读到「行不存在」快照，再并发 CAS 首次 INSERT；仅一个成功。
	// 用 barrier 保证双方都进入 Run 之后才返回（即快照都已读完）。
	var entered sync.WaitGroup
	entered.Add(2)
	release := make(chan struct{})
	makeRunner := func(cursor string) *PostProcessRunner {
		c := &testPostProcessConsumer{name: "profile_extract", scope: ScopeConversation, run: func(ctx context.Context, run PostProcessRun) (string, error) {
			entered.Done()
			<-release
			return cursor, nil
		}}
		return NewPostProcessRunner(&PostProcessRunnerConfig{
			ConvRepo: convRepo, StateRepo: stateRepo,
			Registry: NewPostProcessRegistry(c), Purge: &fakePurger{}, Runtime: rt,
		})
	}
	r1 := makeRunner("cursor-A")
	r2 := makeRunner("cursor-B")
	errCh := make(chan error, 2)
	go func() { errCh <- r1.ProcessConversationIdle(ctx, "c-conc", "u1") }()
	go func() { errCh <- r2.ProcessConversationIdle(ctx, "c-conc", "u1") }()
	entered.Wait()
	close(release)
	for i := 0; i < 2; i++ {
		if err := <-errCh; err != nil {
			t.Fatalf("concurrent runner should no-op success, got %v", err)
		}
	}
	st, _ := stateRepo.Get(ctx, "profile_extract", "conversation", "c-conc")
	if st == nil || st.Revision != 1 || (st.Cursor != "cursor-A" && st.Cursor != "cursor-B") {
		t.Fatalf("single CAS winner state wrong: %+v", st)
	}
}

func TestCompaction_StaleBoundaryNoCooldownAndOverflowError(t *testing.T) {
	base := time.Date(2026, 12, 24, 11, 0, 0, 0, time.UTC)

	t.Run("worker resume boundary stale skips without cooldown", func(t *testing.T) {
		var dbRef *gorm.DB
		mock := &compactMockLLM{steps: []func(context.Context, *llm.ChatRequest) (llm.Message, error){
			func(context.Context, *llm.ChatRequest) (llm.Message, error) {
				// 摘要请求期间边界消息被 rewind 隐藏：CreateIfConversationActive 应报 ErrCompactionBoundaryStale
				if err := dbRef.Model(&model.Message{}).Where("id = ?", "a1").Update("status", model.MsgStatusDeleted).Error; err != nil {
					return llm.Message{}, err
				}
				return llm.Message{Content: okSummary("stale")}, nil
			},
		}}
		o, msgRepo, compRepo, db := setupCompactionEnv(t, mock)
		dbRef = db
		seedCompactionConv(t, db, "c-stale")
		seedConvMsg(t, msgRepo, "c-stale", "u1", "user", "旧问题", base)
		seedConvMsg(t, msgRepo, "c-stale", "a1", "assistant", "旧回答", base.Add(time.Second))
		o.compactionThreshold = 100000
		o.subAgentCompactionThreshold = 1
		o.compactionKeepTokens = 5
		o.initCompactionRuntime()
		loaded, err := o.LoadHistory(context.Background(), HistoryLoadInput{ConvID: "c-stale"})
		if err != nil {
			t.Fatal(err)
		}
		before := len(loaded.Messages)
		got := o.maybeCompactWorkerResumeHistory(context.Background(), "u1", "c-stale", "SYS", []llm.ToolDefinition{{Name: "web"}}, loaded)
		if len(mock.reqs) != 1 {
			t.Fatalf("expected 1 summary call, got %d", len(mock.reqs))
		}
		if len(got.Messages) != before {
			t.Fatalf("stale skip should return original history: %d vs %d", len(got.Messages), before)
		}
		if o.autoCompactionCoolingDown("c-stale") {
			t.Fatal("boundary stale must not write cooldown")
		}
		if latest, _ := compRepo.LatestByConversation(context.Background(), "c-stale"); latest != nil {
			t.Fatalf("stale compaction must not write row: %+v", latest)
		}
	})

	t.Run("auto compaction boundary stale skips without cooldown", func(t *testing.T) {
		var dbRef *gorm.DB
		mock := &compactMockLLM{steps: []func(context.Context, *llm.ChatRequest) (llm.Message, error){
			func(context.Context, *llm.ChatRequest) (llm.Message, error) {
				if err := dbRef.Model(&model.Message{}).Where("id = ?", "a1").Update("status", model.MsgStatusDeleted).Error; err != nil {
					return llm.Message{}, err
				}
				return llm.Message{Content: okSummary("auto-stale")}, nil
			},
		}}
		o, msgRepo, compRepo, db := setupCompactionEnv(t, mock)
		dbRef = db
		seedCompactionConv(t, db, "c-auto-stale")
		seedConvMsg(t, msgRepo, "c-auto-stale", "u1", "user", "q", base)
		seedConvMsg(t, msgRepo, "c-auto-stale", "a1", "assistant", "a", base.Add(time.Second))
		o.compactionKeepTokens = 5
		snap := &compactionSnapshot{Client: mock, SystemPrompt: "SYS", Messages: []llm.Message{{Role: "user", Content: "q"}}}
		final := &llm.Message{Role: "assistant", Content: "a"}
		o.startAutoCompaction("u1", "c-auto-stale", 5000, snap, final, "a1", 1000)
		o.waitCompactions()
		if len(mock.reqs) != 1 {
			t.Fatalf("expected 1 auto summary call, got %d", len(mock.reqs))
		}
		if o.autoCompactionCoolingDown("c-auto-stale") {
			t.Fatal("auto boundary stale must not write cooldown")
		}
		if latest, _ := compRepo.LatestByConversation(context.Background(), "c-auto-stale"); latest != nil {
			t.Fatalf("auto stale compaction must not write row: %+v", latest)
		}
	})

	t.Run("overflow boundary stale and conversation inactive return error", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			want    error
			breakFn func(db *gorm.DB) error
		}{
			{
				name: "boundary stale",
				want: service.ErrCompactionBoundaryStale,
				breakFn: func(db *gorm.DB) error {
					return db.Model(&model.Message{}).Where("id = ?", "old-a").Update("status", model.MsgStatusDeleted).Error
				},
			},
			{
				name: "conversation inactive",
				want: ErrConversationInactive,
				breakFn: func(db *gorm.DB) error {
					return db.Model(&model.Conversation{}).Where("id = ?", "c-rec").Update("is_deleted", true).Error
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var dbRef *gorm.DB
				mock := &compactMockLLM{steps: []func(context.Context, *llm.ChatRequest) (llm.Message, error){
					func(context.Context, *llm.ChatRequest) (llm.Message, error) {
						if err := tc.breakFn(dbRef); err != nil {
							return llm.Message{}, err
						}
						return llm.Message{Content: okSummary("ovf")}, nil
					},
				}}
				o, msgRepo, compRepo, db := setupCompactionEnv(t, mock)
				dbRef = db
				o.compactionKeepTokens = 5
				seedCompactionConv(t, db, "c-rec")
				seedConvMsg(t, msgRepo, "c-rec", "old-u", "user", "旧问题", base)
				seedConvMsg(t, msgRepo, "c-rec", "old-a", "assistant", "旧回答", base.Add(time.Second))
				seedConvMsg(t, msgRepo, "c-rec", "cur-u", "user", "当前问题", base.Add(2*time.Second))
				state := &reactState{
					msgs: []llm.Message{
						{Role: "user", Content: "旧问题"},
						{Role: "assistant", Content: "旧回答"},
						{Role: "user", Content: "CURRENT-TURN"},
					},
					userMsgID:        "cur-u",
					turnStartIdx:     2,
					lastMainSnapshot: &compactionSnapshot{Client: mock},
				}
				req := &RunRequest{UserID: "u1", ConversationID: "c-rec", Mode: "work"}
				ok, err := o.recoverMainOverflow(context.Background(), req, state, "SYS", mock)
				if ok || !errors.Is(err, tc.want) {
					t.Fatalf("recoverMainOverflow = (%v, %v), want (false, %v)", ok, err, tc.want)
				}
				if len(mock.reqs) != 1 {
					t.Fatalf("overflow should not retry stale/inactive: calls=%d", len(mock.reqs))
				}
				if latest, _ := compRepo.LatestByConversation(context.Background(), "c-rec"); latest != nil {
					t.Fatalf("failed overflow must not write compaction: %+v", latest)
				}
			})
		}
	})
}

func TestLoadHistory_ForkCopiedCompactionRemap(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "fork_hist.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Conversation{}, &model.Message{}, &model.ConversationCompaction{},
		&model.ConversationPlan{}, &model.PostProcessState{}, &model.Embedding{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	ctx := context.Background()
	rt := service.NewConversationRuntime()
	msgRepo := service.NewMessageRepo(db, rt)
	compRepo := service.NewConversationCompactionRepo(db, rt)
	convRepo := service.NewConversationRepo(db, rt)
	o := &Orchestrator{subMsgRepo: msgRepo, compRepo: compRepo}

	base := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	if err := convRepo.Create(ctx, &model.Conversation{ID: "src", UserID: "u1", Title: "源", Extra: "{}"}); err != nil {
		t.Fatal(err)
	}
	msgs := []model.Message{
		{ID: "u1", ConversationID: "src", UserID: "u1", Role: "user", Content: "旧问题1", Status: model.MsgStatusNormal, CreatedAt: base},
		{ID: "a1", ConversationID: "src", UserID: "u1", Role: "assistant", Content: "旧回答1", Status: model.MsgStatusNormal, CreatedAt: base.Add(time.Second)},
		{ID: "u2", ConversationID: "src", UserID: "u1", Role: "user", Content: "尾问题", Status: model.MsgStatusNormal, CreatedAt: base.Add(2 * time.Second)},
		{ID: "a2", ConversationID: "src", UserID: "u1", Role: "assistant", Content: "尾回答", Status: model.MsgStatusNormal, CreatedAt: base.Add(3 * time.Second)},
		{ID: "u3", ConversationID: "src", UserID: "u1", Role: "user", Content: "新问题", Status: model.MsgStatusNormal, CreatedAt: base.Add(4 * time.Second)},
		{ID: "a3", ConversationID: "src", UserID: "u1", Role: "assistant", Content: "新回答", Status: model.MsgStatusNormal, CreatedAt: base.Add(5 * time.Second)},
	}
	if err := db.Create(&msgs).Error; err != nil {
		t.Fatal(err)
	}
	keep := "u2"
	if err := compRepo.Create(ctx, &model.ConversationCompaction{
		ID: "cmp1", ConversationID: "src", Summary: "FORK-CP", KeepFromMsgID: &keep, ThroughMsgID: "a2",
		TriggerMode: model.CompactionTriggerAuto, TokensBefore: 100, TokensAfter: 10, Model: "mock",
		CreatedAt: base.Add(3500 * time.Millisecond),
	}); err != nil {
		t.Fatal(err)
	}
	// assistant 边界（API 兼容）保持 inclusive：包含 a3 及之前，checkpoint through a2 后剩 u3 尾段。
	child, err := convRepo.ForkConversation(ctx, service.ForkInput{UserID: "u1", ConversationID: "src", MessageID: "a3"})
	if err != nil {
		t.Fatalf("fork: %v", err)
	}
	res, err := o.LoadHistory(ctx, HistoryLoadInput{ConvID: child.ID})
	if err != nil {
		t.Fatalf("load fork history: %v", err)
	}
	if res.Compaction == nil {
		t.Fatal("fork history must retain remapped compaction")
	}
	if len(res.Messages) != 3 {
		t.Fatalf("fork history messages = %d, want checkpoint + u3 + a3: %+v", len(res.Messages), res.Messages)
	}
	cp := res.Messages[0].Content
	if res.Messages[0].Role != "user" || !strings.HasPrefix(cp, "<conversation-checkpoint>") ||
		!strings.Contains(cp, "FORK-CP") || !strings.Contains(cp, "尾问题") || !strings.Contains(cp, "尾回答") ||
		strings.Contains(cp, "旧问题1") {
		t.Fatalf("fork checkpoint content wrong: %s", cp)
	}
	if res.Messages[1].Content != "新问题" || res.Messages[2].Content != "新回答" {
		t.Fatalf("post-checkpoint messages wrong: %+v", res.Messages[1:])
	}
}

func TestProfileConsumer_ForkInitialCursorAndRewindHidden(t *testing.T) {
	env := newProfileConsumerEnv(t)
	if err := env.db.AutoMigrate(&model.Embedding{}, &model.ConversationCompaction{}, &model.ConversationPlan{}); err != nil {
		t.Fatalf("migrate extra: %v", err)
	}
	ctx := context.Background()
	base := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	if err := env.db.Create(&model.UserProfileFact{ID: "f0", UserID: "u1", Field: "称呼", Value: "旧称呼", Status: model.FactStatusActive, Source: model.FactSourceUser}).Error; err != nil {
		t.Fatal(err)
	}
	if err := env.db.Create(&model.Conversation{ID: "src", UserID: "u1", Title: "源", Extra: "{}"}).Error; err != nil {
		t.Fatal(err)
	}
	seedConsumerMsg(t, env.db, model.Message{ID: "u1", ConversationID: "src", UserID: "u1", Role: "user", Content: "旧问题一", CreatedAt: base})
	seedConsumerMsg(t, env.db, model.Message{ID: "a1", ConversationID: "src", UserID: "u1", Role: "assistant", Content: "旧回答一", CreatedAt: base.Add(time.Second)})
	seedConsumerMsg(t, env.db, model.Message{ID: "u2", ConversationID: "src", UserID: "u1", Role: "user", Content: "旧问题二", CreatedAt: base.Add(2 * time.Second)})

	fork, err := env.conv.ForkConversation(ctx, service.ForkInput{UserID: "u1", ConversationID: "src", MessageID: "u2"})
	if err != nil {
		t.Fatalf("fork: %v", err)
	}
	st, err := env.state.Get(ctx, "profile_extract", "conversation", fork.ID)
	if err != nil || st == nil || st.Cursor == "" {
		t.Fatalf("fork init state missing: %+v err=%v", st, err)
	}
	seedConsumerMsg(t, env.db, model.Message{ID: "fork-new", ConversationID: fork.ID, UserID: "u1", Role: "user", Content: "分叉后的新问题", CreatedAt: base.Add(time.Minute)})

	env.mock.responses = []llm.Message{{Content: `{"称呼":["小明"]}`}}
	next, err := env.worker.Run(ctx, PostProcessRun{
		Scope: PostProcessScope{Type: ScopeConversation, ID: fork.ID}, Cursor: st.Cursor, UserID: "u1", TriggerConvID: fork.ID,
	})
	if err != nil {
		t.Fatalf("fork profile run: %v", err)
	}
	if next == st.Cursor || env.mock.callCount != 1 {
		t.Fatalf("fork should process only new messages: next=%q cursor=%q calls=%d", next, st.Cursor, env.mock.callCount)
	}
	xml := env.mock.reqs[0].Messages[0].Content
	if !strings.Contains(xml, "分叉后的新问题") || strings.Contains(xml, "旧问题一") || strings.Contains(xml, "旧问题二") {
		t.Fatalf("fork initial cursor must skip copied history: %s", xml)
	}

	// 源会话 rewind 到 u1：user 目标本身也隐藏（a1/u2/u1 全部 status=2），无更早可见 user → 游标空串；
	// worker 不得再读隐藏尾部，空游标+无可见消息也只空跑推进 revision。
	if err := env.conv.RewindConversation(ctx, service.RewindInput{UserID: "u1", ConversationID: "src", MessageID: "u1"}); err != nil {
		t.Fatalf("rewind src: %v", err)
	}
	rst, err := env.state.Get(ctx, "profile_extract", "conversation", "src")
	if err != nil || rst == nil {
		t.Fatalf("rewind state missing: %+v err=%v", rst, err)
	}
	if rst.Cursor != "" {
		t.Fatalf("rewind cursor = %q, want empty (no visible user strictly before target u1)", rst.Cursor)
	}
	if vis, verr := env.msg.ListByConversation(ctx, "src", 10); verr != nil || len(vis) != 0 {
		t.Fatalf("rewind visible messages = %+v err=%v, want none", vis, verr)
	}
	callsBefore := env.mock.callCount
	next2, err := env.worker.Run(ctx, PostProcessRun{
		Scope: PostProcessScope{Type: ScopeConversation, ID: "src"}, Cursor: rst.Cursor, UserID: "u1", TriggerConvID: "src",
	})
	if err != nil {
		t.Fatalf("rewind profile run: %v", err)
	}
	if next2 != "" || env.mock.callCount != callsBefore {
		t.Fatalf("rewind hidden tail must not be extracted: next=%q cursor=%q calls=%d->%d", next2, rst.Cursor, callsBefore, env.mock.callCount)
	}
}

func TestForkRewindEmbeddingRetentionWarmupAndEvict(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "fork_retention.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Conversation{}, &model.Message{}, &model.Embedding{},
		&model.ConversationCompaction{}, &model.PostProcessState{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	ctx := context.Background()
	rt := service.NewConversationRuntime()
	msgRepo := service.NewMessageRepo(db, rt)
	embRepo := service.NewEmbeddingRepo(db)
	convRepo := service.NewConversationRepo(db, rt)

	oldAt := time.Now().AddDate(0, 0, -90)
	newAt := time.Now().Add(-time.Hour)
	if err := convRepo.Create(ctx, &model.Conversation{ID: "src", UserID: "u1", Title: "源", Extra: "{}"}); err != nil {
		t.Fatal(err)
	}
	msgs := []model.Message{
		{ID: "old", ConversationID: "src", UserID: "u1", Role: "user", Content: "旧消息", Status: model.MsgStatusNormal, CreatedAt: oldAt},
		{ID: "new", ConversationID: "src", UserID: "u1", Role: "user", Content: "新消息", Status: model.MsgStatusNormal, CreatedAt: newAt},
		{ID: "tail", ConversationID: "src", UserID: "u1", Role: "assistant", Content: "尾回答", Status: model.MsgStatusNormal, CreatedAt: newAt.Add(time.Second)},
	}
	if err := db.Create(&msgs).Error; err != nil {
		t.Fatal(err)
	}
	vec := "[0.1,0.2]"
	embs := []model.Embedding{
		{ID: "old", EntityType: model.EntityTypeMessage, EntityID: "old", UserID: "u1", Model: "emb", Embedding: &vec, CreatedAt: oldAt},
		{ID: "new", EntityType: model.EntityTypeMessage, EntityID: "new", UserID: "u1", Model: "emb", Embedding: &vec, CreatedAt: newAt},
	}
	if err := db.Create(&embs).Error; err != nil {
		t.Fatal(err)
	}
	// assistant 边界 inclusive：复制 old/new/tail 三条，覆盖旧（超保留窗）与新 embedding。
	child, err := convRepo.ForkConversation(ctx, service.ForkInput{UserID: "u1", ConversationID: "src", MessageID: "tail"})
	if err != nil {
		t.Fatalf("fork: %v", err)
	}
	childMsgs, err := msgRepo.ListByConversation(ctx, child.ID, 10)
	if err != nil || len(childMsgs) != 3 {
		t.Fatalf("child messages = %+v err=%v", childMsgs, err)
	}
	oldChildID, newChildID := "", ""
	for _, m := range childMsgs {
		if m.Content == "旧消息" {
			oldChildID = m.ID
		} else if m.Content == "新消息" {
			newChildID = m.ID
		}
	}
	var oldChildEmb model.Embedding
	if err := db.First(&oldChildEmb, "entity_type = ? AND entity_id = ?", model.EntityTypeMessage, oldChildID).Error; err != nil {
		t.Fatalf("copied old embedding missing: %v", err)
	}
	if !oldChildEmb.CreatedAt.Equal(oldAt) {
		t.Fatalf("fork copy must preserve embedding created_at: got %v want %v", oldChildEmb.CreatedAt, oldAt)
	}

	vs := NewVectorStore()
	hs := retrieval.NewHistorySource(vs, msgRepo, embRepo, retrieval.NewTimeDecay(0), 30)
	hs.Warmup(ctx, nil)
	for _, id := range []string{oldChildID, "old"} {
		if _, ok := vs.GetVector(model.VectorPrefixMessage + id); ok {
			t.Errorf("expired embedding %s must not be warmed within retention window", id)
		}
	}
	for _, id := range []string{newChildID, "new"} {
		if _, ok := vs.GetVector(model.VectorPrefixMessage + id); !ok {
			t.Errorf("recent embedding %s should be warmed", id)
		}
	}
	for id, wantConv := range map[string]string{"new": "src", newChildID: child.ID} {
		matches := vs.Search([]float64{1, 0}, 100, func(e retrieval.Entry) bool {
			return e.ID == model.VectorPrefixMessage+id
		})
		if len(matches) != 1 || matches[0].Metadata["conv_id"] != wantConv {
			t.Fatalf("warmup vector %s must carry conv_id=%q metadata, got %+v", id, wantConv, matches)
		}
	}

	// 模拟旧向量仍在内存：cron 逐出应同时清旧源/旧 fork 复制向量与 DB 行，保留近期行。
	vs.Upsert(model.VectorPrefixMessage+"old", []float64{1, 0}, map[string]string{"type": model.VectorTypeMessage, "conv_id": "src"})
	vs.Upsert(model.VectorPrefixMessage+oldChildID, []float64{1, 0}, map[string]string{"type": model.VectorTypeMessage, "conv_id": child.ID})
	cr := &CronRunner{embeddingRepo: embRepo, vectorStore: vs, msgRetentionDays: 30}
	cr.evictStaleVectors(ctx)
	for _, id := range []string{"old", oldChildID} {
		if _, ok := vs.GetVector(model.VectorPrefixMessage + id); ok {
			t.Errorf("expired vector %s should be evicted", id)
		}
	}
	for _, id := range []string{"new", newChildID} {
		if _, ok := vs.GetVector(model.VectorPrefixMessage + id); !ok {
			t.Errorf("recent vector %s should stay", id)
		}
	}
	var oldRows, recentRows int64
	db.Model(&model.Embedding{}).Where("entity_type = ? AND entity_id IN ?", model.EntityTypeMessage, []string{"old", oldChildID}).Count(&oldRows)
	db.Model(&model.Embedding{}).Where("entity_type = ? AND entity_id IN ?", model.EntityTypeMessage, []string{"new", newChildID}).Count(&recentRows)
	if oldRows != 0 || recentRows != 2 {
		t.Fatalf("evict DB rows old=%d recent=%d, want 0/2", oldRows, recentRows)
	}
}

func TestEphemeralDestroyer_ForkChildPurgeKeepsSource(t *testing.T) {
	d, _, db, cleanup := setupDestroyer(t)
	defer cleanup()
	ctx := context.Background()
	src := &model.Conversation{ID: "fr-src", UserID: "u1", Title: "源", Extra: "{}"}
	if err := db.Create(src).Error; err != nil {
		t.Fatal(err)
	}
	msgs := []model.Message{
		{ID: "fr-u1", ConversationID: "fr-src", UserID: "u1", Role: "user", Content: "源问题一", Status: model.MsgStatusNormal, CreatedAt: time.Now().Add(-2 * time.Minute)},
		{ID: "fr-a1", ConversationID: "fr-src", UserID: "u1", Role: "assistant", Content: "源回答一", Status: model.MsgStatusNormal, CreatedAt: time.Now().Add(-time.Minute)},
	}
	if err := db.Create(&msgs).Error; err != nil {
		t.Fatal(err)
	}
	vec := "[0.1,0.2]"
	if err := db.Create(&model.Embedding{ID: "fr-u1", EntityType: model.EntityTypeMessage, EntityID: "fr-u1", UserID: "u1", Model: "emb", Embedding: &vec}).Error; err != nil {
		t.Fatal(err)
	}

	child, err := d.convRepo.ForkConversation(ctx, service.ForkInput{UserID: "u1", ConversationID: "fr-src", MessageID: "fr-a1"})
	if err != nil {
		t.Fatalf("fork: %v", err)
	}
	var childMsgs []model.Message
	if err := db.Where("conversation_id = ?", child.ID).Find(&childMsgs).Error; err != nil || len(childMsgs) != 2 {
		t.Fatalf("child messages = %+v err=%v", childMsgs, err)
	}
	childUserID := ""
	for _, m := range childMsgs {
		if m.Role == "user" {
			childUserID = m.ID
		}
	}
	if childUserID == "" {
		t.Fatal("child copied user message missing")
	}

	// 子会话可切无痕；源因仍有 fork 子会话被拒。
	if err := d.convRepo.UpdateEphemeral(ctx, child.ID, true); err != nil {
		t.Fatalf("child update ephemeral: %v", err)
	}
	if err := d.convRepo.UpdateEphemeral(ctx, "fr-src", true); !errors.Is(err, service.ErrHasForkChildren) {
		t.Fatalf("source with fork child want ErrHasForkChildren, got %v", err)
	}
	// 源与子各有一个向量；销毁子会话只能清理子会话向量。
	d.vectorStore.Upsert(model.VectorPrefixMessage+"fr-u1", []float64{1, 0}, map[string]string{"type": model.VectorTypeMessage, "conv_id": "fr-src"})
	d.vectorStore.Upsert(model.VectorPrefixMessage+childUserID, []float64{1, 0}, map[string]string{"type": model.VectorTypeMessage, "conv_id": child.ID})

	if err := d.BeginDestroy(ctx, child.ID, "u1"); err != nil {
		t.Fatalf("begin destroy child: %v", err)
	}
	if _, ok := d.vectorStore.GetVector(model.VectorPrefixMessage + "fr-u1"); !ok {
		t.Error("source vector must survive child destroy")
	}
	if _, ok := d.vectorStore.GetVector(model.VectorPrefixMessage + childUserID); ok {
		t.Error("child vector should be removed by begin destroy")
	}
	if err := d.RunPurge(ctx, child.ID); err != nil {
		t.Fatalf("run purge child: %v", err)
	}

	var childConvCount, childMsgCount, childEmbCount int64
	db.Model(&model.Conversation{}).Where("id = ?", child.ID).Count(&childConvCount)
	db.Model(&model.Message{}).Where("conversation_id = ?", child.ID).Count(&childMsgCount)
	db.Model(&model.Embedding{}).Where("entity_type = ? AND entity_id = ?", model.EntityTypeMessage, childUserID).Count(&childEmbCount)
	if childConvCount != 0 || childMsgCount != 0 || childEmbCount != 0 {
		t.Fatalf("child should be purged: conv=%d msg=%d emb=%d", childConvCount, childMsgCount, childEmbCount)
	}
	var srcConv model.Conversation
	if err := db.First(&srcConv, "id = ?", "fr-src").Error; err != nil {
		t.Fatalf("source conversation missing: %v", err)
	}
	var srcMsg model.Message
	if err := db.First(&srcMsg, "id = ?", "fr-u1").Error; err != nil || srcMsg.Status != model.MsgStatusNormal {
		t.Fatalf("source message changed: %+v err=%v", srcMsg, err)
	}
	var srcEmbCount int64
	db.Model(&model.Embedding{}).Where("entity_type = ? AND entity_id = ?", model.EntityTypeMessage, "fr-u1").Count(&srcEmbCount)
	if srcEmbCount != 1 {
		t.Fatalf("source embedding should remain: %d", srcEmbCount)
	}
	// 子会话硬删后，源不再有 fork 子会话，允许切无痕。
	if err := d.convRepo.UpdateEphemeral(ctx, "fr-src", true); err != nil {
		t.Fatalf("source should become ephemeral after child purge: %v", err)
	}
}
