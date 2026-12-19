package agent

import (
	"context"
	"path/filepath"

	"encoding/json"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"testing"
	"time"

	"xhan-helper/internal/agent/ctxflow"
	"xhan-helper/internal/agent/retrieval"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

func TestMsgExtraSettersGetters(t *testing.T) {
	msg := &model.Message{ID: "msg00001"}
	SetWindowSize(msg, 6)
	SetUsage(msg, &llm.Usage{PromptTokens: 10, CompletionTokens: 5})
	SetSessionStart(msg, "msg00000")
	SetNoMerge(msg)
	if GetWindowSize(msg) != 6 {
		t.Errorf("WindowSize = %d", GetWindowSize(msg))
	}
	if GetSessionStart(msg) != "msg00000" {
		t.Errorf("SessionStart = %q", GetSessionStart(msg))
	}
	if !GetNoMerge(msg) {
		t.Error("NoMerge should be true")
	}
	var extra MsgExtra
	if err := json.Unmarshal([]byte(*msg.Extra), &extra); err != nil || extra.Usage == nil || extra.Usage.PromptTokens != 10 {
		t.Fatalf("extra not merged: %+v %v", extra, err)
	}

	// 已有 extra 再合并，不能丢字段。
	SetWindowSize(msg, 9)
	if GetWindowSize(msg) != 9 || !GetNoMerge(msg) {
		t.Errorf("merge lost existing fields: %s", *msg.Extra)
	}

	// 坏 JSON：getter 返回零值；setter 拒绝覆盖（避免静默清空 unknown/旧字段）。
	bad := "not-json"
	msg.Extra = &bad
	if GetWindowSize(msg) != 0 || GetSessionStart(msg) != "" || GetNoMerge(msg) {
		t.Error("bad extra should read as zero values")
	}
	SetNoMerge(msg)
	if *msg.Extra != bad {
		t.Errorf("setter must not silently overwrite corrupt extra: %q", *msg.Extra)
	}

	// nil extra getters。
	empty := &model.Message{ID: "msg00002"}
	if GetWindowSize(empty) != 0 || GetSessionStart(empty) != "" || GetNoMerge(empty) {
		t.Error("nil extra should read as zero values")
	}
}

func TestImageIDsRoundTrip(t *testing.T) {
	msg := &model.Message{ID: "msg00001"}
	SetImageIDs(msg, nil)
	if msg.ImageIDs != nil {
		t.Fatal("empty list must not write ImageIDs")
	}
	SetImageIDs(msg, []string{"img-1", "img-2"})
	got := GetImageIDs(msg)
	if len(got) != 2 || got[0] != "img-1" || got[1] != "img-2" {
		t.Fatalf("unexpected ids: %v", got)
	}
	bad := "not-json"
	msg.ImageIDs = &bad
	if GetImageIDs(msg) != nil {
		t.Fatal("bad JSON should return nil")
	}
	empty := ""
	msg.ImageIDs = &empty
	if GetImageIDs(msg) != nil {
		t.Fatal("empty string should return nil")
	}
	if GetImageIDs(&model.Message{}) != nil {
		t.Fatal("nil ImageIDs should return nil")
	}
}

func TestEventAssemblerHelpers(t *testing.T) {
	if !lastMemoryTime(&model.Event{}).IsZero() {
		t.Fatal("nil LastMemoryAt should yield zero time")
	}
	ts := time.Now()
	if got := lastMemoryTime(&model.Event{LastMemoryAt: &ts}); !got.Equal(ts) {
		t.Fatalf("lastMemoryTime = %v", got)
	}
	if recentAttr(true) != ` recent="true"` || recentAttr(false) != "" {
		t.Fatal("recentAttr output drifted")
	}

	// loadVectors：空输入、nil 向量、坏向量、repo 错误。
	a, db := setupEventAssembler(t, &fakeEmbedder{}, 0.88)
	if got, err := a.loadVectors(context.Background(), nil); err != nil || len(got) != 0 {
		t.Fatalf("empty ids: %+v %v", got, err)
	}
	bad := "bad"
	id := "mem00001"
	if err := db.Create(&model.Embedding{
		ID: "e1", EntityType: model.EntityTypeMemory, EntityID: id, UserID: "u1", Embedding: nil,
	}).Error; err != nil {
		t.Fatalf("seed nil embedding: %v", err)
	}
	if err := db.Create(&model.Embedding{
		ID: "e2", EntityType: model.EntityTypeMemory, EntityID: "mem00002", UserID: "u1", Embedding: &bad,
	}).Error; err != nil {
		t.Fatalf("seed bad embedding: %v", err)
	}
	got, err := a.loadVectors(context.Background(), []string{id, "mem00002"})
	if err != nil || len(got) != 0 {
		t.Fatalf("nil/bad vectors should be skipped: %+v %v", got, err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("underlying db: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, err := a.loadVectors(context.Background(), []string{id}); err == nil {
		t.Fatal("repo error must surface")
	}
}

func TestOrchestratorIdsAndSearchOptions(t *testing.T) {
	if traceFromResult(nil) != nil {
		t.Fatal("nil result should yield nil trace")
	}
	trace := &ctxflow.RetrieveTrace{}
	if traceFromResult(&ctxflow.RetrieveResult{Trace: trace}) != trace {
		t.Fatal("trace should be returned as-is")
	}
	if idsByTypeFromResult(nil) != nil {
		t.Fatal("nil result should yield nil ids")
	}
	ids := idsByTypeFromResult(&ctxflow.RetrieveResult{Packets: map[string][]retrieval.ContextPacket{
		ctxflow.TypeMemory: {{ID: "m1"}, {ID: "m2"}},
		ctxflow.TypeNote:   {{ID: "n1"}},
	}})
	if len(ids[ctxflow.TypeMemory]) != 2 || len(ids[ctxflow.TypeNote]) != 1 {
		t.Fatalf("unexpected ids: %+v", ids)
	}

	req := &RunRequest{
		ConversationID: "c1", UserID: "u1", UserMessageContent: "hi",
		Messages: []llm.Message{{ID: "msg1"}, {ID: ""}, {ID: "msg2"}},
		Memory:   retrieval.SourceConfig{Threshold: 0.6, Limit: 3},
	}
	opts := mkSearchOptions(req, []float64{1, 0})
	if opts.UserID != "u1" || opts.ConversationID != "c1" || len(opts.ExcludeMsgIDs) != 2 ||
		!opts.ExcludeMsgIDs["msg1"] || !opts.ExcludeMsgIDs["msg2"] {
		t.Fatalf("unexpected search options: %+v", opts)
	}
	if opts.Memory.Limit != 3 || opts.Embedding[0] != 1 {
		t.Fatalf("source config/embedding not copied: %+v", opts)
	}
}

func TestProfileConsolidatorPanicsOnMissingDeps(t *testing.T) {
	base := func() *ProfileConsolidatorConfig {
		db, err := gormOpenTestDB(t)
		if err != nil {
			t.Fatalf("db: %v", err)
		}
		return &ProfileConsolidatorConfig{
			Client: &syncMockLLM{}, FactRepo: service.NewUserProfileFactRepo(db),
			EventRepo: service.NewEventRepo(db), MemRepo: service.NewUserMemoryRepo(db),
			ConvRepo: service.NewConversationRepo(db), UserRepo: service.NewUserRepo(db, 60, 8),
			StateRepo: service.NewProfileRewriteStateRepo(db),
		}
	}
	cases := map[string]func(*ProfileConsolidatorConfig){
		"client": func(c *ProfileConsolidatorConfig) { c.Client = nil },
		"fact":   func(c *ProfileConsolidatorConfig) { c.FactRepo = nil },
		"event":  func(c *ProfileConsolidatorConfig) { c.EventRepo = nil },
		"mem":    func(c *ProfileConsolidatorConfig) { c.MemRepo = nil },
		"conv":   func(c *ProfileConsolidatorConfig) { c.ConvRepo = nil },
		"user":   func(c *ProfileConsolidatorConfig) { c.UserRepo = nil },
		"state":  func(c *ProfileConsolidatorConfig) { c.StateRepo = nil },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := base()
			mutate(cfg)
			defer func() {
				if recover() == nil {
					t.Fatal("missing dependency must panic")
				}
			}()
			NewProfileConsolidator(cfg)
		})
	}
}

func gormOpenTestDB(t *testing.T) (*gorm.DB, error) {
	t.Helper()
	return gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "misc.db")), &gorm.Config{})
}
