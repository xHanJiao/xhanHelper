package service

import (
	"context"
	"testing"
	"time"

	"xhan-helper/internal/model"
)

func TestConversationSummaryRepo_Queries(t *testing.T) {
	db := newSvcTestDB(t, &model.ConversationSummary{})
	repo := NewConversationSummaryRepo(db)
	ctx := context.Background()
	base := time.Date(2026, 12, 5, 8, 0, 0, 0, time.UTC)
	rows := []model.ConversationSummary{
		{ID: "s1", ConversationID: "c1", UserID: "u1", SummaryText: "讨论 Go 并发", Topics: "Go", Status: "active", CreatedAt: base},
		{ID: "s2", ConversationID: "c1", UserID: "u1", SummaryText: "讨论 Python", Topics: "Python", Status: "active", CreatedAt: base.Add(time.Hour)},
		{ID: "s3", ConversationID: "c2", UserID: "u1", SummaryText: "旧摘要", Topics: "Go", Status: "superseded", CreatedAt: base.Add(2 * time.Hour)},
		{ID: "s4", ConversationID: "c3", UserID: "u2", SummaryText: "别人的摘要", Topics: "Go", Status: "active", CreatedAt: base.Add(3 * time.Hour)},
	}
	for i := range rows {
		if err := repo.Create(ctx, &rows[i]); err != nil {
			t.Fatal(err)
		}
	}

	latest, err := repo.GetLatest(ctx, "c1")
	if err != nil || latest == nil || latest.ID != "s2" {
		t.Fatalf("GetLatest = %+v, %v", latest, err)
	}
	if latest, err := repo.GetLatest(ctx, "nope"); err != nil || latest != nil {
		t.Fatalf("GetLatest 空 = %+v, %v", latest, err)
	}
	if got, err := repo.GetByID(ctx, "s1", "u1"); err != nil || got == nil || got.ID != "s1" {
		t.Fatalf("GetByID = %+v, %v", got, err)
	}
	if got, err := repo.GetByID(ctx, "s1", "u2"); err != nil || got != nil {
		t.Fatalf("GetByID 跨用户 = %+v, %v", got, err)
	}
	if got, err := repo.GetByIDs(ctx, nil); err != nil || got != nil {
		t.Fatalf("空 GetByIDs = %+v, %v", got, err)
	}
	list, err := repo.GetByIDs(ctx, []string{"s1", "s3"})
	if err != nil || len(list) != 2 {
		t.Fatalf("GetByIDs = %d, %v", len(list), err)
	}
	list, err = repo.ListAll(ctx, time.Time{}, 10, 0)
	if err != nil || len(list) != 3 {
		t.Fatalf("ListAll = %d, %v", len(list), err)
	}
	list, err = repo.ListAll(ctx, base.Add(90*time.Minute), 10, 0)
	if err != nil || len(list) != 1 {
		t.Fatalf("ListAll since = %d, %v", len(list), err)
	}
	list, err = repo.SearchByKeyword(ctx, "u1", []string{"Python", "旧"}, 10)
	if err != nil || len(list) != 2 {
		t.Fatalf("SearchByKeyword = %d, %v", len(list), err)
	}
	list, err = repo.SearchByKeyword(ctx, "u1", nil, 10)
	if err != nil || len(list) != 3 {
		t.Fatalf("SearchByKeyword 无关键词 = %d, %v", len(list), err)
	}
	if err := repo.MarkSuperseded(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	got, _ := repo.GetByID(ctx, "s1", "u1")
	if got.Status != "superseded" {
		t.Fatalf("MarkSuperseded 后 = %+v", got)
	}
}

func TestAgentRepo_CRUD(t *testing.T) {
	db := newSvcTestDB(t, &model.Agent{}, &model.Conversation{})
	repo := NewAgentRepo(db)
	ctx := context.Background()
	agent := &model.Agent{ID: "a1", UserID: "u1", Name: "助手", SystemPrompt: "p"}
	if err := repo.Create(ctx, agent); err != nil {
		t.Fatal(err)
	}
	if got, err := repo.FindByID(ctx, "a1", "u1"); err != nil || got == nil || got.Name != "助手" {
		t.Fatalf("FindByID = %+v, %v", got, err)
	}
	if got, err := repo.FindByID(ctx, "a1", "u2"); err != nil || got != nil {
		t.Fatalf("FindByID 跨用户 = %+v, %v", got, err)
	}
	list, err := repo.FindByIDs(ctx, []string{"a1", "nope"})
	if err != nil || len(list) != 1 {
		t.Fatalf("FindByIDs = %+v, %v", list, err)
	}
	if got, err := repo.FindByName(ctx, "助手", "u1"); err != nil || got.ID != "a1" {
		t.Fatalf("FindByName = %+v, %v", got, err)
	}
	if got, err := repo.FindByName(ctx, "不存在", "u1"); err != nil || got != nil {
		t.Fatalf("FindByName 不存在 = %+v, %v", got, err)
	}
	agent.Name = "新助手"
	if err := repo.Update(ctx, agent); err != nil {
		t.Fatal(err)
	}
	got, _ := repo.FindByID(ctx, "a1", "u1")
	if got.Name != "新助手" {
		t.Fatalf("Update 后 = %+v", got)
	}

	convRepo := NewConversationRepo(db, NewConversationRuntime())
	noAgent := &model.Conversation{ID: "c1", UserID: "u1"}
	withAgent := &model.Conversation{ID: "c2", UserID: "u1", AgentID: &agent.ID}
	for _, c := range []*model.Conversation{noAgent, withAgent} {
		if err := convRepo.Create(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := repo.GetActiveAgent(ctx, "u1", "c1"); err != nil || got != nil {
		t.Fatalf("未绑定 = %+v, %v", got, err)
	}
	if got, err := repo.GetActiveAgent(ctx, "u1", "c2"); err != nil || got == nil || !got.Active || got.ID != "a1" {
		t.Fatalf("GetActiveAgent = %+v, %v", got, err)
	}
	if got, err := repo.GetActiveAgent(ctx, "u1", "nope"); err != nil || got != nil {
		t.Fatalf("会话不存在 = %+v, %v", got, err)
	}

	dtos, err := repo.ListByCursorWithActiveSetTop(ctx, "u1", "a1", 0)
	if err != nil || len(dtos) != 0 {
		t.Fatalf("排除 active 后 = %+v, %v", dtos, err)
	}
	dtos, err = repo.ListByCursorWithActiveSetTop(ctx, "u1", "", 0)
	if err != nil || len(dtos) != 1 {
		t.Fatalf("不排除 active = %+v, %v", dtos, err)
	}
	if err := repo.Delete(ctx, "a1", "u1"); err != nil {
		t.Fatal(err)
	}
	if got, _ := repo.FindByID(ctx, "a1", "u1"); got != nil {
		t.Fatal("Delete 后应查不到")
	}
}

func TestBillRepo_Extra(t *testing.T) {
	db := newSvcTestDB(t, &model.Bill{})
	repo := NewBillRepo(db)
	ctx := context.Background()
	bills := []model.Bill{
		{ID: "b1", UserID: "u1", Item: "午餐", Amount: 30, Category1: "餐饮", Category2: "堂食", ConsumeType: "一次性", Date: "2026-12-01", PayType: "现金", Owner: "我", Status: model.BillStatusNormal},
		{ID: "b2", UserID: "u1", Item: "地铁", Amount: 6, Category1: "交通", Category2: "地铁", ConsumeType: "一次性", Date: "2026-12-02", PayType: "现金", Owner: "我", Status: model.BillStatusNormal},
		{ID: "b3", UserID: "u2", Item: "别人的", Amount: 99, Category1: "餐饮", Category2: "外卖", ConsumeType: "一次性", Date: "2026-12-03", PayType: "现金", Owner: "他", Status: model.BillStatusNormal},
	}
	for i := range bills {
		if err := repo.Create(ctx, &bills[i]); err != nil {
			t.Fatal(err)
		}
	}

	if err := repo.UpdateFields(ctx, "b1", "u1", nil); err != nil {
		t.Fatalf("空更新应 no-op: %v", err)
	}
	if err := repo.UpdateFields(ctx, "b1", "u1", map[string]interface{}{"amount": 35.5}); err != nil {
		t.Fatal(err)
	}
	got, err := repo.FindByID(ctx, "b1")
	if err != nil || got.Amount != 35.5 {
		t.Fatalf("UpdateFields 后 = %+v, %v", got, err)
	}
	if got, err := repo.FindByID(ctx, "nope"); err != nil || got != nil {
		t.Fatalf("FindByID 不存在 = %+v, %v", got, err)
	}

	list, err := repo.ListByUser(ctx, "u1", 0, 0)
	if err != nil || len(list) != 2 {
		t.Fatalf("ListByUser = %d, %v", len(list), err)
	}
	opts, err := repo.CategoryOptions(ctx, "u1")
	if err != nil || len(opts.Category1List) != 2 || len(opts.Category2List) != 2 {
		t.Fatalf("CategoryOptions = %+v, %v", opts, err)
	}
	owners, err := repo.DistinctOwners(ctx, "u1")
	if err != nil || len(owners) != 1 || owners[0] != "我" {
		t.Fatalf("DistinctOwners = %v, %v", owners, err)
	}

	if err := repo.SoftDelete(ctx, "b2"); err != nil {
		t.Fatal(err)
	}
	if got, _ := repo.FindByID(ctx, "b2"); got != nil {
		t.Fatal("软删后 FindByID 应 nil")
	}
	list, _ = repo.ListByUser(ctx, "u1", 10, 0)
	if len(list) != 1 {
		t.Fatalf("软删后列表 = %d", len(list))
	}
}

func TestConversationRepo_Extra(t *testing.T) {
	db := newSvcTestDB(t, &model.Conversation{})
	repo := NewConversationRepo(db, NewConversationRuntime())
	ctx := context.Background()
	agentID := "a1"
	rows := []model.Conversation{
		{ID: "c1", UserID: "u1", Title: "默认", IsDefault: true, Mode: model.ConvModeWork},
		{ID: "c2", UserID: "u1", Title: "普通", Mode: model.ConvModeWork},
		{ID: "c3", UserID: "u1", Title: "子会话", Mode: model.ConvModeWork},
	}
	rows[2].ParentID = ptrStr("c1")
	for i := range rows {
		if err := repo.Create(ctx, &rows[i]); err != nil {
			t.Fatal(err)
		}
	}

	def, err := repo.FindDefaultByUser(ctx, "u1")
	if err != nil || def == nil || def.ID != "c1" {
		t.Fatalf("FindDefaultByUser = %+v, %v", def, err)
	}
	if def, err := repo.FindDefaultByUser(ctx, "u2"); err != nil || def != nil {
		t.Fatalf("无默认会话 = %+v, %v", def, err)
	}
	if err := repo.Rename(ctx, "c2", "改名"); err != nil {
		t.Fatal(err)
	}
	if got, _ := repo.FindByID(ctx, "c2"); got.Title != "改名" {
		t.Fatalf("Rename 后 = %+v", got)
	}
	if err := repo.Update(ctx, &model.Conversation{ID: "c2", Title: "再改"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := repo.FindByID(ctx, "c2"); got.Title != "再改" {
		t.Fatalf("Update 后 = %+v", got)
	}
	if err := repo.UpdateAgentID(ctx, "c2", &agentID); err != nil {
		t.Fatal(err)
	}
	if got, _ := repo.FindByID(ctx, "c2"); got.AgentID == nil || *got.AgentID != "a1" {
		t.Fatalf("UpdateAgentID 后 = %+v", got)
	}
	if err := repo.UpdateAgentID(ctx, "c2", nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := repo.FindByID(ctx, "c2"); got.AgentID != nil {
		t.Fatalf("清空 AgentID 后 = %+v", got)
	}

	if n, err := repo.CountActive(ctx, time.Hour); err != nil || n != 3 {
		t.Fatalf("CountActive = %d, %v", n, err)
	}
	if n, err := repo.CountTouchedSince(ctx, "u1", time.Now().Add(-time.Hour)); err != nil || n != 3 {
		t.Fatalf("CountTouchedSince = %d, %v", n, err)
	}
	// 部分字段更新（未带 Extra）不得把无痕会话的 is_ephemeral 重置为 false。
	ephConv := model.Conversation{ID: "c-eph-upd", UserID: "u1", Title: "无痕", Mode: model.ConvModeWork, Extra: `{"ephemeral":true}`}
	if err := repo.Create(ctx, &ephConv); err != nil {
		t.Fatal(err)
	}
	if !ephConv.IsEphemeral {
		t.Fatal("Create should derive is_ephemeral=true")
	}
	if err := repo.Update(ctx, &model.Conversation{ID: "c-eph-upd", Title: "无痕改名"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := repo.FindByID(ctx, "c-eph-upd"); got.Title != "无痕改名" || !got.IsEphemeral {
		t.Fatalf("partial Update must keep is_ephemeral: %+v", got)
	}
	if err := repo.Touch(ctx, "c2"); err != nil {
		t.Fatal(err)
	}
	ids, err := repo.ListScopeIDs(ctx, "c1")
	if err != nil || len(ids) != 2 {
		t.Fatalf("ListScopeIDs = %v, %v", ids, err)
	}
	if err := repo.SaveExtra(ctx, "c1", nil); err != nil {
		t.Fatal(err)
	}
	extra, err := repo.GetExtra(ctx, "c1")
	if err != nil || extra == nil {
		t.Fatalf("SaveExtra(nil) 后 = %+v, %v", extra, err)
	}
	if err := repo.SaveExtra(ctx, "c1", &model.ConversationExtra{Ephemeral: true}); err != nil {
		t.Fatal(err)
	}
	extra, _ = repo.GetExtra(ctx, "c1")
	if extra == nil || !extra.Ephemeral {
		t.Fatalf("SaveExtra 后 = %+v", extra)
	}
	if ids, err := repo.ListSubConversationIDs(ctx, "c1"); err != nil || len(ids) != 1 || ids[0] != "c3" {
		t.Fatalf("ListSubConversationIDs = %v, %v", ids, err)
	}
	if ids, err := repo.ListSubConversationIDs(ctx, ""); err != nil || ids != nil {
		t.Fatalf("空 parent = %v, %v", ids, err)
	}
}

func TestConversationRepo_CountActiveError(t *testing.T) {
	db := newSvcTestDB(t, &model.Conversation{})
	repo := NewConversationRepo(db, NewConversationRuntime())
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CountActive(context.Background(), time.Hour); err == nil {
		t.Fatal("CountActive should return the underlying DB error")
	}
}

func TestUserMemoryRepo_Extra(t *testing.T) {
	db := newSvcTestDB(t, &model.UserMemory{}, &model.Conversation{})
	repo := NewUserMemoryRepo(db)
	ctx := context.Background()
	base := time.Date(2026, 12, 6, 8, 0, 0, 0, time.UTC)
	convID := "conv-1"
	eventID := "ev-1"
	rows := []model.UserMemory{
		{ID: "m1", UserID: "u1", MemoryKey: "Go", ContentHash: "h1", MemoryValue: "Go 泛型", Topic: "Go", Source: model.MemorySourcePostChat, SourceConvID: &convID, EventID: &eventID, CreatedAt: base},
		{ID: "m2", UserID: "u1", MemoryKey: "Python", ContentHash: "h2", MemoryValue: "Python 异步", Topic: "Python", Source: model.MemorySourcePostChat, CreatedAt: base.Add(time.Hour)},
		{ID: "m3", UserID: "u2", MemoryKey: "Go", ContentHash: "h3", MemoryValue: "别人的记忆", Topic: "Go", Source: model.MemorySourcePostChat, CreatedAt: base.Add(2 * time.Hour)},
	}
	for i := range rows {
		if err := repo.Create(ctx, &rows[i]); err != nil {
			t.Fatal(err)
		}
	}

	if err := repo.Delete(ctx, "m3"); err != nil {
		t.Fatal(err)
	}
	if err := repo.BatchDelete(ctx, []string{"m1", "m3"}, "u1"); err != nil {
		t.Fatal(err)
	}
	if got, _ := repo.FindByID(ctx, "u1", "m1"); got != nil {
		t.Fatal("BatchDelete 后 m1 应删")
	}
	if got, _ := repo.FindByID(ctx, "u2", "m3"); got != nil {
		t.Fatal("BatchDelete 不应删他人记忆")
	}

	for i, id := range []string{"m4", "m5"} {
		row := &model.UserMemory{ID: id, UserID: "u1", MemoryKey: "k", ContentHash: "h" + id, MemoryValue: id, Source: model.MemorySourcePostChat, SourceConvID: &convID, CreatedAt: base.Add(time.Duration(i+1) * time.Hour)}
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	ids, err := repo.ListIDsBySourceConvs(ctx, []string{convID})
	if err != nil || len(ids) != 2 {
		t.Fatalf("ListIDsBySourceConvs = %v, %v", ids, err)
	}
	if ids, err := repo.ListIDsBySourceConvs(ctx, nil); err != nil || ids != nil {
		t.Fatalf("空 convIDs = %v, %v", ids, err)
	}
	if n, err := repo.DeleteIDs(ctx, nil); err != nil || n != 0 {
		t.Fatalf("空 DeleteIDs = %d, %v", n, err)
	}
	if n, err := repo.DeleteIDs(ctx, []string{"m4"}); err != nil || n != 1 {
		t.Fatalf("DeleteIDs = %d, %v", n, err)
	}

	list, err := repo.GetByIDs(ctx, []string{"m2", "m5"})
	if err != nil || len(list) != 2 {
		t.Fatalf("GetByIDs = %d, %v", len(list), err)
	}
	list, err = repo.GetByIDsAndUser(ctx, []string{"m2", "m5"}, "u1")
	if err != nil || len(list) != 2 {
		t.Fatalf("GetByIDsAndUser = %d, %v", len(list), err)
	}
	list, err = repo.ListAllUsersMemoriesPaginated(ctx, 0, 0)
	if err != nil || len(list) != 2 {
		t.Fatalf("ListAllUsersMemoriesPaginated = %d, %v", len(list), err)
	}
	list, err = repo.ListByEventIDs(ctx, "u1", []string{eventID})
	if err != nil || len(list) != 0 {
		// m1 已被 BatchDelete。
		t.Fatalf("ListByEventIDs = %d, %v", len(list), err)
	}
	if got, err := repo.ListByEventIDs(ctx, "u1", nil); err != nil || got != nil {
		t.Fatalf("空 eventIDs = %+v, %v", got, err)
	}
	counts, err := repo.CountByEventIDs(ctx, "u1", []string{eventID})
	if err != nil || len(counts) != 0 {
		t.Fatalf("CountByEventIDs = %+v, %v", counts, err)
	}
	if counts, err := repo.CountByEventIDs(ctx, "u1", nil); err != nil || len(counts) != 0 {
		t.Fatalf("空 CountByEventIDs = %+v, %v", counts, err)
	}

	if err := repo.BatchUpdateConfirm(ctx, nil); err != nil {
		t.Fatalf("空 BatchUpdateConfirm 应 no-op: %v", err)
	}
	if err := repo.BatchUpdateConfirm(ctx, []string{"m2", "m5"}); err != nil {
		t.Fatal(err)
	}
	got, _ := repo.FindByID(ctx, "u1", "m2")
	if got.ConfirmCount != 1 || got.LastConfirmedAt == nil {
		t.Fatalf("BatchUpdateConfirm 后 = %+v", got)
	}

	if err := repo.Update(ctx, "", "", "", nil); err == nil {
		t.Fatal("空 id Update 应报错")
	}
	if err := repo.Update(ctx, "m2", "Go", "Go 泛型与调度", nil); err != nil {
		t.Fatal(err)
	}
	got, _ = repo.FindByID(ctx, "u1", "m2")
	if got.MemoryValue != "Go 泛型与调度" || got.MemoryKey != "Go" || got.ContentHash == "h2" {
		t.Fatalf("Update 后 = %+v", got)
	}

	got2, more, err := repo.SearchMemoriesByCursor(ctx, "u1", []string{" ", "Go"}, "Go", nil, nil, nil, 1)
	if err != nil || len(got2) != 1 || more {
		t.Fatalf("SearchMemoriesByCursor = %d more=%v, %v", len(got2), more, err)
	}
	cursor := got2[0].CreatedAt
	got2, more, err = repo.SearchMemoriesByCursor(ctx, "u1", nil, "", nil, nil, &cursor, 10)
	if err != nil || len(got2) != 0 || more {
		t.Fatalf("cursor 过滤 = %d more=%v, %v", len(got2), more, err)
	}
	after := base
	before := base.Add(90 * time.Minute)
	got2, _, err = repo.SearchMemoriesByCursor(ctx, "u1", nil, "", &after, &before, nil, 10)
	if err != nil || len(got2) != 1 {
		t.Fatalf("时间范围过滤 = %d, %v", len(got2), err)
	}
}
