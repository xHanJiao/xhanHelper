package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"xhan-helper/internal/config"
	"xhan-helper/internal/model"
)

func peSetupEventSearch(t *testing.T) (*EventRepo, *UserMemoryRepo, *gorm.DB) {
	t.Helper()
	peInitIDGen(t)
	db := newSvcTestDB(t, &model.Event{}, &model.UserMemory{}, &model.Conversation{})
	return NewEventRepo(db), NewUserMemoryRepo(db), db
}

func peCreateEvent(t *testing.T, db *gorm.DB, e model.Event) model.Event {
	t.Helper()
	if err := db.Create(&e).Error; err != nil {
		t.Fatalf("seed event %s: %v", e.ID, err)
	}
	return e
}

func peCreateMemory(t *testing.T, db *gorm.DB, m model.UserMemory) model.UserMemory {
	t.Helper()
	if m.MemoryKey == "" {
		m.MemoryKey = "k"
	}
	if m.ContentHash == "" {
		m.ContentHash = m.ID
	}
	if m.Source == "" {
		m.Source = "conversation"
	}
	if err := db.Create(&m).Error; err != nil {
		t.Fatalf("seed memory %s: %v", m.ID, err)
	}
	return m
}

func peCreateConv(t *testing.T, db *gorm.DB, c model.Conversation) model.Conversation {
	t.Helper()
	if c.Title == "" {
		c.Title = "t"
	}
	if err := db.Create(&c).Error; err != nil {
		t.Fatalf("seed conv %s: %v", c.ID, err)
	}
	return c
}

func TestSearchEventsByKeyword_RankingLimitAndIsolation(t *testing.T) {
	eventRepo, memRepo, db := peSetupEventSearch(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)

	peCreateConv(t, db, model.Conversation{ID: "cnorm", UserID: "u1", Extra: "{}", IsEphemeral: false})
	peCreateConv(t, db, model.Conversation{ID: "ceph", UserID: "u1", Extra: `{"ephemeral":true}`, IsEphemeral: true})

	e1 := peCreateEvent(t, db, model.Event{ID: "e1", UserID: "u1", Name: "阿舟的旧事", Summary: "s1", LastMemoryAt: peTimePtr(base.Add(-2 * time.Hour))})
	e1b := peCreateEvent(t, db, model.Event{ID: "e1b", UserID: "u1", Name: "阿舟的新事", Summary: "s1b", LastMemoryAt: peTimePtr(base.Add(-time.Hour))})
	peCreateEvent(t, db, model.Event{ID: "e2", UserID: "u1", Name: "无关事件", Summary: "这里提到阿舟", LastMemoryAt: peTimePtr(base.Add(-3 * time.Hour))})
	peCreateEvent(t, db, model.Event{ID: "e3", UserID: "u1", Name: "事件三", Summary: "无关", LastMemoryAt: peTimePtr(base.Add(-4 * time.Hour))})
	peCreateEvent(t, db, model.Event{ID: "e4", UserID: "u1", Name: "事件四", Summary: "完全无关", LastMemoryAt: peTimePtr(base.Add(-5 * time.Hour))})
	peCreateEvent(t, db, model.Event{ID: "e5", UserID: "u1", Name: "阿舟已删", Summary: "x", IsDeleted: true, LastMemoryAt: peTimePtr(base.Add(-6 * time.Hour))})
	peCreateEvent(t, db, model.Event{ID: "e6", UserID: "u2", Name: "阿舟别人", Summary: "x", LastMemoryAt: peTimePtr(base.Add(-time.Minute))})
	peCreateEvent(t, db, model.Event{ID: "e7", UserID: "u1", Name: "事件七", Summary: "无关", LastMemoryAt: peTimePtr(base.Add(-7 * time.Hour))})
	peCreateEvent(t, db, model.Event{ID: "e8", UserID: "u1", Name: "CaseEvent", Summary: "x", LastMemoryAt: peTimePtr(base.Add(-8 * time.Hour))})

	// 记忆：e3 有 3 条普通相关/无关 + 1 条无痕（应排除）；e7 只有无痕记忆（不应命中）；e5 已删事件
	peCreateMemory(t, db, model.UserMemory{ID: "m3a", UserID: "u1", MemoryValue: "阿舟说过这句话", EventID: peStrPtr("e3"), SourceConvID: peStrPtr("cnorm")})
	peCreateMemory(t, db, model.UserMemory{ID: "m3b", UserID: "u1", MemoryValue: "阿舟另一句", EventID: peStrPtr("e3"), SourceConvID: peStrPtr("cnorm")})
	peCreateMemory(t, db, model.UserMemory{ID: "m3c", UserID: "u1", MemoryValue: "普通记忆", EventID: peStrPtr("e3"), SourceConvID: peStrPtr("cnorm")})
	peCreateMemory(t, db, model.UserMemory{ID: "m3e", UserID: "u1", MemoryValue: "阿舟无痕记忆", EventID: peStrPtr("e3"), SourceConvID: peStrPtr("ceph")})
	peCreateMemory(t, db, model.UserMemory{ID: "m3other", UserID: "u2", MemoryValue: "阿舟别人的记忆", EventID: peStrPtr("e3"), SourceConvID: peStrPtr("cnorm")})
	peCreateMemory(t, db, model.UserMemory{ID: "m7e", UserID: "u1", MemoryValue: "阿舟只存在无痕", EventID: peStrPtr("e7"), SourceConvID: peStrPtr("ceph")})
	peCreateMemory(t, db, model.UserMemory{ID: "m5", UserID: "u1", MemoryValue: "阿舟在已删事件", EventID: peStrPtr("e5"), SourceConvID: peStrPtr("cnorm")})
	// 无事件的记忆命中也不应产生事件结果
	peCreateMemory(t, db, model.UserMemory{ID: "mNoEvent", UserID: "u1", MemoryValue: "阿舟没有事件", SourceConvID: peStrPtr("cnorm")})
	// 指向不存在事件的记忆忽略
	peCreateMemory(t, db, model.UserMemory{ID: "mGhost", UserID: "u1", MemoryValue: "阿舟幽灵事件", EventID: peStrPtr("ghost"), SourceConvID: peStrPtr("cnorm")})

	hits, err := SearchEventsByKeyword(ctx, eventRepo, memRepo, "u1", []string{"阿舟"}, 0)
	if err != nil {
		t.Fatalf("SearchEventsByKeyword: %v", err)
	}
	gotIDs := make([]string, 0, len(hits))
	for _, h := range hits {
		gotIDs = append(gotIDs, h.ID)
	}
	// 名称命中（按 last_memory_at 倒序：e1b 新于 e1）> summary 命中 e2 > 记忆命中 e3
	wantIDs := []string{"e1b", "e1", "e2", "e3"}
	if strings.Join(gotIDs, ",") != strings.Join(wantIDs, ",") {
		t.Fatalf("命中与排序 = %v, want %v", gotIDs, wantIDs)
	}
	// 字段与计数（e3 排除无痕与跨用户，共 3 条；e1 无记忆 0）
	byID := map[string]EventHit{}
	for _, h := range hits {
		byID[h.ID] = h
	}
	if byID["e1b"].Name != "阿舟的新事" || byID["e1b"].MemoryCount != 0 || byID["e1b"].IsDeleted {
		t.Fatalf("e1b hit 字段不符: %+v", byID["e1b"])
	}
	if byID["e3"].MemoryCount != 3 {
		t.Fatalf("e3 MemoryCount = %d, want 3（排除无痕/跨用户）", byID["e3"].MemoryCount)
	}
	if byID["e1"].LastMemoryAt != e1.LastMemoryAt.In(config.BJ).Format(time.RFC3339) {
		t.Fatalf("LastMemoryAt = %q, want %q", byID["e1"].LastMemoryAt, e1.LastMemoryAt.In(config.BJ).Format(time.RFC3339))
	}
	if byID["e1b"].LastMemoryAt != e1b.LastMemoryAt.In(config.BJ).Format(time.RFC3339) {
		t.Fatalf("e1b LastMemoryAt = %q", byID["e1b"].LastMemoryAt)
	}

	// limit 截断与默认值
	hits, err = SearchEventsByKeyword(ctx, eventRepo, memRepo, "u1", []string{"阿舟"}, 2)
	if err != nil || len(hits) != 2 || hits[0].ID != "e1b" || hits[1].ID != "e1" {
		t.Fatalf("limit=2 = %+v, err=%v", hits, err)
	}
	// 大 limit 覆盖 memLimit 上限分支（limit*4 > 100）
	hits, err = SearchEventsByKeyword(ctx, eventRepo, memRepo, "u1", []string{"阿舟"}, 50)
	if err != nil || len(hits) != 4 {
		t.Fatalf("limit=50 = %d, err=%v", len(hits), err)
	}

	// 空关键词直接 nil
	if hits, err := SearchEventsByKeyword(ctx, eventRepo, memRepo, "u1", nil, 5); err != nil || hits != nil {
		t.Fatalf("空关键词应 nil,nil: %v %v", hits, err)
	}
	// 大小写不敏感
	hits, err = SearchEventsByKeyword(ctx, eventRepo, memRepo, "u1", []string{"case"}, 5)
	if err != nil || len(hits) != 1 || hits[0].ID != "e8" {
		t.Fatalf("大小写不敏感命中 = %+v err=%v", hits, err)
	}
	// 多关键词 OR + 空格关键词忽略
	hits, err = SearchEventsByKeyword(ctx, eventRepo, memRepo, "u1", []string{" ", "事件三", "case"}, 5)
	if err != nil || len(hits) != 2 {
		t.Fatalf("多关键词 OR = %+v err=%v", hits, err)
	}
	// 其他用户隔离
	hits, err = SearchEventsByKeyword(ctx, eventRepo, memRepo, "u2", []string{"阿舟"}, 5)
	if err != nil || len(hits) != 1 || hits[0].ID != "e6" {
		t.Fatalf("u2 搜索结果 = %+v err=%v", hits, err)
	}
	// 无结果
	hits, err = SearchEventsByKeyword(ctx, eventRepo, memRepo, "u1", []string{"根本不存在"}, 5)
	if err != nil || len(hits) != 0 {
		t.Fatalf("无结果 = %+v err=%v", hits, err)
	}
	_ = e1
}

func TestSearchEventsByKeyword_Errors(t *testing.T) {
	ctx := context.Background()

	// 事件列表失败
	closedDB := newSvcTestDB(t, &model.Event{}, &model.UserMemory{}, &model.Conversation{})
	closedEventRepo := NewEventRepo(closedDB)
	closedMemRepo := NewUserMemoryRepo(closedDB)
	peCloseDB(t, closedDB)
	if _, err := SearchEventsByKeyword(ctx, closedEventRepo, closedMemRepo, "u1", []string{"x"}, 5); err == nil || !strings.Contains(err.Error(), "list events (offset 0)") {
		t.Fatalf("事件列表错误包装: %v", err)
	}

	// 记忆检索失败（事件列表正常）
	eventRepo, _, _ := peSetupEventSearch(t)
	badMemDB := newSvcTestDB(t, &model.UserMemory{})
	badMemRepo := NewUserMemoryRepo(badMemDB)
	peCloseDB(t, badMemDB)
	if _, err := SearchEventsByKeyword(ctx, eventRepo, badMemRepo, "u1", []string{"x"}, 5); err == nil || !strings.Contains(err.Error(), "search memories by keyword") {
		t.Fatalf("记忆检索错误包装: %v", err)
	}

	// 计数失败：让 memRepo 的第 2 个 query 失败（第 1 个是 SearchMemoriesByCursor）
	eventRepo2, _, db2 := peSetupEventSearch(t)
	peCreateEvent(t, db2, model.Event{ID: "em", UserID: "u1", Name: "命中事件"})
	memDB := newSvcTestDB(t, &model.UserMemory{}, &model.Conversation{})
	peCreateConv(t, memDB, model.Conversation{ID: "cn", UserID: "u1", Extra: "{}"})
	peCreateMemory(t, memDB, model.UserMemory{ID: "mm", UserID: "u1", MemoryValue: "x", EventID: peStrPtr("em"), SourceConvID: peStrPtr("cn")})
	// CountByEventIDs 走 Model(...).Scan → gorm Row 回调；替换该回调注入错误
	if err := memDB.Callback().Row().Replace("gorm:row", func(tx *gorm.DB) {
		tx.AddError(errors.New("count query boom"))
	}); err != nil {
		t.Fatalf("register row callback: %v", err)
	}
	if _, err := SearchEventsByKeyword(ctx, eventRepo2, NewUserMemoryRepo(memDB), "u1", []string{"命中"}, 5); err == nil || !strings.Contains(err.Error(), "count event memories") {
		t.Fatalf("记忆计数错误包装: %v", err)
	}
}

func TestSearchEventsByKeyword_PaginationOver200(t *testing.T) {
	eventRepo, memRepo, db := peSetupEventSearch(t)
	ctx := context.Background()

	rows := make([]model.Event, 0, 205)
	for i := 0; i < 205; i++ {
		name := fmt.Sprintf("E%03d", i)
		if i == 202 {
			name = "目标事件"
		}
		rows = append(rows, model.Event{ID: fmt.Sprintf("ev-%03d", i), UserID: "u1", Name: name, Summary: "s"})
	}
	if err := db.CreateInBatches(&rows, 100).Error; err != nil {
		t.Fatalf("seed events: %v", err)
	}
	hits, err := SearchEventsByKeyword(ctx, eventRepo, memRepo, "u1", []string{"目标"}, 5)
	if err != nil || len(hits) != 1 || hits[0].ID != "ev-202" {
		t.Fatalf("跨页事件搜索 = %+v err=%v", hits, err)
	}
}

func TestListAllEvents(t *testing.T) {
	eventRepo, _, db := peSetupEventSearch(t)
	ctx := context.Background()

	rows := make([]model.Event, 0, 208)
	for i := 0; i < 208; i++ {
		rows = append(rows, model.Event{
			ID: fmt.Sprintf("ae-%03d", i), UserID: "u1", Name: fmt.Sprintf("事件%03d", i),
			IsDeleted: i >= 205,
		})
	}
	rows = append(rows, model.Event{ID: "u2-a", UserID: "u2", Name: "别人"})
	if err := db.CreateInBatches(&rows, 100).Error; err != nil {
		t.Fatalf("seed events: %v", err)
	}

	active, err := ListAllEvents(ctx, eventRepo, "u1", false)
	if err != nil || len(active) != 205 {
		t.Fatalf("ListAllEvents includeDeleted=false len=%d err=%v, want 205", len(active), err)
	}
	seen := map[string]bool{}
	for _, e := range active {
		if e.UserID != "u1" || e.IsDeleted {
			t.Fatalf("不应包含越权/已删事件: %+v", e)
		}
		seen[e.ID] = true
	}
	if seen["ae-205"] || seen["ae-204"] == false {
		t.Fatal("已删事件不应出现，未删事件不应缺失")
	}
	all, err := ListAllEvents(ctx, eventRepo, "u1", true)
	if err != nil || len(all) != 208 {
		t.Fatalf("ListAllEvents includeDeleted=true len=%d err=%v, want 208", len(all), err)
	}
	if allUser2, err := ListAllEvents(ctx, eventRepo, "u2", false); err != nil || len(allUser2) != 1 || allUser2[0].ID != "u2-a" {
		t.Fatalf("u2 事件 = %+v err=%v", allUser2, err)
	}

	closedDB := newSvcTestDB(t, &model.Event{})
	closedRepo := NewEventRepo(closedDB)
	peCloseDB(t, closedDB)
	if _, err := ListAllEvents(ctx, closedRepo, "u1", false); err == nil || !strings.Contains(err.Error(), "list events (offset 0)") {
		t.Fatalf("ListAllEvents 错误包装: %v", err)
	}
}

func TestUserMemoryEphemeralExclusion(t *testing.T) {
	_, memRepo, db := peSetupEventSearch(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)

	peCreateConv(t, db, model.Conversation{ID: "norm", UserID: "u1", Extra: "{}", IsEphemeral: false})
	peCreateConv(t, db, model.Conversation{ID: "eph", UserID: "u1", Extra: `{"ephemeral":true}`, IsEphemeral: true})
	// extra 说无痕但列 false：SQL 以列为唯一事实源，不应排除
	peCreateConv(t, db, model.Conversation{ID: "stale", UserID: "u1", Extra: `{"ephemeral":true}`, IsEphemeral: false})

	peCreateMemory(t, db, model.UserMemory{ID: "m1", UserID: "u1", MemoryValue: "阿舟 正常", Topic: "人物", EventID: peStrPtr("e1"), SourceConvID: peStrPtr("norm"), CreatedAt: base.Add(5 * time.Minute)})
	peCreateMemory(t, db, model.UserMemory{ID: "m2", UserID: "u1", MemoryValue: "阿舟 无痕", Topic: "人物", EventID: peStrPtr("e1"), SourceConvID: peStrPtr("eph"), CreatedAt: base.Add(4 * time.Minute)})
	peCreateMemory(t, db, model.UserMemory{ID: "m3", UserID: "u1", MemoryValue: "阿舟 无来源", Topic: "人物", EventID: peStrPtr("e1"), SourceConvID: nil, CreatedAt: base.Add(3 * time.Minute)})
	peCreateMemory(t, db, model.UserMemory{ID: "m4", UserID: "u1", MemoryValue: "阿舟 缺失会话", Topic: "人物", EventID: peStrPtr("e1"), SourceConvID: peStrPtr("ghost-conv"), CreatedAt: base.Add(2 * time.Minute)})
	peCreateMemory(t, db, model.UserMemory{ID: "m5", UserID: "u2", MemoryValue: "阿舟 别人", Topic: "人物", EventID: peStrPtr("e1"), SourceConvID: peStrPtr("norm"), CreatedAt: base.Add(time.Minute)})
	peCreateMemory(t, db, model.UserMemory{ID: "m6", UserID: "u1", MemoryValue: "阿舟 归因无痕", Topic: "人物", EventID: peStrPtr("e2"), SourceConvID: peStrPtr("eph"), CreatedAt: base})
	peCreateMemory(t, db, model.UserMemory{ID: "m7", UserID: "u1", MemoryValue: "阿舟 列优先", Topic: "人物", EventID: peStrPtr("e1"), SourceConvID: peStrPtr("stale"), CreatedAt: base.Add(6 * time.Minute)})
	peCreateMemory(t, db, model.UserMemory{ID: "m8", UserID: "u1", MemoryValue: "别的主题 no match", Topic: "其它", EventID: peStrPtr("e1"), SourceConvID: peStrPtr("norm"), CreatedAt: base.Add(7 * time.Minute)})

	// SearchMemoriesByCursor：排除无痕来源会话，保留空/缺失会话/列 false，用户隔离
	list, _, err := memRepo.SearchMemoriesByCursor(ctx, "u1", []string{"阿舟"}, "", nil, nil, nil, 50)
	if err != nil {
		t.Fatalf("SearchMemoriesByCursor: %v", err)
	}
	got := make([]string, 0, len(list))
	for _, m := range list {
		got = append(got, m.ID)
	}
	// created_at DESC：m7,m1,m3,m4（m8 不匹配关键词、m2/m6 无痕排除、m5 跨用户）
	want := []string{"m7", "m1", "m3", "m4"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("SearchMemoriesByCursor = %v, want %v", got, want)
	}
	// 主题过滤 + 轮次（topic 过滤）下也排除无痕
	list, _, err = memRepo.SearchMemoriesByCursor(ctx, "u1", []string{"阿舟"}, "人物", nil, nil, nil, 50)
	if err != nil || len(list) != 4 {
		t.Fatalf("topic 过滤后 = %d err=%v, want 4", len(list), err)
	}
	// 无痕用户 u2 只看到自己的 m5
	list, _, err = memRepo.SearchMemoriesByCursor(ctx, "u2", []string{"阿舟"}, "", nil, nil, nil, 50)
	if err != nil || len(list) != 1 || list[0].ID != "m5" {
		t.Fatalf("u2 SearchMemoriesByCursor = %+v err=%v", list, err)
	}
	// 仅无痕来源的记忆搜不到
	list, _, err = memRepo.SearchMemoriesByCursor(ctx, "u1", []string{"无痕"}, "", nil, nil, nil, 50)
	if err != nil || len(list) != 0 {
		t.Fatalf("仅无痕关键词不应命中: %+v err=%v", list, err)
	}

	// ListByEventIDs：排除无痕 + 用户隔离
	mems, err := memRepo.ListByEventIDs(ctx, "u1", []string{"e1"})
	if err != nil {
		t.Fatalf("ListByEventIDs: %v", err)
	}
	ids := make([]string, 0, len(mems))
	for _, m := range mems {
		ids = append(ids, m.ID)
	}
	if !peEqualStringSets(ids, []string{"m1", "m3", "m4", "m7", "m8"}) {
		t.Fatalf("ListByEventIDs = %v", ids)
	}
	if none, err := memRepo.ListByEventIDs(ctx, "u1", nil); err != nil || none != nil {
		t.Fatalf("空 eventIDs 应 nil,nil: %v %v", none, err)
	}

	// CountByEventIDs：排除无痕 + 用户隔离；无 active 记忆的事件不在 map
	counts, err := memRepo.CountByEventIDs(ctx, "u1", []string{"e1", "e2", "e3"})
	if err != nil {
		t.Fatalf("CountByEventIDs: %v", err)
	}
	if counts["e1"] != 5 {
		t.Fatalf("e1 Count = %d, want 5", counts["e1"])
	}
	if _, ok := counts["e2"]; ok {
		t.Fatalf("e2 只有无痕记忆，不应出现在计数 map: %v", counts)
	}
	if _, ok := counts["e3"]; ok {
		t.Fatalf("e3 无记忆不应出现在计数 map: %v", counts)
	}
	counts2, err := memRepo.CountByEventIDs(ctx, "u2", []string{"e1"})
	if err != nil || counts2["e1"] != 1 {
		t.Fatalf("u2 CountByEventIDs = %v err=%v, want e1=1", counts2, err)
	}

	// 错误分支
	closedDB := newSvcTestDB(t, &model.UserMemory{}, &model.Conversation{})
	closedRepo := NewUserMemoryRepo(closedDB)
	peCloseDB(t, closedDB)
	if _, _, err := closedRepo.SearchMemoriesByCursor(ctx, "u1", []string{"x"}, "", nil, nil, nil, 10); err == nil {
		t.Fatal("SearchMemoriesByCursor 应报错")
	}
	if _, err := closedRepo.ListByEventIDs(ctx, "u1", []string{"e1"}); err == nil {
		t.Fatal("ListByEventIDs 应报错")
	}
	if _, err := closedRepo.CountByEventIDs(ctx, "u1", []string{"e1"}); err == nil {
		t.Fatal("CountByEventIDs 应报错")
	}
}
