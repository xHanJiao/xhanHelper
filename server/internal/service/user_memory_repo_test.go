package service

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/model"
)

// TestMemoryTopics 覆盖记忆词云依赖的两件事：按 topic 过滤、topic 聚合。
func TestMemoryTopics(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open in-memory db: %v", err)
	}
	if err := db.AutoMigrate(&model.UserMemory{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	repo := NewUserMemoryRepo(db)
	ctx := context.Background()

	seed := []struct{ topic, value string }{
		{"Go", "go 1"}, {"Go", "go 2"}, {"Go", "go 3"},
		{"Python", "py 1"}, {"Python", "py 2"},
		{"", "no topic"},
	}
	for _, s := range seed {
		m := &model.UserMemory{
			ID:          uuid.New().String(),
			UserID:      "u1",
			MemoryKey:   s.topic,
			ContentHash: uuid.New().String(),
			MemoryValue: s.value,
			Topic:       s.topic,
		}
		if err := repo.Create(ctx, m); err != nil {
			t.Fatalf("create: %v", err)
		}
	}

	// 1) 按 topic 过滤：只返回该 topic 的记忆
	list, total, err := repo.ListByUser(ctx, "u1", "", "", "Go", 50, 0)
	if err != nil {
		t.Fatalf("list by topic: %v", err)
	}
	if total != 3 || len(list) != 3 {
		t.Fatalf("topic filter got total=%d len=%d, want 3/3", total, len(list))
	}
	for _, m := range list {
		if m.Topic != "Go" {
			t.Fatalf("unexpected topic %q", m.Topic)
		}
	}

	// 2) topic 聚合：按 count 倒序、排除空 topic
	topics, err := repo.DistinctTopics(ctx, "u1")
	if err != nil {
		t.Fatalf("distinct topics: %v", err)
	}
	if len(topics) != 2 {
		t.Fatalf("distinct topics len=%d, want 2 (%+v)", len(topics), topics)
	}
	if topics[0].Topic != "Go" || topics[0].Count != 3 {
		t.Fatalf("topics[0]=%+v, want {Go 3}", topics[0])
	}
	if topics[1].Topic != "Python" || topics[1].Count != 2 {
		t.Fatalf("topics[1]=%+v, want {Python 2}", topics[1])
	}
}

// TestSetMemoryRating 覆盖卡片反馈：数值落库 + 取消 + 跨用户不越权 + 空 id 拒绝。
func TestSetMemoryRating(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open in-memory db: %v", err)
	}
	if err := db.AutoMigrate(&model.UserMemory{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	repo := NewUserMemoryRepo(db)
	ctx := context.Background()

	m := &model.UserMemory{
		ID:          uuid.New().String(),
		UserID:      "u1",
		MemoryKey:   "t",
		ContentHash: uuid.New().String(),
		MemoryValue: "v",
		Topic:       "t",
	}
	if err := repo.Create(ctx, m); err != nil {
		t.Fatalf("create: %v", err)
	}

	rating := func() int {
		got, err := repo.FindByID(ctx, "u1", m.ID)
		if err != nil {
			t.Fatalf("find: %v", err)
		}
		return got.Rating
	}

	if err := repo.SetRating(ctx, "u1", m.ID, 1); err != nil {
		t.Fatalf("set 1: %v", err)
	}
	if r := rating(); r != 1 {
		t.Fatalf("rating=%d, want 1", r)
	}

	if err := repo.SetRating(ctx, "u1", m.ID, 0); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if r := rating(); r != 0 {
		t.Fatalf("after cancel rating=%d, want 0", r)
	}

	// 跨用户：别人的 userID 改不动（no-op，不报错）
	if err := repo.SetRating(ctx, "u2", m.ID, -1); err != nil {
		t.Fatalf("cross-user set: %v", err)
	}
	if r := rating(); r != 0 {
		t.Fatalf("cross-user leaked, rating=%d, want 0", r)
	}

	if err := repo.SetRating(ctx, "u1", "", 1); err == nil {
		t.Fatal("empty id should error")
	}
}

// Update 传 nil facts 必须是「显式覆盖成 NULL」，不是「跳过不更新」。
// facts 的语义已改为整体覆盖（见 docs/design/memory-facts-verbatim），这条是那个语义在 DB 层的落地证明：
// 一次日期更正就应把这条记忆的旧出处清掉，而不是留在库里和新的并列。
func TestUserMemoryRepo_UpdateOverwritesFacts(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open in-memory db: %v", err)
	}
	if err := db.AutoMigrate(&model.UserMemory{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	repo := NewUserMemoryRepo(db)
	ctx := context.Background()

	facts := `["我本来的节奏是11.25离开北京"]`
	m := &model.UserMemory{
		ID: uuid.New().String(), UserID: "u1", MemoryKey: "职业规划",
		ContentHash: uuid.New().String(), MemoryValue: "计划 11.25 离京", Topic: "职业规划", Facts: &facts,
	}
	if err := repo.Create(ctx, m); err != nil {
		t.Fatalf("create: %v", err)
	}

	if err := repo.Update(ctx, m.ID, "职业规划", "计划 11.11 离京", nil); err != nil {
		t.Fatalf("update: %v", err)
	}
	got, err := repo.FindByID(ctx, "u1", m.ID)
	if err != nil {
		t.Fatalf("find: %v", err)
	}
	if got.MemoryValue != "计划 11.11 离京" {
		t.Errorf("summary should be overwritten, got %q", got.MemoryValue)
	}
	if got.Facts != nil {
		t.Errorf("nil facts must be written as NULL (覆盖), got %q", *got.Facts)
	}
}

func TestListUpdatedSince(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open in-memory db: %v", err)
	}
	if err := db.AutoMigrate(&model.UserMemory{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	repo := NewUserMemoryRepo(db)
	ctx := context.Background()

	now := time.Now()
	for _, id := range []string{"old", "edge", "new"} {
		m := &model.UserMemory{
			ID: id, UserID: "u1", MemoryKey: "k",
			ContentHash: uuid.New().String(), MemoryValue: id,
		}
		if err := repo.Create(ctx, m); err != nil {
			t.Fatalf("create %s: %v", id, err)
		}
	}
	setAt := func(id string, at time.Time) {
		if err := db.Model(&model.UserMemory{ID: id}).UpdateColumn("updated_at", at).Error; err != nil {
			t.Fatalf("set updated_at %s: %v", id, err)
		}
	}
	setAt("old", now.Add(-2*time.Hour))
	setAt("edge", now)
	setAt("new", now.Add(time.Hour))

	list, err := repo.ListUpdatedSince(ctx, "u1", now)
	if err != nil {
		t.Fatalf("list updated since: %v", err)
	}
	if len(list) != 2 || list[0].ID != "edge" || list[1].ID != "new" {
		t.Fatalf("expected [edge new] (>= boundary, ASC), got %+v", list)
	}
	// 别的用户不可见
	if other, err := repo.ListUpdatedSince(ctx, "u2", now); err != nil || len(other) != 0 {
		t.Fatalf("cross-user leak: %v %v", other, err)
	}
}

func TestListByUserForDiscoverStablePaginationAndEphemeralExclusion(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.UserMemory{}, &model.Conversation{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	repo := NewUserMemoryRepo(db)
	ctx := context.Background()
	same := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	for _, id := range []string{"m1", "m2", "m3", "m4", "m5"} {
		if err := repo.Create(ctx, &model.UserMemory{
			ID: id, UserID: "u1", MemoryKey: "k", ContentHash: id, MemoryValue: id, CreatedAt: same,
		}); err != nil {
			t.Fatalf("create %s: %v", id, err)
		}
	}
	eph := "cEph"
	if err := db.Create(&model.Conversation{ID: eph, UserID: "u1", Title: "e", IsEphemeral: true}).Error; err != nil {
		t.Fatalf("create ephemeral conversation: %v", err)
	}
	if err := repo.Create(ctx, &model.UserMemory{
		ID: "mEph", UserID: "u1", MemoryKey: "k", ContentHash: "mEph", MemoryValue: "secret", SourceConvID: &eph, CreatedAt: same,
	}); err != nil {
		t.Fatalf("create ephemeral memory: %v", err)
	}

	var got []string
	for offset := 0; ; offset += 2 {
		page, total, err := repo.ListByUserForDiscover(ctx, "u1", 2, offset)
		if err != nil {
			t.Fatalf("page offset=%d: %v", offset, err)
		}
		if total != 5 {
			t.Fatalf("total=%d, want 5 (ephemeral excluded)", total)
		}
		if len(page) == 0 {
			break
		}
		for _, m := range page {
			if m.ID == "mEph" {
				t.Fatal("ephemeral memory leaked")
			}
			got = append(got, m.ID)
		}
	}
	want := []string{"m5", "m4", "m3", "m2", "m1"}
	if len(got) != len(want) {
		t.Fatalf("paged ids = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("paged ids = %v, want %v", got, want)
		}
	}
}
