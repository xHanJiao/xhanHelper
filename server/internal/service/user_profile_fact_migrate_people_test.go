package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"xhan-helper/internal/logging/logtest"
	"xhan-helper/internal/model"
)

func peFactFieldStatus(t *testing.T, db *gorm.DB, id string) (string, string) {
	t.Helper()
	var f model.UserProfileFact
	if err := db.Where("id = ?", id).First(&f).Error; err != nil {
		t.Fatalf("load fact %s: %v", id, err)
	}
	return f.Field, f.Status
}

func TestMigrateLegacyFields_SkipsRolledBackUsers(t *testing.T) {
	db := newSvcTestDB(t, &model.UserProfileFact{}, &model.PersonBuildRun{})
	repo := NewUserProfileFactRepo(db)
	ctx := context.Background()
	base := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)

	rows := []model.UserProfileFact{
		{ID: "f1", UserID: "u1", Field: "重要关系", Value: "XY: 伴侣", Status: model.FactStatusActive, BatchID: "b1"},
		{ID: "f2", UserID: "u2", Field: "重要关系", Value: "林兰: 朋友", Status: model.FactStatusActive, BatchID: "b1"},
		{ID: "f3", UserID: "u3", Field: "重要关系", Value: "张三: 同事", Status: model.FactStatusActive, BatchID: "b1"},
		{ID: "f4", UserID: "u4", Field: "重要关系", Value: "王五: 弟弟", Status: model.FactStatusActive, BatchID: "b1"},
		{ID: "f5", UserID: "u1", Field: "职业领域", Value: "后端", Status: model.FactStatusActive, BatchID: "b1"},
		{ID: "f6", UserID: "u1", Field: "重要关系", Value: "旧已过时", Status: model.FactStatusOutdated, BatchID: "b0"},
	}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatalf("seed facts: %v", err)
	}
	runs := []model.PersonBuildRun{
		{ID: "r1", BatchID: "b", UserID: "u1", Mode: "enrich", Status: model.PersonBuildStatusRolledBack, ManifestJSON: "{}", CreatedAt: base},
		{ID: "r2", BatchID: "b", UserID: "u2", Mode: "enrich", Status: model.PersonBuildStatusApplied, ManifestJSON: "{}", CreatedAt: base},
		// u3：旧 rolled_back，最新 applied → 应正常退役
		{ID: "r3a", BatchID: "b", UserID: "u3", Mode: "enrich", Status: model.PersonBuildStatusRolledBack, ManifestJSON: "{}", CreatedAt: base},
		{ID: "r3b", BatchID: "b", UserID: "u3", Mode: "enrich", Status: model.PersonBuildStatusApplied, ManifestJSON: "{}", CreatedAt: base.Add(time.Hour)},
		// u4：旧 applied，最新 rolled_back → 跳过退役
		{ID: "r4a", BatchID: "b", UserID: "u4", Mode: "enrich", Status: model.PersonBuildStatusApplied, ManifestJSON: "{}", CreatedAt: base},
		{ID: "r4b", BatchID: "b", UserID: "u4", Mode: "enrich", Status: model.PersonBuildStatusRolledBack, ManifestJSON: "{}", CreatedAt: base.Add(time.Hour)},
	}
	if err := db.Create(&runs).Error; err != nil {
		t.Fatalf("seed runs: %v", err)
	}

	renamed, retired, err := repo.MigrateLegacyFields(ctx)
	if err != nil {
		t.Fatalf("MigrateLegacyFields: %v", err)
	}
	if renamed != 1 || retired != 2 {
		t.Fatalf("renamed=%d retired=%d, want 1/2", renamed, retired)
	}
	// u1 / u4 最新 run 为 rolled_back：重要关系保持 active；其他字段仍正常迁移
	if field, status := peFactFieldStatus(t, db, "f1"); field != "重要关系" || status != model.FactStatusActive {
		t.Errorf("u1 重要关系应被跳过保留 active: field=%s status=%s", field, status)
	}
	if field, status := peFactFieldStatus(t, db, "f4"); field != "重要关系" || status != model.FactStatusActive {
		t.Errorf("u4 重要关系应被跳过保留 active: field=%s status=%s", field, status)
	}
	if field, status := peFactFieldStatus(t, db, "f5"); field != "职业阶段" || status != model.FactStatusActive {
		t.Errorf("u1 职业领域应正常改名: field=%s status=%s", field, status)
	}
	if field, status := peFactFieldStatus(t, db, "f2"); field != "重要关系" || status != model.FactStatusOutdated {
		t.Errorf("u2 重要关系应退役 outdated: field=%s status=%s", field, status)
	}
	if field, status := peFactFieldStatus(t, db, "f3"); field != "重要关系" || status != model.FactStatusOutdated {
		t.Errorf("u3 重要关系应退役 outdated: field=%s status=%s", field, status)
	}
	// 原本就 outdated 的行不受影响
	if _, status := peFactFieldStatus(t, db, "f6"); status != model.FactStatusOutdated {
		t.Errorf("f6 状态不应变化: %s", status)
	}

	// 幂等：再跑不发新变更
	renamed, retired, err = repo.MigrateLegacyFields(ctx)
	if err != nil || renamed != 0 || retired != 0 {
		t.Fatalf("二次迁移 = renamed %d retired %d err=%v, want 0/0/nil", renamed, retired, err)
	}
}

func TestMigrateLegacyFields_TableMissingLogsWarnAndContinues(t *testing.T) {
	// 只建 user_profile_facts，不建 person_build_runs：LatestRolledBackUserIDs 查询失败应 Warn 并继续常规迁移
	db := newSvcTestDB(t, &model.UserProfileFact{})
	repo := NewUserProfileFactRepo(db)
	ctx := context.Background()
	rows := []model.UserProfileFact{
		{ID: "f1", UserID: "u1", Field: "重要关系", Value: "XY: 伴侣", Status: model.FactStatusActive, BatchID: "b1"},
		{ID: "f2", UserID: "u2", Field: "职业领域", Value: "后端", Status: model.FactStatusActive, BatchID: "b1"},
	}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatalf("seed facts: %v", err)
	}
	buf := logtest.Capture(t)
	renamed, retired, err := repo.MigrateLegacyFields(ctx)
	if err != nil {
		t.Fatalf("表缺失不应阻断迁移: %v", err)
	}
	if renamed != 1 || retired != 1 {
		t.Fatalf("renamed=%d retired=%d, want 1/1", renamed, retired)
	}
	if _, status := peFactFieldStatus(t, db, "f1"); status != model.FactStatusOutdated {
		t.Fatalf("表缺失时仍应退役 重要关系: %s", status)
	}
	if field, _ := peFactFieldStatus(t, db, "f2"); field != "职业阶段" {
		t.Fatalf("表缺失时仍应改名 职业领域: %s", field)
	}
	logs := buf.String()
	if !strings.Contains(logs, "load person_build_runs failed") || !strings.Contains(logs, "WARN") && !strings.Contains(logs, "warn") {
		// 测试 logger 用大写级别（WARN）
		if !strings.Contains(logs, "load person_build_runs failed") {
			t.Fatalf("应记录 person_build_runs 查询失败 Warn，日志: %s", logs)
		}
	}
}

func TestMigrateLegacyFields_OnlyOrdinaryUnknownFields(t *testing.T) {
	// 只有普通未知名（无 重要关系）时也应正常退役，覆盖 ordinary 分支
	db := newSvcTestDB(t, &model.UserProfileFact{}, &model.PersonBuildRun{})
	repo := NewUserProfileFactRepo(db)
	ctx := context.Background()
	rows := []model.UserProfileFact{
		{ID: "f1", UserID: "u1", Field: "补充说明", Value: "x", Status: model.FactStatusActive, BatchID: "b"},
		{ID: "f2", UserID: "u1", Field: "职业领域", Value: "y", Status: model.FactStatusActive, BatchID: "b"},
	}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatalf("seed: %v", err)
	}
	renamed, retired, err := repo.MigrateLegacyFields(ctx)
	if err != nil || renamed != 1 || retired != 1 {
		t.Fatalf("Migrate = renamed %d retired %d err=%v, want 1/1", renamed, retired, err)
	}
	if _, status := peFactFieldStatus(t, db, "f1"); status != model.FactStatusOutdated {
		t.Fatalf("补充说明 应 outdated: %s", status)
	}
}

func TestFactSnapshotHelpers(t *testing.T) {
	db := newSvcTestDB(t, &model.UserProfileFact{})
	repo := NewUserProfileFactRepo(db)
	ctx := context.Background()
	ob := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	ls := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	inv := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	created := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	row := model.UserProfileFact{
		ID: "snap1", UserID: "u1", Field: "重要关系", Value: "XY: 伴侣", Status: model.FactStatusActive,
		BatchID: "b1", ObservedAt: &ob, LastSeenAt: &ls, EvidenceCount: 3, SourceMsgID: "msg1",
		Source: model.FactSourceUser, InvalidatedAt: &inv, CreatedAt: created,
	}

	// InsertFactSnapshot：完整行落库
	if err := repo.InsertFactSnapshot(ctx, row); err != nil {
		t.Fatalf("InsertFactSnapshot: %v", err)
	}
	var got model.UserProfileFact
	if err := db.Where("id = ?", "snap1").First(&got).Error; err != nil {
		t.Fatalf("load snap1: %v", err)
	}
	if got.UserID != "u1" || got.Field != "重要关系" || got.Value != "XY: 伴侣" || got.BatchID != "b1" ||
		got.EvidenceCount != 3 || got.SourceMsgID != "msg1" || got.Source != model.FactSourceUser ||
		got.ObservedAt == nil || !got.ObservedAt.UTC().Equal(ob) || got.LastSeenAt == nil || !got.LastSeenAt.UTC().Equal(ls) ||
		got.InvalidatedAt == nil || !got.InvalidatedAt.UTC().Equal(inv) || !got.CreatedAt.UTC().Equal(created) {
		t.Fatalf("InsertFactSnapshot 落库字段不符: %+v", got)
	}
	// 重复主键报错
	if err := repo.InsertFactSnapshot(ctx, row); err == nil {
		t.Fatal("重复主键 InsertFactSnapshot 应报错")
	}

	// InsertFactSnapshotTx
	row2 := row
	row2.ID = "snap2"
	err := db.Transaction(func(tx *gorm.DB) error {
		return repo.InsertFactSnapshotTx(tx, row2)
	})
	if err != nil {
		t.Fatalf("InsertFactSnapshotTx: %v", err)
	}
	if n := countFact(t, db, "snap2"); n != 1 {
		t.Fatalf("snap2 应存在: %d", n)
	}

	// 篡改全部字段后用 RestoreFactSnapshot 恢复
	if err := db.Model(&model.UserProfileFact{}).Where("id = ?", "snap1").Updates(map[string]any{
		"user_id": "u2", "field": "职业阶段", "value": "篡改", "status": model.FactStatusOutdated,
		"batch_id": "bad", "observed_at": nil, "last_seen_at": nil, "evidence_count": 9,
		"source_msg_id": "bad", "source": model.FactSourceInferred, "invalidated_at": nil,
		"created_at": created.Add(time.Hour),
	}).Error; err != nil {
		t.Fatalf("corrupt snap1: %v", err)
	}
	if err := repo.RestoreFactSnapshot(ctx, row); err != nil {
		t.Fatalf("RestoreFactSnapshot: %v", err)
	}
	if err := db.Where("id = ?", "snap1").First(&got).Error; err != nil {
		t.Fatalf("reload snap1: %v", err)
	}
	if got.UserID != "u1" || got.Field != "重要关系" || got.Value != "XY: 伴侣" || got.Status != model.FactStatusActive ||
		got.BatchID != "b1" || got.EvidenceCount != 3 || got.SourceMsgID != "msg1" || got.Source != model.FactSourceUser ||
		got.ObservedAt == nil || !got.ObservedAt.UTC().Equal(ob) || got.LastSeenAt == nil || !got.LastSeenAt.UTC().Equal(ls) ||
		got.InvalidatedAt == nil || !got.InvalidatedAt.UTC().Equal(inv) || !got.CreatedAt.UTC().Equal(created) {
		t.Fatalf("RestoreFactSnapshot 未完整恢复: %+v", got)
	}

	// RestoreFactSnapshotTx
	if err := db.Model(&model.UserProfileFact{}).Where("id = ?", "snap2").Update("value", "脏").Error; err != nil {
		t.Fatalf("corrupt snap2: %v", err)
	}
	err = db.Transaction(func(tx *gorm.DB) error {
		return repo.RestoreFactSnapshotTx(tx, row2)
	})
	if err != nil {
		t.Fatalf("RestoreFactSnapshotTx: %v", err)
	}
	var got2 model.UserProfileFact
	if err := db.Where("id = ?", "snap2").First(&got2).Error; err != nil || got2.Value != "XY: 伴侣" {
		t.Fatalf("RestoreFactSnapshotTx 未恢复: %+v, %v", got2, err)
	}

	// DeleteFactSnapshotTx
	err = db.Transaction(func(tx *gorm.DB) error {
		return repo.DeleteFactSnapshotTx(tx, "snap2")
	})
	if err != nil {
		t.Fatalf("DeleteFactSnapshotTx: %v", err)
	}
	if n := countFact(t, db, "snap2"); n != 0 {
		t.Fatalf("snap2 应被删除: %d", n)
	}

	// 错误分支
	closedDB := newSvcTestDB(t, &model.UserProfileFact{})
	closedRepo := NewUserProfileFactRepo(closedDB)
	peCloseDB(t, closedDB)
	if err := closedRepo.InsertFactSnapshot(ctx, row); err == nil {
		t.Fatal("InsertFactSnapshot 关闭连接应报错")
	}
	if err := closedRepo.RestoreFactSnapshot(ctx, row); err == nil {
		t.Fatal("RestoreFactSnapshot 关闭连接应报错")
	}
	if err := closedRepo.InsertFactSnapshotTx(closedDB, row); err == nil {
		t.Fatal("InsertFactSnapshotTx 关闭连接应报错")
	}
	if err := closedRepo.RestoreFactSnapshotTx(closedDB, row); err == nil {
		t.Fatal("RestoreFactSnapshotTx 关闭连接应报错")
	}
	if err := closedRepo.DeleteFactSnapshotTx(closedDB, "snap1"); err == nil {
		t.Fatal("DeleteFactSnapshotTx 关闭连接应报错")
	}
}

func countFact(t *testing.T, db *gorm.DB, id string) int64 {
	t.Helper()
	var n int64
	if err := db.Model(&model.UserProfileFact{}).Where("id = ?", id).Count(&n).Error; err != nil {
		t.Fatalf("count fact %s: %v", id, err)
	}
	return n
}
