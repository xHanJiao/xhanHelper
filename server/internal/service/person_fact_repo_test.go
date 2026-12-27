package service

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"xhan-helper/internal/model"
)

func peSetupFactRepo(t *testing.T) (*PersonFactRepo, *gorm.DB) {
	t.Helper()
	db := newSvcTestDB(t, &model.PersonFact{})
	return NewPersonFactRepo(db), db
}

func TestPersonFactRepo_CreateFactIdempotent(t *testing.T) {
	repo, db := peSetupFactRepo(t)
	ctx := context.Background()

	f := &model.PersonFact{
		ID: "f1", UserID: "u1", PersonID: "p1", Quote: "阿舟是我弟弟", QuoteHash: PersonQuoteHash("阿舟是我弟弟"),
		Topic: "家庭", SaidAt: time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC),
		SourceType: model.PersonSourceMessage, SourceID: "m1", Status: model.PersonFactStatusActive,
	}
	inserted, err := repo.CreateFact(ctx, f)
	if err != nil || !inserted {
		t.Fatalf("首次 CreateFact = %v, %v", inserted, err)
	}
	dup := *f
	dup.ID = "f2"
	inserted, err = repo.CreateFact(ctx, &dup)
	if err != nil || inserted {
		t.Fatalf("唯一键冲突 CreateFact 应 inserted=false：got %v, %v", inserted, err)
	}
	if n, _ := repo.CountActive(ctx, "u1", "p1"); n != 1 {
		t.Fatalf("冲突后应只有 1 条 active fact，got %d", n)
	}

	// 不同 source_id / quote_hash 分别插入成功
	other := *f
	other.ID = "f3"
	other.SourceID = "m2"
	if ok, err := repo.CreateFact(ctx, &other); err != nil || !ok {
		t.Fatalf("不同 source_id 应插入: %v %v", ok, err)
	}
	other2 := *f
	other2.ID = "f4"
	other2.Quote = "另一句"
	other2.QuoteHash = PersonQuoteHash("另一句")
	if ok, err := repo.CreateFact(ctx, &other2); err != nil || !ok {
		t.Fatalf("不同 quote_hash 应插入: %v %v", ok, err)
	}

	// CreateFactTx：事务内首次插入、重复跳过
	err = db.Transaction(func(tx *gorm.DB) error {
		tf := *f
		tf.ID = "f5"
		tf.SourceID = "m-tx"
		ok, err := repo.CreateFactTx(tx, &tf)
		if err != nil || !ok {
			t.Errorf("CreateFactTx 首次 = %v, %v", ok, err)
		}
		tf2 := tf
		tf2.ID = "f6"
		ok, err = repo.CreateFactTx(tx, &tf2)
		if err != nil || ok {
			t.Errorf("CreateFactTx 重复 = %v, %v", ok, err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("tx: %v", err)
	}

	if repo.DB() != db {
		t.Fatal("DB() 应返回注入连接")
	}

	// 错误分支
	closedDB := newSvcTestDB(t, &model.PersonFact{})
	closedRepo := NewPersonFactRepo(closedDB)
	peCloseDB(t, closedDB)
	if _, err := closedRepo.CreateFact(ctx, f); err == nil {
		t.Fatal("关闭连接后 CreateFact 应报错")
	}
	if _, err := closedRepo.CreateFactTx(closedDB, f); err == nil {
		t.Fatal("关闭连接后 CreateFactTx 应报错")
	}
}

func TestPersonFactRepo_FindScopes(t *testing.T) {
	repo, db := peSetupFactRepo(t)
	ctx := context.Background()
	peCreateFact(t, db, model.PersonFact{ID: "f1", UserID: "u1", PersonID: "p1", Quote: "q1", SourceID: "m1"})
	peCreateFact(t, db, model.PersonFact{ID: "f2", UserID: "u1", PersonID: "p1", Quote: "q2", SourceID: "m2", Status: model.PersonFactStatusRemoved})

	got, err := repo.FindFactByID(ctx, "u1", "f1")
	if err != nil || got == nil || got.Quote != "q1" {
		t.Fatalf("FindFactByID = %+v err=%v", got, err)
	}
	// 任意状态可读
	if got, err := repo.FindFactByID(ctx, "u1", "f2"); err != nil || got == nil || got.Status != model.PersonFactStatusRemoved {
		t.Fatalf("FindFactByID removed = %+v err=%v", got, err)
	}
	if got, err := repo.FindFactByID(ctx, "u2", "f1"); err != nil || got != nil {
		t.Fatalf("跨 user 应 nil: %+v %v", got, err)
	}
	if got, err := repo.FindFactByID(ctx, "", "f1"); err != nil || got != nil {
		t.Fatalf("空 user 应 nil: %+v %v", got, err)
	}
	if got, err := repo.FindFactByID(ctx, "u1", ""); err != nil || got != nil {
		t.Fatalf("空 id 应 nil: %+v %v", got, err)
	}
	if got, err := repo.FindFactByID(ctx, "u1", "missing"); err != nil || got != nil {
		t.Fatalf("不存在应 nil: %+v %v", got, err)
	}

	// Tx 版本
	err = db.Transaction(func(tx *gorm.DB) error {
		got, err := repo.FindFactByIDTx(tx, "u1", "f1")
		if err != nil || got == nil || got.ID != "f1" {
			t.Errorf("FindFactByIDTx = %+v, %v", got, err)
		}
		got, err = repo.FindFactByIDTx(tx, "u1", "missing")
		if err != nil || got != nil {
			t.Errorf("FindFactByIDTx missing = %+v, %v", got, err)
		}
		got, err = repo.FindFactByIDTx(tx, "u2", "f1")
		if err != nil || got != nil {
			t.Errorf("FindFactByIDTx 跨 user = %+v, %v", got, err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("tx: %v", err)
	}

	// 错误分支
	closedDB := newSvcTestDB(t, &model.PersonFact{})
	closedRepo := NewPersonFactRepo(closedDB)
	peCloseDB(t, closedDB)
	if _, err := closedRepo.FindFactByID(ctx, "u1", "f1"); err == nil {
		t.Fatal("关闭连接后 FindFactByID 应报错")
	}
	if _, err := closedRepo.FindFactByIDTx(closedDB, "u1", "f1"); err == nil {
		t.Fatal("关闭连接后 FindFactByIDTx 应报错")
	}
}

func TestPersonFactRepo_StatusTransitions(t *testing.T) {
	repo, db := peSetupFactRepo(t)
	ctx := context.Background()
	peCreateFact(t, db, model.PersonFact{ID: "f1", UserID: "u1", PersonID: "p1", Quote: "q1", SourceID: "m1"})
	peCreateFact(t, db, model.PersonFact{ID: "f2", UserID: "u1", PersonID: "p1", Quote: "q2", SourceID: "m2"})
	peCreateFact(t, db, model.PersonFact{ID: "f3", UserID: "u1", PersonID: "p1", Quote: "q3", SourceID: "m3"})
	peCreateFact(t, db, model.PersonFact{ID: "f4", UserID: "u2", PersonID: "p2", Quote: "q4", SourceID: "m4"})

	n, err := repo.SetFactStatus(ctx, "u1", "f1", model.PersonFactStatusReplaced)
	if err != nil || n != 1 {
		t.Fatalf("SetFactStatus active->replaced = %d, %v", n, err)
	}
	// 已非 active 再改返回 0
	n, err = repo.SetFactStatus(ctx, "u1", "f1", model.PersonFactStatusRemoved)
	if err != nil || n != 0 {
		t.Fatalf("已 replaced 再改应 0 行: %d %v", n, err)
	}
	// 跨 user 不改
	n, err = repo.SetFactStatus(ctx, "u1", "f4", model.PersonFactStatusRemoved)
	if err != nil || n != 0 {
		t.Fatalf("跨 user SetFactStatus 应 0 行: %d %v", n, err)
	}
	got, _ := repo.FindFactByID(ctx, "u2", "f4")
	if got.Status != model.PersonFactStatusActive {
		t.Fatalf("跨 user 状态被改: %+v", got)
	}

	// Tx 版本
	err = db.Transaction(func(tx *gorm.DB) error {
		n, err := repo.SetFactStatusTx(tx, "u1", "f2", model.PersonFactStatusRemoved)
		if err != nil || n != 1 {
			t.Errorf("SetFactStatusTx = %d, %v", n, err)
		}
		n, err = repo.SetFactStatusTx(tx, "u1", "f2", model.PersonFactStatusReplaced)
		if err != nil || n != 0 {
			t.Errorf("SetFactStatusTx 非 active = %d, %v", n, err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("tx: %v", err)
	}

	// MarkPersonFactsRemoved：只标该 user+person 的 active
	n, err = repo.MarkPersonFactsRemoved(ctx, "u1", "p1")
	if err != nil || n != 1 { // f3 仍 active；f1 replaced、f2 removed
		t.Fatalf("MarkPersonFactsRemoved = %d, %v (want 1)", n, err)
	}
	got, _ = repo.FindFactByID(ctx, "u1", "f3")
	if got.Status != model.PersonFactStatusRemoved {
		t.Fatalf("f3 应已 removed: %+v", got)
	}
	// 其他 user 不受影响
	got, _ = repo.FindFactByID(ctx, "u2", "f4")
	if got.Status != model.PersonFactStatusActive {
		t.Fatalf("跨 user fact 不应被 MarkPersonFactsRemoved: %+v", got)
	}
	n, err = repo.MarkPersonFactsRemoved(ctx, "u1", "p1")
	if err != nil || n != 0 {
		t.Fatalf("重复 MarkPersonFactsRemoved 应 0 行: %d %v", n, err)
	}

	// 错误分支
	closedDB := newSvcTestDB(t, &model.PersonFact{})
	closedRepo := NewPersonFactRepo(closedDB)
	peCloseDB(t, closedDB)
	if _, err := closedRepo.SetFactStatus(ctx, "u1", "f1", model.PersonFactStatusRemoved); err == nil {
		t.Fatal("关闭连接后 SetFactStatus 应报错")
	}
	if _, err := closedRepo.SetFactStatusTx(closedDB, "u1", "f1", model.PersonFactStatusRemoved); err == nil {
		t.Fatal("关闭连接后 SetFactStatusTx 应报错")
	}
	if _, err := closedRepo.MarkPersonFactsRemoved(ctx, "u1", "p1"); err == nil {
		t.Fatal("关闭连接后 MarkPersonFactsRemoved 应报错")
	}
}

func TestPersonFactRepo_ListActiveVariants(t *testing.T) {
	repo, db := peSetupFactRepo(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)

	peCreateFact(t, db, model.PersonFact{ID: "f1", UserID: "u1", PersonID: "p1", Quote: "q1", SourceID: "s1", SaidAt: t0.Add(-2 * time.Hour)})
	peCreateFact(t, db, model.PersonFact{ID: "f2", UserID: "u1", PersonID: "p1", Quote: "q2", SourceID: "s2", SaidAt: t0})
	peCreateFact(t, db, model.PersonFact{ID: "f3", UserID: "u1", PersonID: "p1", Quote: "q3", SourceID: "s3", SaidAt: t0}) // 同 said_at，id 更大排前
	peCreateFact(t, db, model.PersonFact{ID: "f4", UserID: "u1", PersonID: "p1", Quote: "q4", SourceID: "s4", Status: model.PersonFactStatusRemoved})
	peCreateFact(t, db, model.PersonFact{ID: "f5", UserID: "u1", PersonID: "p2", Quote: "q5", SourceID: "s5", SaidAt: t0})
	peCreateFact(t, db, model.PersonFact{ID: "f6", UserID: "u2", PersonID: "p1", Quote: "q6", SourceID: "s6", SaidAt: t0})

	list, err := repo.ListActiveByPerson(ctx, "u1", "p1", 0, 0)
	if err != nil {
		t.Fatalf("ListActiveByPerson: %v", err)
	}
	if got := peFactIDs(list); len(got) != 3 || got[0] != "f3" || got[1] != "f2" || got[2] != "f1" {
		t.Fatalf("ListActiveByPerson 排序/过滤 = %v", got)
	}
	page, err := repo.ListActiveByPerson(ctx, "u1", "p1", 1, 1)
	if err != nil || len(page) != 1 || page[0].ID != "f2" {
		t.Fatalf("ListActiveByPerson 分页 = %v, %v", peFactIDs(page), err)
	}
	recent, err := repo.ListActiveRecent(ctx, "u1", "p1", 2)
	if err != nil || len(recent) != 2 || recent[0].ID != "f3" || recent[1].ID != "f2" {
		t.Fatalf("ListActiveRecent = %v, %v", peFactIDs(recent), err)
	}
	if recent, err := repo.ListActiveRecent(ctx, "u1", "p1", 0); err != nil || recent != nil {
		t.Fatalf("ListActiveRecent limit<=0 应 nil: %v %v", recent, err)
	}
	all, err := repo.ListActiveAll(ctx, "u1", "p1")
	if err != nil || len(all) != 3 {
		t.Fatalf("ListActiveAll = %v, %v", peFactIDs(all), err)
	}

	// ListActiveByPersonIDs
	if m, err := repo.ListActiveByPersonIDs(ctx, "u1", nil, 2); err != nil || len(m) != 0 {
		t.Fatalf("空 personIDs 应空 map: %v %v", m, err)
	}
	if m, err := repo.ListActiveByPersonIDs(ctx, "u1", []string{"p1"}, 0); err != nil || len(m) != 0 {
		t.Fatalf("perPerson<=0 应空 map: %v %v", m, err)
	}
	m, err := repo.ListActiveByPersonIDs(ctx, "u1", []string{"p1", "p2", "p3"}, 2)
	if err != nil {
		t.Fatalf("ListActiveByPersonIDs: %v", err)
	}
	if got := peFactIDs(m["p1"]); len(got) != 2 || got[0] != "f3" || got[1] != "f2" {
		t.Fatalf("p1 前 2 条 = %v", got)
	}
	if got := peFactIDs(m["p2"]); len(got) != 1 || got[0] != "f5" {
		t.Fatalf("p2 facts = %v", got)
	}
	if len(m["p3"]) != 0 {
		t.Fatalf("p3 应为空: %v", peFactIDs(m["p3"]))
	}

	// CountActive
	if n, err := repo.CountActive(ctx, "u1", "p1"); err != nil || n != 3 {
		t.Fatalf("CountActive = %d, %v", n, err)
	}
	if n, err := repo.CountActive(ctx, "u1", "p3"); err != nil || n != 0 {
		t.Fatalf("无 fact 的 person CountActive = %d, %v", n, err)
	}

	// CountAllByPersonIDs
	if m, err := repo.CountAllByPersonIDs(ctx, "u1", nil); err != nil || len(m) != 0 {
		t.Fatalf("空 ids 应空 map: %v %v", m, err)
	}
	counts, err := repo.CountAllByPersonIDs(ctx, "u1", []string{"p1", "p2", "p3"})
	if err != nil {
		t.Fatalf("CountAllByPersonIDs: %v", err)
	}
	if counts["p1"] != 3 || counts["p2"] != 1 || counts["p3"] != 0 {
		t.Fatalf("CountAllByPersonIDs = %v", counts)
	}

	// 错误分支
	closedDB := newSvcTestDB(t, &model.PersonFact{})
	closedRepo := NewPersonFactRepo(closedDB)
	peCloseDB(t, closedDB)
	if _, err := closedRepo.ListActiveByPerson(ctx, "u1", "p1", 10, 0); err == nil {
		t.Fatal("ListActiveByPerson 应报错")
	}
	if _, err := closedRepo.ListActiveRecent(ctx, "u1", "p1", 1); err == nil {
		t.Fatal("ListActiveRecent 应报错")
	}
	if _, err := closedRepo.ListActiveAll(ctx, "u1", "p1"); err == nil {
		t.Fatal("ListActiveAll 应报错")
	}
	if _, err := closedRepo.ListActiveByPersonIDs(ctx, "u1", []string{"p1"}, 1); err == nil {
		t.Fatal("ListActiveByPersonIDs 应报错")
	}
	if _, err := closedRepo.CountActive(ctx, "u1", "p1"); err == nil {
		t.Fatal("CountActive 应报错")
	}
	if _, err := closedRepo.CountAllByPersonIDs(ctx, "u1", []string{"p1"}); err == nil {
		t.Fatal("CountAllByPersonIDs 应报错")
	}
}

func TestPersonFactRepo_CursorPagination(t *testing.T) {
	repo, db := peSetupFactRepo(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)

	// 同 said_at + 较早 said_at 混排：f5(t0), f4(t0), f3(t0-1h), f2(t0-2h), f1(t0-2h)
	peCreateFact(t, db, model.PersonFact{ID: "f1", UserID: "u1", PersonID: "p1", Quote: "q1", SourceID: "s1", SaidAt: t0.Add(-2 * time.Hour)})
	peCreateFact(t, db, model.PersonFact{ID: "f2", UserID: "u1", PersonID: "p1", Quote: "q2", SourceID: "s2", SaidAt: t0.Add(-2 * time.Hour)})
	peCreateFact(t, db, model.PersonFact{ID: "f3", UserID: "u1", PersonID: "p1", Quote: "q3", SourceID: "s3", SaidAt: t0.Add(-time.Hour)})
	peCreateFact(t, db, model.PersonFact{ID: "f4", UserID: "u1", PersonID: "p1", Quote: "q4", SourceID: "s4", SaidAt: t0})
	peCreateFact(t, db, model.PersonFact{ID: "f5", UserID: "u1", PersonID: "p1", Quote: "q5", SourceID: "s5", SaidAt: t0})
	peCreateFact(t, db, model.PersonFact{ID: "f6", UserID: "u1", PersonID: "p1", Quote: "q6", SourceID: "s6", SaidAt: t0, Status: model.PersonFactStatusReplaced})
	peCreateFact(t, db, model.PersonFact{ID: "f7", UserID: "u2", PersonID: "p1", Quote: "q7", SourceID: "s7", SaidAt: t0})

	// limit<=0 默认 20：返回全部 5 条 active，顺序正确
	all, next, err := repo.ListActiveByCursor(ctx, "u1", "p1", "   ", 0)
	if err != nil || next != "" {
		t.Fatalf("首页: next=%q err=%v", next, err)
	}
	if got := peFactIDs(all); len(got) != 5 || got[0] != "f5" || got[1] != "f4" || got[2] != "f3" || got[3] != "f2" || got[4] != "f1" {
		t.Fatalf("游标首页顺序 = %v", got)
	}

	// limit=2 翻页：每页 2 / 2 / 1，最后 next 为空
	seen := []string{}
	cursor := ""
	pages := 0
	for {
		page, nextCursor, err := repo.ListActiveByCursor(ctx, "u1", "p1", cursor, 2)
		if err != nil {
			t.Fatalf("翻页第 %d 页: %v", pages, err)
		}
		pages++
		seen = append(seen, peFactIDs(page)...)
		if nextCursor == "" {
			break
		}
		cursor = nextCursor
		if pages > 5 {
			t.Fatal("翻页未收敛")
		}
	}
	if pages != 3 {
		t.Fatalf("页数 = %d, want 3", pages)
	}
	if strings.Join(seen, ",") != "f5,f4,f3,f2,f1" {
		t.Fatalf("翻页汇总顺序 = %v", seen)
	}

	// 恰好整页：limit=5 时剩余正好 5 条，无下一页游标
	page, next, err := repo.ListActiveByCursor(ctx, "u1", "p1", "", 5)
	if err != nil || len(page) != 5 || next != "" {
		t.Fatalf("整页边界: len=%d next=%q err=%v", len(page), next, err)
	}

	// 游标编解码 round-trip
	c1 := encodeFactCursor(model.PersonFact{SaidAt: t0, ID: "f5"})
	dt, id, err := decodeFactCursor("  " + c1 + "  ")
	if err != nil || !dt.Equal(t0) || id != "f5" {
		t.Fatalf("decodeFactCursor = %v, %q, %v", dt, id, err)
	}

	// 非法游标
	bad := []string{
		"!!!not-base64",
		base64.RawURLEncoding.EncodeToString([]byte("no-separator")),
		base64.RawURLEncoding.EncodeToString([]byte("|id")),
		base64.RawURLEncoding.EncodeToString([]byte("2026-12-27T10:00:00Z|")),
		base64.RawURLEncoding.EncodeToString([]byte("|")),
		base64.RawURLEncoding.EncodeToString([]byte("bad-time|id")),
	}
	for _, cur := range bad {
		if _, _, err := repo.ListActiveByCursor(ctx, "u1", "p1", cur, 2); err == nil {
			t.Errorf("非法游标 %q 应报错", cur)
		}
	}
	if _, _, err := decodeFactCursor("@@"); err == nil {
		t.Fatal("decodeFactCursor 非法 base64 应报错")
	}

	// 错误分支
	closedDB := newSvcTestDB(t, &model.PersonFact{})
	closedRepo := NewPersonFactRepo(closedDB)
	peCloseDB(t, closedDB)
	if _, _, err := closedRepo.ListActiveByCursor(ctx, "u1", "p1", "", 2); err == nil {
		t.Fatal("关闭连接后 ListActiveByCursor 应报错")
	}
}

func TestPersonFactRepo_DeleteBySourceConvs(t *testing.T) {
	repo, db := peSetupFactRepo(t)
	ctx := context.Background()
	peCreateFact(t, db, model.PersonFact{ID: "f1", UserID: "u1", PersonID: "p1", Quote: "q1", SourceID: "s1", SourceConvID: peStrPtr("c1")})
	peCreateFact(t, db, model.PersonFact{ID: "f2", UserID: "u1", PersonID: "p1", Quote: "q2", SourceID: "s2", SourceConvID: peStrPtr("c2")})
	peCreateFact(t, db, model.PersonFact{ID: "f3", UserID: "u1", PersonID: "p2", Quote: "q3", SourceID: "s3", SourceConvID: peStrPtr("c1")})
	peCreateFact(t, db, model.PersonFact{ID: "f4", UserID: "u1", PersonID: "p2", Quote: "q4", SourceID: "s4", SourceConvID: peStrPtr("c3")})
	peCreateFact(t, db, model.PersonFact{ID: "f5", UserID: "u1", PersonID: "p1", Quote: "q5", SourceID: "s5"})
	peCreateFact(t, db, model.PersonFact{ID: "f6", UserID: "u2", PersonID: "p9", Quote: "q6", SourceID: "s6", SourceConvID: peStrPtr("c1")})

	if ids, n, err := repo.DeleteBySourceConvs(ctx, "u1", nil); err != nil || len(ids) != 0 || n != 0 {
		t.Fatalf("空 scope 应 no-op: %v %d %v", ids, n, err)
	}

	pids, n, err := repo.DeleteBySourceConvs(ctx, "u1", []string{"c1", "c2"})
	if err != nil {
		t.Fatalf("DeleteBySourceConvs: %v", err)
	}
	if n != 3 {
		t.Fatalf("删除行数 = %d, want 3", n)
	}
	if !peEqualStringSets(pids, []string{"p1", "p2"}) {
		t.Fatalf("受影响 personIDs = %v", pids)
	}
	for _, id := range []string{"f1", "f2", "f3"} {
		if got, _ := repo.FindFactByID(ctx, "u1", id); got != nil {
			t.Errorf("%s 应被硬删", id)
		}
	}
	for _, check := range []struct{ user, id string }{{"u1", "f4"}, {"u1", "f5"}, {"u2", "f6"}} {
		if got, _ := repo.FindFactByID(ctx, check.user, check.id); got == nil {
			t.Errorf("%s/%s 不应被删", check.user, check.id)
		}
	}

	// 再次调用无命中
	pids, n, err = repo.DeleteBySourceConvs(ctx, "u1", []string{"c1", "c2"})
	if err != nil || len(pids) != 0 || n != 0 {
		t.Fatalf("二次清理应 no-op: %v %d %v", pids, n, err)
	}

	// 错误分支：连接关闭（事务外失败）
	closedDB := newSvcTestDB(t, &model.PersonFact{})
	closedRepo := NewPersonFactRepo(closedDB)
	peCloseDB(t, closedDB)
	if _, _, err := closedRepo.DeleteBySourceConvs(ctx, "u1", []string{"c1"}); err == nil {
		t.Fatal("关闭连接后 DeleteBySourceConvs 应报错")
	}

	// 事务内查询失败（表缺失）
	noTableDB := newSvcTestDB(t, &model.PersonFact{})
	noTableRepo := NewPersonFactRepo(noTableDB)
	if err := noTableDB.Migrator().DropTable(&model.PersonFact{}); err != nil {
		t.Fatalf("drop table: %v", err)
	}
	if _, _, err := noTableRepo.DeleteBySourceConvs(ctx, "u1", []string{"c1"}); err == nil || !strings.Contains(err.Error(), "delete person facts by source convs") {
		t.Fatalf("事务内查询错误包装: %v", err)
	}

	// 事务内删除失败（触发器中止）
	delErrDB := newSvcTestDB(t, &model.PersonFact{})
	delErrRepo := NewPersonFactRepo(delErrDB)
	peCreateFact(t, delErrDB, model.PersonFact{ID: "d1", UserID: "u1", PersonID: "p1", Quote: "q", SourceID: "s1", SourceConvID: peStrPtr("c1")})
	if err := delErrDB.Exec(`CREATE TRIGGER pe_fact_delete_abort BEFORE DELETE ON person_facts BEGIN SELECT RAISE(ABORT, 'del boom'); END`).Error; err != nil {
		t.Fatalf("trigger: %v", err)
	}
	if _, _, err := delErrRepo.DeleteBySourceConvs(ctx, "u1", []string{"c1"}); err == nil || !strings.Contains(err.Error(), "del boom") {
		t.Fatalf("事务内删除错误应返回: %v", err)
	}
}

func TestPersonFactRepo_MoveFactsToKeepTx(t *testing.T) {
	repo, db := peSetupFactRepo(t)

	// keep 卡：k1
	peCreateFact(t, db, model.PersonFact{ID: "k1", UserID: "u1", PersonID: "keep", Quote: "原话一", QuoteHash: PersonQuoteHash("原话一"), SourceID: "m1"})
	// merge 卡：m1 冲突（同 source_type/source_id/quote_hash），m2 应搬，m3 removed 忽略
	peCreateFact(t, db, model.PersonFact{ID: "m1", UserID: "u1", PersonID: "merge", Quote: "原话一", QuoteHash: PersonQuoteHash("原话一"), SourceID: "m1"})
	peCreateFact(t, db, model.PersonFact{ID: "m2", UserID: "u1", PersonID: "merge", Quote: "原话二", QuoteHash: PersonQuoteHash("原话二"), SourceID: "m2"})
	peCreateFact(t, db, model.PersonFact{ID: "m3", UserID: "u1", PersonID: "merge", Quote: "原话三", QuoteHash: PersonQuoteHash("原话三"), SourceID: "m3", Status: model.PersonFactStatusRemoved})
	// 其他 user 的 merge 卡 fact 不受影响
	peCreateFact(t, db, model.PersonFact{ID: "m4", UserID: "u2", PersonID: "merge", Quote: "别人原话", QuoteHash: PersonQuoteHash("别人原话"), SourceID: "m4"})

	err := db.Transaction(func(tx *gorm.DB) error {
		moved, conflicts, err := repo.MoveFactsToKeepTx(tx, "u1", "keep", "merge")
		if err != nil {
			return err
		}
		if moved != 1 || conflicts != 1 {
			t.Fatalf("MoveFactsToKeepTx = moved %d conflicts %d, want 1/1", moved, conflicts)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("tx: %v", err)
	}

	var k1, m1, m2, m3, m4 model.PersonFact
	for _, dst := range []struct {
		id  string
		out *model.PersonFact
	}{{"k1", &k1}, {"m1", &m1}, {"m2", &m2}, {"m3", &m3}, {"m4", &m4}} {
		if err := db.Where("id = ?", dst.id).First(dst.out).Error; err != nil {
			t.Fatalf("load %s: %v", dst.id, err)
		}
	}
	if k1.PersonID != "keep" || k1.Status != model.PersonFactStatusActive {
		t.Fatalf("保留卡 k1 不应变动: %+v", k1)
	}
	if m1.Status != model.PersonFactStatusRemoved || m1.PersonID != "merge" {
		t.Fatalf("冲突 fact m1 应标 removed 且保持原 person_id: %+v", m1)
	}
	if m2.PersonID != "keep" || m2.Status != model.PersonFactStatusActive {
		t.Fatalf("m2 应搬到 keep: %+v", m2)
	}
	if m3.Status != model.PersonFactStatusRemoved || m3.PersonID != "merge" {
		t.Fatalf("已 removed 的 m3 不应被搬: %+v", m3)
	}
	if m4.UserID != "u2" || m4.PersonID != "merge" || m4.Status != model.PersonFactStatusActive {
		t.Fatalf("其他 user m4 不应受影响: %+v", m4)
	}

	// 去重：merge 卡本身出现重复键（跨 key 与已搬行冲突? 通过把 m2 搬走后再次调用验证 keepKeys 包含已搬行）
	peCreateFact(t, db, model.PersonFact{ID: "m5", UserID: "u1", PersonID: "merge", Quote: "原话二", QuoteHash: PersonQuoteHash("原话二"), SourceID: "m2"})
	// 但唯一键 (person_id, source_type, source_id, quote_hash) 在 merge 卡上允许 m5，因为 m2 已搬走
	err = db.Transaction(func(tx *gorm.DB) error {
		moved, conflicts, err := repo.MoveFactsToKeepTx(tx, "u1", "keep", "merge")
		if err != nil {
			return err
		}
		if moved != 0 || conflicts != 1 {
			t.Fatalf("二次合并 = moved %d conflicts %d, want 0/1", moved, conflicts)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("tx2: %v", err)
	}
	var m5 model.PersonFact
	if err := db.Where("id = ?", "m5").First(&m5).Error; err != nil {
		t.Fatalf("load m5: %v", err)
	}
	if m5.Status != model.PersonFactStatusRemoved {
		t.Fatalf("m5 与已搬入的 m2 键冲突应标 removed: %+v", m5)
	}

	// 错误分支：merge 卡 active facts 查询失败（第 2 次查询注入错误）
	cbDB := newSvcTestDB(t, &model.PersonFact{})
	cbRepo := NewPersonFactRepo(cbDB)
	peCreateFact(t, cbDB, model.PersonFact{ID: "cbk", UserID: "u1", PersonID: "keep", Quote: "k", SourceID: "sk"})
	peCreateFact(t, cbDB, model.PersonFact{ID: "cbm", UserID: "u1", PersonID: "merge", Quote: "m", SourceID: "sm"})
	queries := 0
	if err := cbDB.Callback().Query().Before("gorm:query").Register("pe_fail_second_fact_query", func(tx *gorm.DB) {
		queries++
		if queries == 2 {
			tx.AddError(errors.New("second fact query boom"))
		}
	}); err != nil {
		t.Fatalf("register callback: %v", err)
	}
	if _, _, err := cbRepo.MoveFactsToKeepTx(cbDB, "u1", "keep", "merge"); err == nil || !strings.Contains(err.Error(), "second fact query boom") {
		t.Fatalf("merge facts 查询失败应返回错误: %v", err)
	}

	// 错误分支：关闭连接（ListActiveByPersonTx 失败）
	closedDB := newSvcTestDB(t, &model.PersonFact{})
	closedRepo := NewPersonFactRepo(closedDB)
	peCloseDB(t, closedDB)
	if _, _, err := closedRepo.MoveFactsToKeepTx(closedDB, "u1", "keep", "merge"); err == nil {
		t.Fatal("关闭连接后 MoveFactsToKeepTx 应报错")
	}

	// 错误分支：搬移 update 失败（触发器中止）
	errDB := newSvcTestDB(t, &model.PersonFact{})
	errRepo := NewPersonFactRepo(errDB)
	peCreateFact(t, errDB, model.PersonFact{ID: "mk", UserID: "u1", PersonID: "keep", Quote: "k", SourceID: "sk"})
	peCreateFact(t, errDB, model.PersonFact{ID: "mm", UserID: "u1", PersonID: "merge", Quote: "m", SourceID: "sm"})
	if err := errDB.Exec(`CREATE TRIGGER pe_fact_move_abort BEFORE UPDATE ON person_facts WHEN NEW.person_id = 'keep' BEGIN SELECT RAISE(ABORT, 'move boom'); END`).Error; err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	if _, _, err := errRepo.MoveFactsToKeepTx(errDB, "u1", "keep", "merge"); err == nil {
		t.Fatal("搬移 update 失败应报错")
	}

	// 错误分支：冲突标 removed update 失败（触发器中止）
	conflictDB := newSvcTestDB(t, &model.PersonFact{})
	conflictRepo := NewPersonFactRepo(conflictDB)
	peCreateFact(t, conflictDB, model.PersonFact{ID: "ck", UserID: "u1", PersonID: "keep", Quote: "same", SourceID: "s"})
	peCreateFact(t, conflictDB, model.PersonFact{ID: "cm", UserID: "u1", PersonID: "merge", Quote: "same", SourceID: "s"})
	if err := conflictDB.Exec(`CREATE TRIGGER pe_fact_conflict_abort BEFORE UPDATE ON person_facts WHEN NEW.status = 'removed' BEGIN SELECT RAISE(ABORT, 'conflict boom'); END`).Error; err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	if _, _, err := conflictRepo.MoveFactsToKeepTx(conflictDB, "u1", "keep", "merge"); err == nil {
		t.Fatal("冲突标 removed update 失败应报错")
	}
}
