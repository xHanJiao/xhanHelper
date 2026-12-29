package service

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"xhan-helper/internal/model"
)

func peSetupPersonRepo(t *testing.T) (*PersonRepo, *gorm.DB) {
	t.Helper()
	db := newSvcTestDB(t, &model.Person{}, &model.PersonFact{})
	return NewPersonRepo(db), db
}

func TestPersonRepo_CreateFindScopes(t *testing.T) {
	repo, db := peSetupPersonRepo(t)
	ctx := context.Background()

	u1Active := peCreatePerson(t, db, model.Person{ID: "p1", UserID: "u1", Name: "阿舟"})
	u2Active := peCreatePerson(t, db, model.Person{ID: "p2", UserID: "u2", Name: "林兰"})
	peCreatePerson(t, db, model.Person{ID: "p3", UserID: "u1", Name: "旧卡", Status: model.PersonStatusMerged})
	peCreatePerson(t, db, model.Person{ID: "p4", UserID: "u1", Name: "忘掉的人", Status: model.PersonStatusForgotten})

	got, err := repo.FindByID(ctx, "u1", "p1")
	if err != nil || got == nil || got.Name != "阿舟" {
		t.Fatalf("FindByID active = %+v, err=%v", got, err)
	}
	// merged / forgotten 也能按任意状态查到
	if got, err := repo.FindByID(ctx, "u1", "p3"); err != nil || got == nil || got.Status != model.PersonStatusMerged {
		t.Fatalf("FindByID merged = %+v, err=%v", got, err)
	}
	if got, err := repo.FindByID(ctx, "u1", "p4"); err != nil || got == nil || got.Status != model.PersonStatusForgotten {
		t.Fatalf("FindByID forgotten = %+v, err=%v", got, err)
	}
	// 跨 user 隔离
	if got, err := repo.FindByID(ctx, "u1", "p2"); err != nil || got != nil {
		t.Fatalf("FindByID 跨 user 应返回 nil，得到 %+v err=%v", got, err)
	}
	if got, err := repo.FindByID(ctx, "u2", "p1"); err != nil || got != nil {
		t.Fatalf("FindByID 反向跨 user 应返回 nil，得到 %+v err=%v", got, err)
	}
	// 空参数短路
	if got, err := repo.FindByID(ctx, "", "p1"); err != nil || got != nil {
		t.Fatalf("空 userID = %+v, %v", got, err)
	}
	if got, err := repo.FindByID(ctx, "u1", ""); err != nil || got != nil {
		t.Fatalf("空 id = %+v, %v", got, err)
	}
	if got, err := repo.FindByID(ctx, "u1", "missing"); err != nil || got != nil {
		t.Fatalf("不存在 = %+v, %v", got, err)
	}

	// FindActiveByID 只认 active
	if got, err := repo.FindActiveByID(ctx, "u1", "p1"); err != nil || got == nil || got.ID != "p1" {
		t.Fatalf("FindActiveByID active = %+v, err=%v", got, err)
	}
	if got, err := repo.FindActiveByID(ctx, "u1", "p3"); err != nil || got != nil {
		t.Fatalf("FindActiveByID merged 应为 nil，得到 %+v err=%v", got, err)
	}
	if got, err := repo.FindActiveByID(ctx, "u1", "p4"); err != nil || got != nil {
		t.Fatalf("FindActiveByID forgotten 应为 nil，得到 %+v err=%v", got, err)
	}
	if got, err := repo.FindActiveByID(ctx, "u2", "p1"); err != nil || got != nil {
		t.Fatalf("FindActiveByID 跨 user 应为 nil，得到 %+v err=%v", got, err)
	}
	if got, err := repo.FindActiveByID(ctx, "", "p1"); err != nil || got != nil {
		t.Fatalf("FindActiveByID 空 userID = %+v, %v", got, err)
	}
	if got, err := repo.FindActiveByID(ctx, "u1", ""); err != nil || got != nil {
		t.Fatalf("FindActiveByID 空 id = %+v, %v", got, err)
	}
	if repo.DB() != db {
		t.Fatal("DB() 应返回注入的 *gorm.DB")
	}
	_ = u1Active
	_ = u2Active

	// Create 主键冲突报错；CreateTx 正常写入
	if err := repo.Create(ctx, &model.Person{ID: "p1", UserID: "u1", Name: "重复", Aliases: "[]", Status: model.PersonStatusActive}); err == nil {
		t.Fatal("重复主键 Create 应报错")
	}
	err = db.Transaction(func(tx *gorm.DB) error {
		return repo.CreateTx(tx, &model.Person{ID: "p5", UserID: "u1", Name: "事务卡", Aliases: "[]", Status: model.PersonStatusActive})
	})
	if err != nil {
		t.Fatalf("CreateTx: %v", err)
	}
	if got, err := repo.FindByID(ctx, "u1", "p5"); err != nil || got == nil || got.Name != "事务卡" {
		t.Fatalf("CreateTx 未落库: %+v %v", got, err)
	}
}

func TestPersonRepo_ListActiveAndIDs(t *testing.T) {
	repo, db := peSetupPersonRepo(t)
	ctx := context.Background()

	peCreatePerson(t, db, model.Person{ID: "p3", UserID: "u1", Name: "C"})
	peCreatePerson(t, db, model.Person{ID: "p1", UserID: "u1", Name: "A"})
	peCreatePerson(t, db, model.Person{ID: "p2", UserID: "u1", Name: "B"})
	peCreatePerson(t, db, model.Person{ID: "p4", UserID: "u1", Name: "Merged", Status: model.PersonStatusMerged})
	peCreatePerson(t, db, model.Person{ID: "p0", UserID: "u2", Name: "Other"})

	list, err := repo.ListActive(ctx, "u1", 0, 0)
	if err != nil {
		t.Fatalf("ListActive: %v", err)
	}
	if got := pePersonIDs(list); len(got) != 3 || got[0] != "p1" || got[1] != "p2" || got[2] != "p3" {
		t.Fatalf("ListActive 排序/过滤错误: %v", got)
	}
	page, err := repo.ListActive(ctx, "u1", 2, 1)
	if err != nil || len(page) != 2 || page[0].ID != "p2" || page[1].ID != "p3" {
		t.Fatalf("ListActive 分页错误: %v %v", pePersonIDs(page), err)
	}
	page, err = repo.ListActive(ctx, "u1", 1, 2)
	if err != nil || len(page) != 1 || page[0].ID != "p3" {
		t.Fatalf("ListActive 末页错误: %v %v", pePersonIDs(page), err)
	}
	empty, err := repo.ListActive(ctx, "u1", 2, 10)
	if err != nil || len(empty) != 0 {
		t.Fatalf("超界分页应为空: %v %v", pePersonIDs(empty), err)
	}

	ids, err := repo.ListActivePersonIDs(ctx, "u1")
	if err != nil {
		t.Fatalf("ListActivePersonIDs: %v", err)
	}
	if !peEqualStringSets(ids, []string{"p1", "p2", "p3"}) {
		t.Fatalf("ListActivePersonIDs = %v", ids)
	}
	ids, err = repo.ListActivePersonIDs(ctx, "u-nobody")
	if err != nil || len(ids) != 0 {
		t.Fatalf("无卡用户 ids = %v, err=%v", ids, err)
	}
}

func TestPersonRepo_ListCoreActiveOrderAndLimit(t *testing.T) {
	repo, db := peSetupPersonRepo(t)
	ctx := context.Background()

	base := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	// p1: 有 last_mentioned_at 较旧；p2: 有 last_mentioned_at 最新；p3: 无 last_mentioned_at，靠 updated_at 排中间
	peCreatePerson(t, db, model.Person{ID: "p1", UserID: "u1", Name: "A", IsCore: true, LastMentionedAt: peTimePtr(base.Add(-2 * time.Hour))})
	peCreatePerson(t, db, model.Person{ID: "p2", UserID: "u1", Name: "B", IsCore: true, LastMentionedAt: peTimePtr(base)})
	peCreatePerson(t, db, model.Person{ID: "p3", UserID: "u1", Name: "C", IsCore: true})
	if err := db.Model(&model.Person{}).Where("id = ?", "p3").UpdateColumn("updated_at", base.Add(-time.Hour)).Error; err != nil {
		t.Fatalf("set updated_at: %v", err)
	}
	// 同时间 tie：id 大的在前
	peCreatePerson(t, db, model.Person{ID: "p4", UserID: "u1", Name: "D", IsCore: true, LastMentionedAt: peTimePtr(base.Add(-time.Hour))})
	// 非核心 / 非 active / 别的用户
	peCreatePerson(t, db, model.Person{ID: "p5", UserID: "u1", Name: "NotCore", IsCore: false, LastMentionedAt: peTimePtr(base.Add(time.Hour))})
	peCreatePerson(t, db, model.Person{ID: "p6", UserID: "u1", Name: "Merged", IsCore: true, Status: model.PersonStatusMerged, LastMentionedAt: peTimePtr(base.Add(time.Hour))})
	peCreatePerson(t, db, model.Person{ID: "p7", UserID: "u2", Name: "Other", IsCore: true, LastMentionedAt: peTimePtr(base.Add(time.Hour))})

	list, err := repo.ListCoreActive(ctx, "u1", 10)
	if err != nil {
		t.Fatalf("ListCoreActive: %v", err)
	}
	got := pePersonIDs(list)
	want := []string{"p2", "p4", "p3", "p1"} // p3 updated_at=base-1h 与 p4 last=base-1h 时 id DESC 故 p4 在 p3 前? p4 id 大，排前
	if len(got) != len(want) {
		t.Fatalf("ListCoreActive = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("ListCoreActive = %v, want %v", got, want)
		}
	}
	limited, err := repo.ListCoreActive(ctx, "u1", 2)
	if err != nil || len(limited) != 2 || limited[0].ID != "p2" || limited[1].ID != "p4" {
		t.Fatalf("ListCoreActive limit=2 = %v, err=%v", pePersonIDs(limited), err)
	}
	if nilList, err := repo.ListCoreActive(ctx, "u1", 0); err != nil || nilList != nil {
		t.Fatalf("ListCoreActive limit<=0 应返回 nil,nil，得到 %v,%v", nilList, err)
	}
}

func TestPersonRepo_SearchActive(t *testing.T) {
	repo, db := peSetupPersonRepo(t)
	ctx := context.Background()

	peCreatePerson(t, db, model.Person{ID: "p1", UserID: "u1", Name: "阿舟", Relation: "用户弟弟", Aliases: `["小舟","CY"]`})
	peCreatePerson(t, db, model.Person{ID: "p2", UserID: "u1", Name: "林兰", Relation: "XY的姐姐", Aliases: `["兰兰"]`})
	peCreatePerson(t, db, model.Person{ID: "p3", UserID: "u1", Name: "已合并阿舟", Status: model.PersonStatusMerged})
	peCreatePerson(t, db, model.Person{ID: "p4", UserID: "u2", Name: "阿舟二号"})
	peCreatePerson(t, db, model.Person{ID: "p5", UserID: "u1", Name: "坏别名", Aliases: "{not-json"})
	peCreatePerson(t, db, model.Person{ID: "p6", UserID: "u1", Name: "张张张", Relation: "同事", Aliases: `["三三"]`})

	// 主名子串
	got, err := repo.SearchActive(ctx, "u1", "阿舟", 10)
	if err != nil || len(got) != 1 || got[0].ID != "p1" {
		t.Fatalf("按主名搜 = %v, err=%v", pePersonIDs(got), err)
	}
	// 别名子串（大小写/全角规范化）
	got, err = repo.SearchActive(ctx, "u1", "ｃｙ", 10)
	if err != nil || len(got) != 1 || got[0].ID != "p1" {
		t.Fatalf("按别名搜 = %v, err=%v", pePersonIDs(got), err)
	}
	// 关系子串
	got, err = repo.SearchActive(ctx, "u1", "姐姐", 10)
	if err != nil || len(got) != 1 || got[0].ID != "p2" {
		t.Fatalf("按关系搜 = %v, err=%v", pePersonIDs(got), err)
	}
	// 跨用户隔离：u2 的卡不出现在 u1，u1 的卡不出现在 u2
	got, err = repo.SearchActive(ctx, "u2", "阿舟", 10)
	if err != nil || len(got) != 1 || got[0].ID != "p4" {
		t.Fatalf("u2 搜阿舟 = %v, err=%v", pePersonIDs(got), err)
	}
	// 空/空白关键字返回 nil
	if got, err := repo.SearchActive(ctx, "u1", "   ", 10); err != nil || got != nil {
		t.Fatalf("空白关键字应返回 nil,nil，得到 %v,%v", got, err)
	}
	// limit 截断（id 升序 p1,p6 都命中「张」？p6 主名张张张；p1 relation 无。用「张」只命中 p6，再补一个）
	peCreatePerson(t, db, model.Person{ID: "p7", UserID: "u1", Name: "张二", Relation: "张的朋友"})
	got, err = repo.SearchActive(ctx, "u1", "张", 1)
	if err != nil || len(got) != 1 || got[0].ID != "p6" {
		t.Fatalf("limit=1 应返回 id 最小命中 p6: %v err=%v", pePersonIDs(got), err)
	}
	got, err = repo.SearchActive(ctx, "u1", "张", 0)
	if err != nil || len(got) != 2 {
		t.Fatalf("limit<=0 默认 20 应返回 2 条: %v err=%v", pePersonIDs(got), err)
	}
	// 坏别名 JSON：主名命中仍返回；仅别名损坏不命中时安全跳过
	if got, err := repo.SearchActive(ctx, "u1", "坏别名", 10); err != nil || len(got) != 1 || got[0].ID != "p5" {
		t.Fatalf("坏别名卡按主名仍应命中: %v err=%v", pePersonIDs(got), err)
	}
	if got, err := repo.SearchActive(ctx, "u1", "not-json", 10); err != nil || len(got) != 0 {
		t.Fatalf("坏别名 JSON 不应 panic/命中: %v err=%v", pePersonIDs(got), err)
	}
}

func TestPersonRepo_FindActiveByNameOrAlias(t *testing.T) {
	repo, db := peSetupPersonRepo(t)
	ctx := context.Background()

	peCreatePerson(t, db, model.Person{ID: "p1", UserID: "u1", Name: "阿舟", Aliases: `["小舟","CY"]`})
	peCreatePerson(t, db, model.Person{ID: "p2", UserID: "u1", Name: "阿舟二号"})
	peCreatePerson(t, db, model.Person{ID: "p3", UserID: "u1", Name: "旧阿舟", Status: model.PersonStatusMerged, Aliases: `["小舟"]`})
	peCreatePerson(t, db, model.Person{ID: "p4", UserID: "u2", Name: "阿舟"})

	got, err := repo.FindActiveByNameOrAlias(ctx, "u1", " 阿舟 ")
	if err != nil || len(got) != 1 || got[0].ID != "p1" {
		t.Fatalf("按主名精确 = %v err=%v", pePersonIDs(got), err)
	}
	got, err = repo.FindActiveByNameOrAlias(ctx, "u1", "cy")
	if err != nil || len(got) != 1 || got[0].ID != "p1" {
		t.Fatalf("按别名精确（大小写折叠）= %v err=%v", pePersonIDs(got), err)
	}
	got, err = repo.FindActiveByNameOrAlias(ctx, "u1", "常")
	if err != nil || len(got) != 0 {
		t.Fatalf("子串不应命中精确匹配: %v err=%v", pePersonIDs(got), err)
	}
	got, err = repo.FindActiveByNameOrAlias(ctx, "u1", "   ")
	if err != nil || len(got) != 0 {
		t.Fatalf("空白 token 应返回空: %v err=%v", pePersonIDs(got), err)
	}

	p := model.Person{Name: "阿舟", Aliases: `["小舟"]`}
	if !PersonHasNameOrAlias(&p, "阿舟") || !PersonHasNameOrAlias(&p, "小舟") || PersonHasNameOrAlias(&p, "常") {
		t.Fatal("PersonHasNameOrAlias 精确匹配判断错误")
	}
	bad := model.Person{Name: "甲", Aliases: "{bad"}
	if PersonHasNameOrAlias(&bad, "乙") {
		t.Fatal("损坏 aliases 应返回 false")
	}
	if !PersonHasNameOrAlias(&bad, "甲") {
		t.Fatal("损坏 aliases 不应影响主名命中")
	}
}

func TestPersonRepo_UpdatesAndStatus(t *testing.T) {
	repo, db := peSetupPersonRepo(t)
	ctx := context.Background()

	peCreatePerson(t, db, model.Person{ID: "p1", UserID: "u1", Name: "阿舟", Relation: "弟弟", IsCore: false})
	peCreatePerson(t, db, model.Person{ID: "p2", UserID: "u2", Name: "别人"})

	// UpdateFields 支持显式零值并刷新 updated_at；跨 user 不生效
	n, err := repo.UpdateFields(ctx, "u1", "p1", map[string]any{"is_core": true, "relation": "表哥", "summary": "摘要"})
	if err != nil || n != 1 {
		t.Fatalf("UpdateFields = %d, %v", n, err)
	}
	got, _ := repo.FindByID(ctx, "u1", "p1")
	if got == nil || !got.IsCore || got.Relation != "表哥" || got.Summary != "摘要" {
		t.Fatalf("UpdateFields 未生效: %+v", got)
	}
	n, err = repo.UpdateFields(ctx, "u1", "p1", map[string]any{"is_core": false})
	if err != nil || n != 1 {
		t.Fatalf("UpdateFields 零值 = %d, %v", n, err)
	}
	got, _ = repo.FindByID(ctx, "u1", "p1")
	if got.IsCore {
		t.Fatal("UpdateFields 应能写入零值 false")
	}
	n, err = repo.UpdateFields(ctx, "u1", "p2", map[string]any{"summary": "越权"})
	if err != nil || n != 0 {
		t.Fatalf("跨 user UpdateFields 应 0 行: %d %v", n, err)
	}
	other, _ := repo.FindByID(ctx, "u2", "p2")
	if other.Summary == "越权" {
		t.Fatal("跨 user 更新不应生效")
	}

	// SetStatus merged（带 merged_into）
	if err := repo.SetStatus(ctx, "u1", "p1", model.PersonStatusMerged, peStrPtr("keep")); err != nil {
		t.Fatalf("SetStatus merged: %v", err)
	}
	got, _ = repo.FindByID(ctx, "u1", "p1")
	if got.Status != model.PersonStatusMerged || got.MergedInto == nil || *got.MergedInto != "keep" {
		t.Fatalf("SetStatus merged 后状态: %+v", got)
	}
	// SetStatus 不带 mergedInto 不清空既有 merged_into
	if err := repo.SetStatus(ctx, "u1", "p1", model.PersonStatusForgotten, nil); err != nil {
		t.Fatalf("SetStatus forgotten: %v", err)
	}
	got, _ = repo.FindByID(ctx, "u1", "p1")
	if got.Status != model.PersonStatusForgotten || got.MergedInto == nil || *got.MergedInto != "keep" {
		t.Fatalf("SetStatus forgotten 后状态: %+v", got)
	}

	// UpdateLastMentioned 以 UTC 落库
	at := time.Date(2026, 12, 27, 9, 30, 0, 0, time.FixedZone("CST", 8*3600))
	if err := repo.UpdateLastMentioned(ctx, "u1", "p1", at); err != nil {
		t.Fatalf("UpdateLastMentioned: %v", err)
	}
	got, _ = repo.FindByID(ctx, "u1", "p1")
	if got.LastMentionedAt == nil || !got.LastMentionedAt.UTC().Equal(at.UTC()) {
		t.Fatalf("LastMentionedAt = %v, want %v", got.LastMentionedAt, at.UTC())
	}

	// UpdateAllFields 全字段（允许清空 nullable/文本字段）
	last := time.Date(2026, 12, 21, 1, 2, 3, 0, time.UTC)
	full := &model.Person{
		ID: "p1", UserID: "u1", Name: "阿舟大名", Aliases: `["小舟"]`, Circle: "",
		Relation: "", IsCore: false, Summary: "", Status: model.PersonStatusActive,
		MergedInto: nil, LastMentionedAt: &last,
	}
	if err := repo.UpdateAllFields(ctx, full); err != nil {
		t.Fatalf("UpdateAllFields: %v", err)
	}
	got, _ = repo.FindByID(ctx, "u1", "p1")
	if got == nil || got.Name != "阿舟大名" || got.Aliases != `["小舟"]` || got.Circle != "" ||
		got.Relation != "" || got.IsCore || got.Summary != "" || got.Status != model.PersonStatusActive ||
		got.MergedInto != nil || got.LastMentionedAt == nil || !got.LastMentionedAt.UTC().Equal(last) {
		t.Fatalf("UpdateAllFields 结果不符: %+v", got)
	}
	// 跨 user 不生效
	if err := repo.UpdateAllFields(ctx, &model.Person{ID: "p2", UserID: "u1", Name: "越权改", Status: model.PersonStatusMerged}); err != nil {
		t.Fatalf("UpdateAllFields 跨 user: %v", err)
	}
	other, _ = repo.FindByID(ctx, "u2", "p2")
	if other.Name == "越权改" {
		t.Fatal("UpdateAllFields 不应跨 user 生效")
	}

	// TxUpdateFields
	err = db.Transaction(func(tx *gorm.DB) error {
		return repo.TxUpdateFields(tx, "u1", "p1", map[string]any{"summary": "事务摘要"})
	})
	if err != nil {
		t.Fatalf("TxUpdateFields: %v", err)
	}
	got, _ = repo.FindByID(ctx, "u1", "p1")
	if got.Summary != "事务摘要" {
		t.Fatalf("TxUpdateFields 未生效: %+v", got)
	}
}

func TestPersonRepo_FindByMergedInto(t *testing.T) {
	repo, db := peSetupPersonRepo(t)
	ctx := context.Background()
	target := "keep"
	peCreatePerson(t, db, model.Person{ID: "m1", UserID: "u1", Name: "合并1", Status: model.PersonStatusMerged, MergedInto: &target})
	peCreatePerson(t, db, model.Person{ID: "m2", UserID: "u1", Name: "合并2", Status: model.PersonStatusMerged, MergedInto: &target})
	peCreatePerson(t, db, model.Person{ID: "m3", UserID: "u2", Name: "别人合并", Status: model.PersonStatusMerged, MergedInto: &target})
	peCreatePerson(t, db, model.Person{ID: "m4", UserID: "u1", Name: "别的目标", Status: model.PersonStatusMerged, MergedInto: peStrPtr("other")})

	got, err := repo.FindByMergedInto(ctx, "u1", target, "")
	if err != nil || !peEqualStringSets(pePersonIDs(got), []string{"m1", "m2"}) {
		t.Fatalf("FindByMergedInto = %v err=%v", pePersonIDs(got), err)
	}
	got, err = repo.FindByMergedInto(ctx, "u1", target, "m1")
	if err != nil || !peEqualStringSets(pePersonIDs(got), []string{"m2"}) {
		t.Fatalf("FindByMergedInto extraID = %v err=%v", pePersonIDs(got), err)
	}
	got, err = repo.FindByMergedInto(ctx, "u1", "none", "")
	if err != nil || len(got) != 0 {
		t.Fatalf("无引用应为空: %v err=%v", pePersonIDs(got), err)
	}
}

func TestPersonRepo_ErrorBranches(t *testing.T) {
	db := newSvcTestDB(t, &model.Person{})
	repo := NewPersonRepo(db)
	peCloseDB(t, db)
	ctx := context.Background()

	checks := []struct {
		name string
		fn   func() error
		want string
	}{
		{"FindByID", func() error { _, err := repo.FindByID(ctx, "u1", "p1"); return err }, "find person"},
		{"FindActiveByID", func() error { _, err := repo.FindActiveByID(ctx, "u1", "p1"); return err }, "find active person"},
		{"ListActive", func() error { _, err := repo.ListActive(ctx, "u1", 10, 0); return err }, "list active people"},
		{"ListActivePersonIDs", func() error { _, err := repo.ListActivePersonIDs(ctx, "u1"); return err }, "list active person ids"},
		{"ListCoreActive", func() error { _, err := repo.ListCoreActive(ctx, "u1", 5); return err }, "list core active people"},
		{"SearchActive", func() error { _, err := repo.SearchActive(ctx, "u1", "常", 5); return err }, "list active people"},
		{"FindActiveByNameOrAlias", func() error { _, err := repo.FindActiveByNameOrAlias(ctx, "u1", "阿舟"); return err }, "list active people"},
		{"UpdateFields", func() error { _, err := repo.UpdateFields(ctx, "u1", "p1", map[string]any{"name": "x"}); return err }, ""},
		{"UpdateLastMentioned", func() error { return repo.UpdateLastMentioned(ctx, "u1", "p1", time.Now()) }, ""},
		{"SetStatus", func() error { return repo.SetStatus(ctx, "u1", "p1", model.PersonStatusMerged, nil) }, ""},
		{"UpdateAllFields", func() error {
			return repo.UpdateAllFields(ctx, &model.Person{ID: "p1", UserID: "u1"})
		}, ""},
		{"FindByMergedInto", func() error { _, err := repo.FindByMergedInto(ctx, "u1", "k", ""); return err }, "find merged_into refs"},
		{"Create", func() error {
			return repo.Create(ctx, &model.Person{ID: "px", UserID: "u1", Name: "新"})
		}, ""},
	}
	for _, tc := range checks {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.fn()
			if err == nil {
				t.Fatalf("%s 在关闭连接后应返回错误", tc.name)
			}
			if tc.want != "" && !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("%s 错误应包含 %q，得到 %v", tc.name, tc.want, err)
			}
		})
	}

	// CreateTx 错误分支
	err := db.Transaction(func(tx *gorm.DB) error {
		return repo.CreateTx(tx, &model.Person{ID: "px", UserID: "u1", Name: "新"})
	})
	if err == nil {
		t.Fatal("关闭连接后 CreateTx 应报错")
	}
	// TxUpdateFields 错误分支（用独立未关闭但关闭前已关闭? 用 db 事务不可行，直接传关闭后的 db 作为 tx）
	if err := repo.TxUpdateFields(db, "u1", "p1", map[string]any{"name": "x"}); err == nil {
		t.Fatal("关闭连接后 TxUpdateFields 应报错")
	}
}

func TestPersonRepo_ListAllActivePaginatesBeyond500(t *testing.T) {
	repo, db := peSetupPersonRepo(t)
	rows := make([]model.Person, 0, 501)
	for i := 0; i < 501; i++ {
		rows = append(rows, model.Person{
			ID: fmt.Sprintf("pa-%04d", i), UserID: "u1", Name: fmt.Sprintf("人%04d", i),
			Aliases: "[]", Status: model.PersonStatusActive,
		})
	}
	if err := db.CreateInBatches(&rows, 100).Error; err != nil {
		t.Fatalf("seed people: %v", err)
	}
	if err := db.Create(&model.Person{ID: "pa-other-user", UserID: "u2", Name: "人0999", Aliases: "[]", Status: model.PersonStatusActive}).Error; err != nil {
		t.Fatalf("seed other user: %v", err)
	}
	all, err := repo.ListAllActive(context.Background(), "u1")
	if err != nil || len(all) != 501 {
		t.Fatalf("ListAllActive len=%d err=%v", len(all), err)
	}
	if all[0].ID != "pa-0000" || all[len(all)-1].ID != "pa-0500" {
		t.Fatalf("ListAllActive order wrong: first=%s last=%s", all[0].ID, all[len(all)-1].ID)
	}
	found, err := repo.SearchActive(context.Background(), "u1", "人0500", 5)
	if err != nil || len(found) != 1 || found[0].ID != "pa-0500" {
		t.Fatalf("SearchActive beyond 500 = %+v err=%v", found, err)
	}
	exact, err := repo.FindActiveByNameOrAlias(context.Background(), "u1", "人0500")
	if err != nil || len(exact) != 1 || exact[0].ID != "pa-0500" {
		t.Fatalf("FindActiveByNameOrAlias beyond 500 = %+v err=%v", exact, err)
	}
}

func TestPersonRepo_ListActiveForPanelAndCount(t *testing.T) {
	repo, db := peSetupPersonRepo(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	t1 := now.Add(-1 * time.Hour)
	t2 := now.Add(-2 * time.Hour)
	t5 := now.Add(-5 * time.Hour)

	rows := []model.Person{
		{ID: "p1", UserID: "u1", Name: "核心旧", IsCore: true},
		{ID: "p2", UserID: "u1", Name: "核心新", IsCore: true, LastMentionedAt: &t1},
		{ID: "p3", UserID: "u1", Name: "普通最近", LastMentionedAt: &now},
		{ID: "p4", UserID: "u1", Name: "普通同时间"},
		{ID: "p5", UserID: "u1", Name: "普通同时间2"},
		{ID: "p6", UserID: "u1", Name: "已合并", Status: model.PersonStatusMerged},
		{ID: "p7", UserID: "u1", Name: "已忘掉", Status: model.PersonStatusForgotten},
		{ID: "p8", UserID: "u2", Name: "别人的"},
	}
	for _, p := range rows {
		peCreatePerson(t, db, p)
	}
	mustSet := func(id string, cols map[string]any) {
		t.Helper()
		if err := db.Model(&model.Person{}).Where("id = ?", id).UpdateColumns(cols).Error; err != nil {
			t.Fatalf("update %s: %v", id, err)
		}
	}
	mustSet("p1", map[string]any{"updated_at": t5, "last_mentioned_at": nil})
	mustSet("p2", map[string]any{"updated_at": t5, "last_mentioned_at": t1})
	mustSet("p3", map[string]any{"updated_at": t2, "last_mentioned_at": now})
	mustSet("p4", map[string]any{"updated_at": t2, "last_mentioned_at": nil})
	mustSet("p5", map[string]any{"updated_at": t2, "last_mentioned_at": nil})

	got, err := repo.ListActiveForPanel(ctx, "u1", 50, 0)
	if err != nil {
		t.Fatalf("ListActiveForPanel: %v", err)
	}
	want := []string{"p2", "p1", "p3", "p5", "p4"}
	if len(got) != len(want) {
		t.Fatalf("len=%d want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i].ID != want[i] {
			t.Fatalf("order[%d]=%s want %s (all=%v)", i, got[i].ID, want[i], got)
		}
	}

	page, err := repo.ListActiveForPanel(ctx, "u1", 2, 1)
	if err != nil || len(page) != 2 || page[0].ID != "p1" || page[1].ID != "p3" {
		t.Fatalf("paged=%+v err=%v", page, err)
	}
	other, err := repo.ListActiveForPanel(ctx, "u2", 50, 0)
	if err != nil || len(other) != 1 || other[0].ID != "p8" {
		t.Fatalf("other user=%+v err=%v", other, err)
	}

	n, err := repo.CountActive(ctx, "u1")
	if err != nil || n != 5 {
		t.Fatalf("CountActive u1=%d err=%v want 5", n, err)
	}
	n2, err := repo.CountActive(ctx, "u2")
	if err != nil || n2 != 1 {
		t.Fatalf("CountActive u2=%d err=%v want 1", n2, err)
	}
}
