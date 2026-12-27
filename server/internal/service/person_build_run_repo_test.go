package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"xhan-helper/internal/model"
)

func peSetupBuildRunRepo(t *testing.T) (*PersonBuildRunRepo, *gorm.DB) {
	t.Helper()
	db := newSvcTestDB(t, &model.PersonBuildRun{})
	return NewPersonBuildRunRepo(db), db
}

func TestPersonBuildRunRepo_CreateFind(t *testing.T) {
	repo, db := peSetupBuildRunRepo(t)
	ctx := context.Background()

	run := &model.PersonBuildRun{
		ID: "r1", BatchID: "b1", UserID: "u1", Mode: "enrich",
		Status: model.PersonBuildStatusApplied, ManifestJSON: "{}",
	}
	if err := repo.Create(ctx, run); err != nil {
		t.Fatalf("Create: %v", err)
	}
	got, err := repo.FindByID(ctx, "r1")
	if err != nil || got == nil || got.UserID != "u1" || got.BatchID != "b1" || got.Status != model.PersonBuildStatusApplied {
		t.Fatalf("FindByID = %+v err=%v", got, err)
	}
	if got, err := repo.FindByID(ctx, ""); err != nil || got != nil {
		t.Fatalf("空 id 应 nil: %+v %v", got, err)
	}
	if got, err := repo.FindByID(ctx, "missing"); err != nil || got != nil {
		t.Fatalf("不存在应 nil: %+v %v", got, err)
	}
	// CreateTx
	err = db.Transaction(func(tx *gorm.DB) error {
		return repo.CreateTx(tx, &model.PersonBuildRun{
			ID: "r2", BatchID: "b1", UserID: "u2", Mode: "profile-only",
			Status: model.PersonBuildStatusApplied, ManifestJSON: "{}",
		})
	})
	if err != nil {
		t.Fatalf("CreateTx: %v", err)
	}
	if got, _ := repo.FindByID(ctx, "r2"); got == nil || got.UserID != "u2" {
		t.Fatalf("CreateTx 未落库: %+v", got)
	}
	if repo.DB() != db {
		t.Fatal("DB() 应返回注入连接")
	}

	// 错误分支
	closedDB := newSvcTestDB(t, &model.PersonBuildRun{})
	closedRepo := NewPersonBuildRunRepo(closedDB)
	peCloseDB(t, closedDB)
	if _, err := closedRepo.FindByID(ctx, "r1"); err == nil || !strings.Contains(err.Error(), "find person build run") {
		t.Fatalf("FindByID 错误包装: %v", err)
	}
	if err := closedRepo.Create(ctx, run); err == nil {
		t.Fatal("Create 应报错")
	}
	if err := closedRepo.CreateTx(closedDB, run); err == nil {
		t.Fatal("CreateTx 应报错")
	}
}

func TestPersonBuildRunRepo_Lists(t *testing.T) {
	repo, db := peSetupBuildRunRepo(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)

	rows := []model.PersonBuildRun{
		{ID: "r1", BatchID: "b1", UserID: "u1", Mode: "enrich", Status: model.PersonBuildStatusApplied, ManifestJSON: "1", CreatedAt: base},
		{ID: "r2", BatchID: "b1", UserID: "u2", Mode: "enrich", Status: model.PersonBuildStatusApplied, ManifestJSON: "2", CreatedAt: base.Add(time.Hour)},
		{ID: "r3", BatchID: "b2", UserID: "u1", Mode: "profile-only", Status: model.PersonBuildStatusApplied, ManifestJSON: "3", CreatedAt: base.Add(2 * time.Hour)},
		{ID: "r4", BatchID: "b1", UserID: "u1", Mode: "enrich", Status: model.PersonBuildStatusApplied, ManifestJSON: "4", CreatedAt: base.Add(2 * time.Hour)},
	}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatalf("seed runs: %v", err)
	}
	// 同 created_at 用 id DESC 排序（r4 > r3）

	batch, err := repo.ListByBatch(ctx, "b1")
	if err != nil {
		t.Fatalf("ListByBatch: %v", err)
	}
	ids := make([]string, 0, len(batch))
	for _, r := range batch {
		ids = append(ids, r.ID)
	}
	if strings.Join(ids, ",") != "r1,r2,r4" {
		t.Fatalf("ListByBatch 排序 = %v", ids)
	}

	recent, err := repo.ListRecent(ctx, 0) // 默认 50
	if err != nil || len(recent) != 4 {
		t.Fatalf("ListRecent = %d, err=%v", len(recent), err)
	}
	if recent[0].ID != "r4" || recent[1].ID != "r3" || recent[2].ID != "r2" || recent[3].ID != "r1" {
		t.Fatalf("ListRecent 顺序 = %s,%s,%s,%s", recent[0].ID, recent[1].ID, recent[2].ID, recent[3].ID)
	}
	lim, err := repo.ListRecent(ctx, 2)
	if err != nil || len(lim) != 2 || lim[0].ID != "r4" || lim[1].ID != "r3" {
		t.Fatalf("ListRecent limit=2 = %v err=%v", lim, err)
	}

	byUser, err := repo.ListByUser(ctx, "u1", 0)
	if err != nil || len(byUser) != 3 {
		t.Fatalf("ListByUser = %d, err=%v", len(byUser), err)
	}
	if byUser[0].ID != "r4" || byUser[1].ID != "r3" || byUser[2].ID != "r1" {
		t.Fatalf("ListByUser 顺序 = %v", byUser)
	}
	byUserLim, err := repo.ListByUser(ctx, "u1", 1)
	if err != nil || len(byUserLim) != 1 || byUserLim[0].ID != "r4" {
		t.Fatalf("ListByUser limit=1 = %v err=%v", byUserLim, err)
	}
	if none, err := repo.ListByUser(ctx, "nobody", 10); err != nil || len(none) != 0 {
		t.Fatalf("无记录用户应空: %v %v", none, err)
	}

	// 错误分支
	closedDB := newSvcTestDB(t, &model.PersonBuildRun{})
	closedRepo := NewPersonBuildRunRepo(closedDB)
	peCloseDB(t, closedDB)
	if _, err := closedRepo.ListByBatch(ctx, "b1"); err == nil {
		t.Fatal("ListByBatch 应报错")
	}
	if _, err := closedRepo.ListRecent(ctx, 5); err == nil {
		t.Fatal("ListRecent 应报错")
	}
	if _, err := closedRepo.ListByUser(ctx, "u1", 5); err == nil {
		t.Fatal("ListByUser 应报错")
	}
}

func TestPersonBuildRunRepo_StatusAndManifestUpdates(t *testing.T) {
	repo, db := peSetupBuildRunRepo(t)
	ctx := context.Background()

	rows := []model.PersonBuildRun{
		{ID: "r1", BatchID: "b1", UserID: "u1", Mode: "enrich", Status: model.PersonBuildStatusApplied, ManifestJSON: "{}"},
		{ID: "r2", BatchID: "b1", UserID: "u2", Mode: "enrich", Status: model.PersonBuildStatusApplied, ManifestJSON: "{}"},
	}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatalf("seed: %v", err)
	}

	if err := repo.UpdateManifest(ctx, "r1", `{"a":1}`); err != nil {
		t.Fatalf("UpdateManifest: %v", err)
	}
	got, _ := repo.FindByID(ctx, "r1")
	if got.ManifestJSON != `{"a":1}` {
		t.Fatalf("UpdateManifest 未生效: %q", got.ManifestJSON)
	}
	err := db.Transaction(func(tx *gorm.DB) error {
		return repo.UpdateManifestTx(tx, "r2", `{"b":2}`)
	})
	if err != nil {
		t.Fatalf("UpdateManifestTx: %v", err)
	}
	got, _ = repo.FindByID(ctx, "r2")
	if got.ManifestJSON != `{"b":2}` {
		t.Fatalf("UpdateManifestTx 未生效: %q", got.ManifestJSON)
	}

	// MarkRolledBack: 仅 applied → rolled_back，写 rolled_back_at
	if err := repo.MarkRolledBack(ctx, "r1"); err != nil {
		t.Fatalf("MarkRolledBack: %v", err)
	}
	got, _ = repo.FindByID(ctx, "r1")
	if got.Status != model.PersonBuildStatusRolledBack || got.RolledBackAt == nil {
		t.Fatalf("MarkRolledBack 结果: %+v", got)
	}
	firstAt := *got.RolledBackAt
	// 已 rolled_back 再次调用不改变
	time.Sleep(5 * time.Millisecond)
	if err := repo.MarkRolledBack(ctx, "r1"); err != nil {
		t.Fatalf("二次 MarkRolledBack: %v", err)
	}
	got, _ = repo.FindByID(ctx, "r1")
	if !got.RolledBackAt.Equal(firstAt) {
		t.Fatalf("已 rolled_back 不应刷新时间: %v -> %v", firstAt, *got.RolledBackAt)
	}
	// 不存在的 run 静默 no-op（0 行）
	if err := repo.MarkRolledBack(ctx, "missing"); err != nil {
		t.Fatalf("missing MarkRolledBack: %v", err)
	}

	// MarkRolledBackTx
	err = db.Transaction(func(tx *gorm.DB) error {
		return repo.MarkRolledBackTx(tx, "r2")
	})
	if err != nil {
		t.Fatalf("MarkRolledBackTx: %v", err)
	}
	got, _ = repo.FindByID(ctx, "r2")
	if got.Status != model.PersonBuildStatusRolledBack || got.RolledBackAt == nil {
		t.Fatalf("MarkRolledBackTx 结果: %+v", got)
	}

	// 错误分支
	closedDB := newSvcTestDB(t, &model.PersonBuildRun{})
	closedRepo := NewPersonBuildRunRepo(closedDB)
	peCloseDB(t, closedDB)
	if err := closedRepo.UpdateManifest(ctx, "r1", "{}"); err == nil {
		t.Fatal("UpdateManifest 应报错")
	}
	if err := closedRepo.UpdateManifestTx(closedDB, "r1", "{}"); err == nil {
		t.Fatal("UpdateManifestTx 应报错")
	}
	if err := closedRepo.MarkRolledBack(ctx, "r1"); err == nil {
		t.Fatal("MarkRolledBack 应报错")
	}
	if err := closedRepo.MarkRolledBackTx(closedDB, "r1"); err == nil {
		t.Fatal("MarkRolledBackTx 应报错")
	}
}

func TestPersonBuildRunRepo_LatestStatusAndRolledBackUsers(t *testing.T) {
	repo, db := peSetupBuildRunRepo(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)

	if status, found, err := repo.LatestStatusByUser(ctx, "u1"); err != nil || found || status != "" {
		t.Fatalf("无记录用户 = %q,%v,%v", status, found, err)
	}

	rows := []model.PersonBuildRun{
		// u1: 最新 rolled_back
		{ID: "a1", BatchID: "b", UserID: "u1", Mode: "enrich", Status: model.PersonBuildStatusApplied, ManifestJSON: "{}", CreatedAt: base},
		{ID: "a2", BatchID: "b", UserID: "u1", Mode: "enrich", Status: model.PersonBuildStatusRolledBack, ManifestJSON: "{}", CreatedAt: base.Add(time.Hour)},
		// u2: 旧 rolled_back，但最新 applied → 不应进入 rolledBack 集合
		{ID: "b1", BatchID: "b", UserID: "u2", Mode: "enrich", Status: model.PersonBuildStatusRolledBack, ManifestJSON: "{}", CreatedAt: base},
		{ID: "b2", BatchID: "b", UserID: "u2", Mode: "enrich", Status: model.PersonBuildStatusApplied, ManifestJSON: "{}", CreatedAt: base.Add(time.Hour)},
		// u3: 同 created_at，按 id DESC 取最新（r 开头 id > c 开头）→ rolled_back
		{ID: "c1", BatchID: "b", UserID: "u3", Mode: "enrich", Status: model.PersonBuildStatusApplied, ManifestJSON: "{}", CreatedAt: base},
		{ID: "c2", BatchID: "b", UserID: "u3", Mode: "enrich", Status: model.PersonBuildStatusRolledBack, ManifestJSON: "{}", CreatedAt: base},
		// u4: 只有 applied
		{ID: "d1", BatchID: "b", UserID: "u4", Mode: "enrich", Status: model.PersonBuildStatusApplied, ManifestJSON: "{}", CreatedAt: base},
	}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatalf("seed: %v", err)
	}

	status, found, err := repo.LatestStatusByUser(ctx, "u1")
	if err != nil || !found || status != model.PersonBuildStatusRolledBack {
		t.Fatalf("u1 latest = %q,%v,%v", status, found, err)
	}
	status, found, err = repo.LatestStatusByUser(ctx, "u2")
	if err != nil || !found || status != model.PersonBuildStatusApplied {
		t.Fatalf("u2 latest = %q,%v,%v", status, found, err)
	}

	rb, err := LatestRolledBackUserIDs(ctx, db)
	if err != nil {
		t.Fatalf("LatestRolledBackUserIDs: %v", err)
	}
	if len(rb) != 2 || !rb["u1"] || !rb["u3"] {
		t.Fatalf("LatestRolledBackUserIDs = %v, want u1,u3", rb)
	}
	if rb["u2"] || rb["u4"] {
		t.Fatalf("LatestRolledBackUserIDs 不应包含 u2/u4: %v", rb)
	}

	// 空表也应返回空 map
	emptyDB := newSvcTestDB(t, &model.PersonBuildRun{})
	emptyRB, err := LatestRolledBackUserIDs(ctx, emptyDB)
	if err != nil || len(emptyRB) != 0 {
		t.Fatalf("空表 LatestRolledBackUserIDs = %v, err=%v", emptyRB, err)
	}

	// 错误分支：关闭连接
	closedDB := newSvcTestDB(t, &model.PersonBuildRun{})
	closedRepo := NewPersonBuildRunRepo(closedDB)
	peCloseDB(t, closedDB)
	if _, _, err := closedRepo.LatestStatusByUser(ctx, "u1"); err == nil {
		t.Fatal("LatestStatusByUser 应报错")
	}
	if _, err := LatestRolledBackUserIDs(ctx, closedDB); err == nil {
		t.Fatal("LatestRolledBackUserIDs 应报错")
	}

	if HashKey("people", "p1") != "people:p1" {
		t.Fatalf("HashKey = %q", HashKey("people", "p1"))
	}
}
