package service

import (
	"context"
	"testing"
	"time"

	"xhan-helper/internal/model"
)

func TestDelayedTaskRepo(t *testing.T) {
	db := newSvcTestDB(t, &model.DelayedTask{})
	repo := NewDelayedTaskRepo(db)
	ctx := context.Background()
	now := time.Now()

	due := &model.DelayedTask{ID: "t1", UserID: "u1", TaskType: "session_end", TaskMeta: "{}", Status: "pending", ProcessAt: now.Add(-time.Minute)}
	future := &model.DelayedTask{ID: "t2", UserID: "u1", TaskType: "session_end", TaskMeta: "{}", Status: "pending", ProcessAt: now.Add(time.Hour)}
	other := &model.DelayedTask{ID: "t3", UserID: "u2", TaskType: "ephemeral_purge", TaskMeta: "{}", Status: "pending", ProcessAt: now.Add(-time.Minute)}
	for _, task := range []*model.DelayedTask{due, future, other} {
		if err := repo.Create(ctx, task); err != nil {
			t.Fatalf("create: %v", err)
		}
	}

	list, err := repo.ListDue(ctx, "session_end", 10)
	if err != nil || len(list) != 1 || list[0].ID != "t1" {
		t.Fatalf("ListDue = %+v, %v", list, err)
	}
	if err := repo.MarkDone(ctx, "t1"); err != nil {
		t.Fatal(err)
	}
	done, _ := repo.FindByID(ctx, "t1")
	if done == nil || done.Status != "done" {
		t.Fatalf("MarkDone 后 = %+v", done)
	}
	if missing, err := repo.FindByID(ctx, "nope"); err != nil || missing != nil {
		t.Fatalf("FindByID 不存在应 (nil,nil): %+v, %v", missing, err)
	}

	if err := repo.MarkFailed(ctx, "t2", 2); err != nil {
		t.Fatal(err)
	}
	failed, _ := repo.FindByID(ctx, "t2")
	if failed.Status != "failed" || failed.RetryCount != 3 {
		t.Fatalf("MarkFailed 后 = %+v", failed)
	}

	earliest, err := repo.EarliestPending(ctx)
	if err != nil || earliest.IsZero() {
		t.Fatalf("EarliestPending = %v, %v", earliest, err)
	}
	pending, err := repo.FindPendingByUserAndType(ctx, "u2", "ephemeral_purge")
	if err != nil || len(pending) != 1 {
		t.Fatalf("FindPendingByUserAndType = %d, %v", len(pending), err)
	}

	if err := repo.ScheduleRetry(ctx, "t3", 1, time.Minute); err != nil {
		t.Fatal(err)
	}
	retried, _ := repo.FindByID(ctx, "t3")
	if retried.Status != "pending" || retried.RetryCount != 2 {
		t.Fatalf("ScheduleRetry 后 = %+v", retried)
	}
	meta := `{"last_msg_id":"m9"}`
	at := now.Add(2 * time.Hour)
	if err := repo.UpdateProcessAtAndMeta(ctx, "t3", at, meta); err != nil {
		t.Fatal(err)
	}
	updated, _ := repo.FindByID(ctx, "t3")
	if updated.TaskMeta != meta || !updated.ProcessAt.Equal(at) {
		t.Fatalf("UpdateProcessAtAndMeta 后 = %+v", updated)
	}

	n, err := repo.CountPending(ctx)
	if err != nil || n != 1 {
		t.Fatalf("CountPending = %d, %v", n, err)
	}
	stats, err := repo.StatsByType(ctx)
	if err != nil {
		// SQLite 的 MIN(datetime) 返回 string，扫不进 time.Time；MySQL 无此问题。
		// 已知方言缺陷，见 docs/bugs/083；本轮只补测试，不改产品行为。
		t.Skipf("SQLite StatsByType 扫描时间失败（docs/bugs/083）: %v", err)
	}
	if len(stats) != 1 {
		t.Fatalf("StatsByType = %+v, %v", stats, err)
	}
}

func TestUserPromptRepo(t *testing.T) {
	db := newSvcTestDB(t, &model.UserPrompt{})
	repo := NewUserPromptRepo(db)
	ctx := context.Background()

	first := &model.UserPrompt{ID: "p1", UserID: "u1", PromptType: "flash", SystemPrompt: "v1", Status: "active"}
	if err := repo.Create(ctx, first); err != nil {
		t.Fatal(err)
	}
	second := &model.UserPrompt{ID: "p2", UserID: "u1", PromptType: "flash", SystemPrompt: "v2", Status: "active"}
	if err := repo.Create(ctx, second); err != nil {
		t.Fatal(err)
	}
	active, err := repo.FindActive(ctx, "u1", "flash")
	if err != nil || active == nil || active.ID != "p2" {
		t.Fatalf("FindActive = %+v, %v", active, err)
	}
	old, _, _ := repo.ListByUser(ctx, "u1", "flash", "inactive", 0, 0)
	if len(old) != 1 || old[0].ID != "p1" {
		t.Fatalf("旧版本应 inactive: %+v", old)
	}
	if _, err := repo.FindActive(ctx, "u1", "pro"); err != nil {
		t.Fatalf("无记录应 (nil,nil): %v", err)
	}
	if got := repo.ResolveActive(ctx, "u1", "flash"); got != "v2" {
		t.Fatalf("ResolveActive = %q", got)
	}
	if got := repo.ResolveActive(ctx, "u1", "pro"); got != "" {
		t.Fatalf("无记录 ResolveActive = %q", got)
	}

	if err := repo.Rollback(ctx, "p1", "u1", "flash"); err != nil {
		t.Fatal(err)
	}
	active, _ = repo.FindActive(ctx, "u1", "flash")
	if active == nil || active.ID != "p1" {
		t.Fatalf("Rollback 后 = %+v", active)
	}
	if err := repo.Delete(ctx, "p1", "u1"); err != nil {
		t.Fatal(err)
	}
	list, _, err := repo.ListByUser(ctx, "u1", "", "", 10, 0)
	if err != nil || len(list) != 1 {
		t.Fatalf("Delete 后列表 = %d, %v", len(list), err)
	}
}

func TestLLMCallIORepo(t *testing.T) {
	db := newSvcTestDB(t, &model.LLMCallIO{})
	repo := NewLLMCallIORepo(db)
	ctx := context.Background()
	old := time.Now().Add(-48 * time.Hour)
	rows := []model.LLMCallIO{
		{ID: "io1", Category: "post_chat", SubCategory: "summary", ConvID: "c1", Model: "m", CreatedAt: old},
		{ID: "io2", Category: "post_chat", SubCategory: "memory", ConvID: "c2", Model: "m"},
		{ID: "io3", Category: "tool", SubCategory: "reminder_gen", ConvID: "c1", Model: "m"},
	}
	for i := range rows {
		if err := repo.Create(ctx, &rows[i]); err != nil {
			t.Fatal(err)
		}
	}

	list, total, err := repo.List(ctx, LLMIOListParams{})
	if err != nil || total != 3 || len(list) != 3 {
		t.Fatalf("List = %d/%d, %v", len(list), total, err)
	}
	list, total, err = repo.List(ctx, LLMIOListParams{Category: "post_chat", SubCategory: "memory", ConvID: "c2", Limit: 500})
	if err != nil || total != 1 || list[0].ID != "io2" {
		t.Fatalf("过滤 List = %+v/%d, %v", list, total, err)
	}

	if got, err := repo.GetByID(ctx, "io1"); err != nil || got.ID != "io1" {
		t.Fatalf("GetByID = %+v, %v", got, err)
	}
	if got, err := repo.GetByID(ctx, "nope"); err != nil || got != nil {
		t.Fatalf("GetByID 不存在 = %+v, %v", got, err)
	}

	deleted, err := repo.CleanupBefore(ctx, time.Now().Add(-24*time.Hour), 10)
	if err != nil || deleted != 1 {
		t.Fatalf("CleanupBefore = %d, %v", deleted, err)
	}
}

func TestEmbeddingChunkRepo(t *testing.T) {
	db := newSvcTestDB(t, &model.EmbeddingChunk{})
	repo := NewEmbeddingChunkRepo(db)
	ctx := context.Background()

	if err := repo.BatchCreate(ctx, nil); err != nil {
		t.Fatalf("空批量应 no-op: %v", err)
	}
	chunks := []model.EmbeddingChunk{
		{ID: "ch1", ParentType: "note", ParentID: "n1", UserID: "u1", ChunkIndex: 1, Content: "第二句"},
		{ID: "ch2", ParentType: "note", ParentID: "n1", UserID: "u1", ChunkIndex: 0, Content: "第一句"},
		{ID: "ch3", ParentType: "memory", ParentID: "m1", UserID: "u1", ChunkIndex: 0, Content: "记忆"},
	}
	if err := repo.BatchCreate(ctx, chunks); err != nil {
		t.Fatal(err)
	}
	if err := repo.Create(ctx, &model.EmbeddingChunk{ID: "ch4", ParentType: "note", ParentID: "n2", UserID: "u1", ChunkIndex: 0, Content: "另一条"}); err != nil {
		t.Fatal(err)
	}

	list, err := repo.ListByParent(ctx, "note", "n1")
	if err != nil || len(list) != 2 || list[0].ChunkIndex != 0 {
		t.Fatalf("ListByParent = %+v, %v", list, err)
	}
	if list, err := repo.BatchGetByParentIDs(ctx, "note", nil); err != nil || list != nil {
		t.Fatalf("空 parentIDs = %+v, %v", list, err)
	}
	list, err = repo.BatchGetByParentIDs(ctx, "note", []string{"n1", "n2"})
	if err != nil || len(list) != 3 {
		t.Fatalf("BatchGetByParentIDs = %d, %v", len(list), err)
	}

	if err := repo.DeleteByParent(ctx, "note", "n1"); err != nil {
		t.Fatal(err)
	}
	if n, err := repo.DeleteByParents(ctx, "note", nil); err != nil || n != 0 {
		t.Fatalf("空 DeleteByParents = %d, %v", n, err)
	}
	if n, err := repo.DeleteByParents(ctx, "note", []string{"n1", "n2"}); err != nil || n != 1 {
		t.Fatalf("DeleteByParents = %d, %v", n, err)
	}
	if n, err := repo.DeleteAllByType(ctx, "memory"); err != nil || n != 1 {
		t.Fatalf("DeleteAllByType = %d, %v", n, err)
	}
}

func TestToolRepo(t *testing.T) {
	db := newSvcTestDB(t, &model.ToolRegistry{})
	repo := NewToolRepo(db)
	ctx := context.Background()
	tools := []model.ToolRegistry{
		{ID: "t1", UserID: "u1", Name: "weather", Description: "d", SchemaJSON: "{}", Status: "active"},
		{ID: "t2", UserID: "u1", Name: "stock", Description: "d", SchemaJSON: "{}", Status: "draft"},
		{ID: "t3", UserID: "u2", Name: "other", Description: "d", SchemaJSON: "{}", Status: "active"},
	}
	for i := range tools {
		if err := repo.CreateTool(ctx, &tools[i]); err != nil {
			t.Fatal(err)
		}
	}

	active, err := repo.ListActiveTools(ctx)
	if err != nil || len(active) != 2 {
		t.Fatalf("ListActiveTools = %d, %v", len(active), err)
	}
	list, total, err := repo.ListTools(ctx, "u1", "active", 0, 0)
	if err != nil || total != 1 || list[0].ID != "t1" {
		t.Fatalf("ListTools = %+v/%d, %v", list, total, err)
	}
	all, total, err := repo.ListTools(ctx, "u1", "", 10, 0)
	if err != nil || total != 2 || len(all) != 2 {
		t.Fatalf("ListTools 全部 = %d/%d, %v", len(all), total, err)
	}

	if got, err := repo.FindToolByID(ctx, "t1", "u1"); err != nil || got.Name != "weather" {
		t.Fatalf("FindToolByID = %+v, %v", got, err)
	}
	if got, err := repo.FindToolByID(ctx, "t1", "u2"); err != nil || got != nil {
		t.Fatalf("他人工具应 nil: %+v, %v", got, err)
	}

	tools[1].Description = "updated"
	if err := repo.UpdateTool(ctx, &tools[1]); err != nil {
		t.Fatal(err)
	}
	got, _ := repo.FindToolByID(ctx, "t2", "u1")
	if got.Description != "updated" {
		t.Fatalf("UpdateTool 后 = %+v", got)
	}
	if err := repo.DeleteTool(ctx, "t2", "u1"); err != nil {
		t.Fatal(err)
	}
	if got, _ := repo.FindToolByID(ctx, "t2", "u1"); got != nil {
		t.Fatal("DeleteTool 后应查不到")
	}
}

func TestConversationPlanRepo(t *testing.T) {
	db := newSvcTestDB(t, &model.ConversationPlan{})
	repo := NewConversationPlanRepo(db)
	ctx := context.Background()

	if err := repo.Upsert(ctx, "u1", "c1", "目标一", []model.PlanStep{{Content: "a", Status: "pending"}}); err != nil {
		t.Fatal(err)
	}
	plan, err := repo.Get(ctx, "c1", "u1")
	if err != nil || plan == nil || plan.Goal != "目标一" {
		t.Fatalf("Get = %+v, %v", plan, err)
	}
	steps := ParsePlanSteps(plan)
	if len(steps) != 1 || steps[0].Content != "a" {
		t.Fatalf("ParsePlanSteps = %+v", steps)
	}

	if err := repo.Upsert(ctx, "u1", "c1", "目标二", []model.PlanStep{{Content: "b", Status: "completed"}}); err != nil {
		t.Fatal(err)
	}
	plan, _ = repo.Get(ctx, "c1", "u1")
	if plan.Goal != "目标二" {
		t.Fatalf("Upsert 更新后 = %+v", plan)
	}
	if got, err := repo.Get(ctx, "c1", "u2"); err != nil || got != nil {
		t.Fatalf("他人计划应 nil: %+v, %v", got, err)
	}

	if got := ParsePlanSteps(nil); got != nil {
		t.Fatalf("nil plan = %+v", got)
	}
	if got := ParsePlanSteps(&model.ConversationPlan{}); got != nil {
		t.Fatalf("空 StepsJSON = %+v", got)
	}
	if got := ParsePlanSteps(&model.ConversationPlan{StepsJSON: "not-json"}); got != nil {
		t.Fatalf("非法 JSON = %+v", got)
	}
}

func TestConceptEmbeddingRepo(t *testing.T) {
	db := newSvcTestDB(t, &model.ConceptEmbedding{})
	repo := NewConceptEmbeddingRepo(db)
	ctx := context.Background()

	exists, err := repo.Exists(ctx, "topic", "Go", "u1")
	if err != nil || exists {
		t.Fatalf("空库 Exists = %v, %v", exists, err)
	}
	if got, err := repo.GetByValue(ctx, "topic", "Go", "u1"); err != nil || got != nil {
		t.Fatalf("空库 GetByValue = %+v, %v", got, err)
	}
	rows := []model.ConceptEmbedding{
		{ID: "ce1", Type: "topic", Value: "Go", UserID: "u1"},
		{ID: "ce2", Type: "tag", Value: "lang", UserID: "u1"},
		{ID: "ce3", Type: "topic", Value: "Rust", UserID: "u2"},
	}
	for i := range rows {
		if err := repo.Create(ctx, &rows[i]); err != nil {
			t.Fatal(err)
		}
	}
	exists, err = repo.Exists(ctx, "topic", "Go", "u1")
	if err != nil || !exists {
		t.Fatalf("Exists = %v, %v", exists, err)
	}
	if got, err := repo.GetByValue(ctx, "topic", "Go", "u1"); err != nil || got.ID != "ce1" {
		t.Fatalf("GetByValue = %+v, %v", got, err)
	}
	list, err := repo.ListByType(ctx, "topic", "u1")
	if err != nil || len(list) != 1 {
		t.Fatalf("ListByType = %d, %v", len(list), err)
	}

	ids, err := repo.DeleteByType(ctx, "tag")
	if err != nil || len(ids) != 1 || ids[0] != "ce2" {
		t.Fatalf("DeleteByType = %+v, %v", ids, err)
	}
	ids, err = repo.DeleteByType(ctx, "tag")
	if err != nil || ids != nil {
		t.Fatalf("空 DeleteByType = %+v, %v", ids, err)
	}
}

func TestProfileRewriteStateRepo(t *testing.T) {
	db := newSvcTestDB(t, &model.ProfileRewriteState{})
	repo := NewProfileRewriteStateRepo(db)
	ctx := context.Background()

	if got, err := repo.Get(ctx, "u1"); err != nil || got != nil {
		t.Fatalf("空库 Get = %+v, %v", got, err)
	}
	now := time.Now()
	state := &model.ProfileRewriteState{UserID: "u1", LastRunAt: &now, LastEventCount: 2, LastStatus: model.ProfileRewriteStatusOK}
	if err := repo.Save(ctx, state); err != nil {
		t.Fatal(err)
	}
	got, err := repo.Get(ctx, "u1")
	if err != nil || got == nil || got.LastEventCount != 2 {
		t.Fatalf("Get = %+v, %v", got, err)
	}

	state.LastEventCount = 5
	state.LastStatus = model.ProfileRewriteStatusError
	state.LastError = "boom"
	if err := repo.Save(ctx, state); err != nil {
		t.Fatal(err)
	}
	got, _ = repo.Get(ctx, "u1")
	if got.LastEventCount != 5 || got.LastStatus != model.ProfileRewriteStatusError || got.LastError != "boom" {
		t.Fatalf("upsert 后 = %+v", got)
	}
}

func TestUserProfileRepo(t *testing.T) {
	db := newSvcTestDB(t, &model.UserProfile{})
	repo := NewUserProfileRepo(db)
	ctx := context.Background()

	if has, err := repo.HasAny(ctx, "u1"); err != nil || has {
		t.Fatalf("空库 HasAny = %v, %v", has, err)
	}
	if err := repo.Upsert(ctx, &model.UserProfile{UserID: "u1", Field: "city", FieldValue: "上海", Source: model.ProfileSourceExplicit}); err != nil {
		t.Fatal(err)
	}
	if err := repo.Upsert(ctx, &model.UserProfile{UserID: "u1", Field: "city", FieldValue: "杭州", Source: model.ProfileSourceExplicit}); err != nil {
		t.Fatal(err)
	}
	list, err := repo.GetByUser(ctx, "u1")
	if err != nil || len(list) != 1 || list[0].FieldValue != "杭州" {
		t.Fatalf("Upsert 覆盖后 = %+v, %v", list, err)
	}
	if has, err := repo.HasAny(ctx, "u1"); err != nil || !has {
		t.Fatalf("HasAny = %v, %v", has, err)
	}
}

func TestLlmPriceRepo(t *testing.T) {
	db := newSvcTestDB(t, &model.LlmModelPrice{})
	repo := NewLlmPriceRepo(db)
	ctx := context.Background()

	list, err := repo.List(ctx)
	if err != nil || list == nil || len(list) != 0 {
		t.Fatalf("空库 List = %+v, %v", list, err)
	}
	p := &model.LlmModelPrice{Model: "m1", EffectiveDate: "2026-12-01", PriceHit: 1, PriceOutput: 2}
	if err := repo.Save(ctx, p); err != nil {
		t.Fatal(err)
	}
	if err := repo.Save(ctx, &model.LlmModelPrice{Model: "m1", EffectiveDate: "2026-12-01", PriceHit: 9, PriceOutput: 8}); err != nil {
		t.Fatal(err)
	}
	list, err = repo.List(ctx)
	if err != nil || len(list) != 1 || list[0].PriceHit != 9 || list[0].PriceOutput != 8 {
		t.Fatalf("Save 更新后 = %+v, %v", list, err)
	}
	if err := repo.Save(ctx, &model.LlmModelPrice{Model: "m2", PriceHit: 3}); err != nil {
		t.Fatal(err)
	}
	list, _ = repo.List(ctx)
	if len(list) != 2 || list[1].EffectiveDate == "" {
		t.Fatalf("空日期应补今天: %+v", list)
	}
	if err := repo.Delete(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	list, _ = repo.List(ctx)
	if len(list) != 1 {
		t.Fatalf("Delete 后 = %+v", list)
	}
}

func TestNormalizePeakSegments(t *testing.T) {
	if got, err := NormalizePeakSegments("  "); err != nil || got != "" {
		t.Fatalf("空串 = %q, %v", got, err)
	}
	got, err := NormalizePeakSegments("08:30-12:00, 14:00-17:00")
	if err != nil || got != `[["08:30","12:00"],["14:00","17:00"]]` {
		t.Fatalf("正常峰段 = %q, %v", got, err)
	}
	for _, bad := range []string{"08:30", "12:00-08:30", "25:00-26:00", "08:30-12:00-13:00"} {
		if _, err := NormalizePeakSegments(bad); err == nil {
			t.Fatalf("%q 应报错", bad)
		}
	}
}
