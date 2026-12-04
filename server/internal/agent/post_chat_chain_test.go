package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/app"
	"xhan-helper/internal/idgen"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

// 后台流水线链式测试：真实 worker + 真实 repo + SQLite，LLM/embedding 用桩。
// 单测覆盖每个 worker 的零件，这里覆盖「装配到一起之后契约还成立」：
// 摘要落库 → 记忆阶段结束 → 事件拼装把 inline 记忆归到事件。

type chainVectorStore struct{}

func (chainVectorStore) Upsert(string, []float64, map[string]string)               {}
func (chainVectorStore) Search([]float64, int, app.VectorFilter) []app.VectorMatch { return nil }
func (chainVectorStore) GetVector(string) ([]float64, bool)                        { return nil, false }
func (chainVectorStore) Delete(string)                                             {}
func (chainVectorStore) Size() int                                                 { return 0 }

type chainChunkBuilder struct{}

func (chainChunkBuilder) BuildChunks(context.Context, string, string, string, string, map[string]string) (int, error) {
	return 0, nil
}

func TestPostChatChain_SummaryThenEvent(t *testing.T) {
	if err := idgen.Init(1); err != nil {
		t.Fatalf("idgen: %v", err)
	}
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	// :memory: 每个连接是一个独立库；后台 embedding goroutine 会开第二条连接，
	// 不锁成单连接的话第二连接看不到迁移出来的表。
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("db handle: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)

	if err := db.AutoMigrate(
		&model.Message{},
		&model.ConversationSummary{},
		&model.UserMemory{},
		&model.Event{},
		&model.Embedding{},
	); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	msgRepo := service.NewMessageRepo(db)
	summaryRepo := service.NewConversationSummaryRepo(db)
	memRepo := service.NewUserMemoryRepo(db)
	eventRepo := service.NewEventRepo(db)
	embRepo := service.NewEmbeddingRepo(db)

	// 会话：两条消息，最后一条带 session 起点标记。
	now := time.Now()
	msgs := []model.Message{
		{ID: "msg-chain-1", ConversationID: "conv-chain-1", UserID: "user-chain-1", Role: "user", Content: "周末去爬山吗", CreatedAt: now.Add(-6 * time.Minute), Status: model.MsgStatusNormal},
		{ID: "msg-chain-2", ConversationID: "conv-chain-1", UserID: "user-chain-1", Role: "assistant", Content: "可以，周六出发", CreatedAt: now.Add(-5 * time.Minute), Status: model.MsgStatusNormal},
	}
	for i := range msgs {
		if i == len(msgs)-1 {
			SetSessionStart(&msgs[i], msgs[0].ID)
		}
		if err := msgRepo.Create(context.Background(), &msgs[i]); err != nil {
			t.Fatalf("create msg %s: %v", msgs[i].ID, err)
		}
	}

	// 记忆：模拟主循环 record_memory 已写入（memory_auto_extract 全环境关闭）。
	memories := []model.UserMemory{
		{ID: "mem-chain-1", UserID: "user-chain-1", MemoryKey: "爬山", ContentHash: "chain-h1", MemoryValue: "决定周六去爬山", Source: model.MemorySourceInline},
		{ID: "mem-chain-2", UserID: "user-chain-1", MemoryKey: "装备", ContentHash: "chain-h2", MemoryValue: "装备已备齐", Source: model.MemorySourceInline},
	}
	for i := range memories {
		if err := db.Create(&memories[i]).Error; err != nil {
			t.Fatalf("create memory %s: %v", memories[i].ID, err)
		}
	}

	llmMock := &syncMockLLM{responses: []llm.Message{
		{Content: "聊了周末爬山，决定周六出发"},
		{Content: `{"assignments":[],"new_events":[{"name":"周末爬山","summary":"周六出发，装备已备齐","memory_ids":["mem-chain-1","mem-chain-2"]}],"event_updates":[],"merge":[]}`},
	}}

	summaryWorker := NewSummaryWorker(&SummaryWorkerConfig{
		FlashClient:   llmMock,
		SummaryRepo:   summaryRepo,
		Embedder:      &fakeEmbedder{},
		ChunkBuilder:  chainChunkBuilder{},
		EmbeddingRepo: embRepo,
		VectorStore:   chainVectorStore{},
	})
	memoryWorker := NewMemoryWorker(&MemoryWorkerConfig{MemoryAutoExtract: false})
	assembler := NewEventAssembler(&EventAssemblerConfig{
		FlashClient:   llmMock,
		Registry:      noopRegistry(),
		EventRepo:     eventRepo,
		MemRepo:       memRepo,
		EmbeddingRepo: embRepo,
		Embedder:      &fakeEmbedder{},
	})
	group := NewPostChatWorkerGroup([]PostChatWorker{
		summaryWorker,
		memoryWorker,
		NewEventWorker(&EventWorkerConfig{MemRepo: memRepo, Assembler: assembler}),
	}, msgRepo, &fakeEphemeralPurge{})

	if err := group.Process(context.Background(), "conv-chain-1", "user-chain-1", "msg-chain-2"); err != nil {
		t.Fatalf("group process: %v", err)
	}

	// 摘要：落库 + cover 范围正确。
	summary, err := summaryRepo.GetLatest(context.Background(), "conv-chain-1")
	if err != nil || summary == nil {
		t.Fatalf("summary not created: %v", err)
	}
	if !strings.Contains(summary.SummaryText, "周六") {
		t.Errorf("summary text = %q, want contains 周六", summary.SummaryText)
	}
	if summary.CoverFromMsgID != "msg-chain-1" || summary.CoverToMsgID != "msg-chain-2" {
		t.Errorf("summary cover = %s..%s, want msg-chain-1..msg-chain-2", summary.CoverFromMsgID, summary.CoverToMsgID)
	}

	// 事件：拼装产物落库，两条记忆都归到它。
	var events []model.Event
	if err := db.Where("user_id = ?", "user-chain-1").Find(&events).Error; err != nil {
		t.Fatalf("list events: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("event count = %d, want 1", len(events))
	}
	if events[0].Name != "周末爬山" {
		t.Errorf("event name = %q, want 周末爬山", events[0].Name)
	}
	var assigned int64
	if err := db.Model(&model.UserMemory{}).Where("user_id = ? AND event_id = ?", "user-chain-1", events[0].ID).Count(&assigned).Error; err != nil {
		t.Fatalf("count assigned memories: %v", err)
	}
	if assigned != 2 {
		t.Errorf("assigned memories = %d, want 2", assigned)
	}

	// 摘要 + 拼装各一次 LLM 调用；多/少都说明链路上有人没跑或重复跑。
	if llmMock.callCount != 2 {
		t.Errorf("LLM call count = %d, want 2 (summary + event)", llmMock.callCount)
	}
}
