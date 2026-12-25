package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"xhan-helper/internal/logging/logtest"
	"xhan-helper/internal/model"
)

// 建新分享失败时必须保留旧链接：删旧+建新同事务，失败整体回滚。
func TestDocumentShareRepo_CreateRollsBackOnFailure(t *testing.T) {
	docRepo, db, cleanup := setupDocumentRepo(t)
	defer cleanup()
	repo := NewDocumentShareRepo(db, docRepo)
	ctx := context.Background()

	seedDoc(t, docRepo, "d1", "u1", "")

	old, err := repo.Create(ctx, "d1", "u1")
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	if err := db.Callback().Create().Before("gorm:create").Register("fail_share_create", func(tx *gorm.DB) {
		if tx.Statement.Schema != nil && tx.Statement.Schema.Table == "document_shares" {
			_ = tx.AddError(errors.New("boom"))
		}
	}); err != nil {
		t.Fatalf("register callback: %v", err)
	}

	if _, err := repo.Create(ctx, "d1", "u1"); err == nil {
		t.Fatal("建新分享失败时应返回错误")
	}

	var left []model.DocumentShare
	if err := db.Where("document_id = ?", "d1").Find(&left).Error; err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(left) != 1 || left[0].Token != old.Token {
		t.Fatalf("旧分享应原样保留, got %+v", left)
	}
}

// 分享链接 30 天过期：新链接带过期时间，过期与历史无过期时间的旧数据都失效，可重新分享。
func TestDocumentShareRepo_Expiry(t *testing.T) {
	docRepo, db, cleanup := setupDocumentRepo(t)
	defer cleanup()
	repo := NewDocumentShareRepo(db, docRepo)
	ctx := context.Background()

	seedDoc(t, docRepo, "d1", "u1", "")

	before := time.Now()
	share, err := repo.Create(ctx, "d1", "u1")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if share.ExpiresAt == nil {
		t.Fatal("新分享应带过期时间")
	}
	got := share.ExpiresAt.Sub(before)
	if got < ShareTokenTTL-time.Minute || got > ShareTokenTTL+time.Minute {
		t.Fatalf("有效期应约为 30 天，实际 %v", got)
	}

	_, doc, err := repo.GetByToken(ctx, share.Token)
	if err != nil || doc.ID != "d1" {
		t.Fatalf("有效期内应可访问: doc=%+v err=%v", doc, err)
	}

	if err := db.Model(&model.DocumentShare{}).Where("id = ?", share.ID).
		Update("expires_at", time.Now().Add(-time.Minute)).Error; err != nil {
		t.Fatalf("backdate: %v", err)
	}
	if _, _, err := repo.GetByToken(ctx, share.Token); !errors.Is(err, ErrShareExpired) {
		t.Fatalf("过期后应返回 ErrShareExpired，实际 %v", err)
	}
	if _, err := repo.GetByDocumentID(ctx, "d1", "u1"); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("过期后 owner 查询应按未分享处理，实际 %v", err)
	}

	// 过期后重新创建：新 token + 新过期时间，旧 token 不再可用。
	fresh, err := repo.Create(ctx, "d1", "u1")
	if err != nil {
		t.Fatalf("re-create: %v", err)
	}
	if fresh.Token == share.Token || fresh.ExpiresAt == nil || !fresh.ExpiresAt.After(time.Now()) {
		t.Fatalf("重新分享应生成新 token 与未来过期时间: %+v", fresh)
	}
	if _, _, err := repo.GetByToken(ctx, share.Token); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("旧 token 应已失效，实际 %v", err)
	}
	if _, doc, err := repo.GetByToken(ctx, fresh.Token); err != nil || doc.ID != "d1" {
		t.Fatalf("新 token 应可访问: doc=%+v err=%v", doc, err)
	}

	// 历史数据（expires_at 为空）按过期处理。
	seedDoc(t, docRepo, "d2", "u1", "")
	legacy := &model.DocumentShare{ID: "legacy", DocumentID: "d2", Token: "legacy-token"}
	if err := db.Create(legacy).Error; err != nil {
		t.Fatalf("seed legacy: %v", err)
	}
	if _, _, err := repo.GetByToken(ctx, "legacy-token"); !errors.Is(err, ErrShareExpired) {
		t.Fatalf("无过期时间的旧数据应按过期处理，实际 %v", err)
	}
	if _, err := repo.GetByDocumentID(ctx, "d2", "u1"); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("无过期时间的旧数据 owner 查询应按未分享处理，实际 %v", err)
	}
}

// 访问计数更新失败只记录 Warn，且日志不含分享 token。
func TestIncrementVisitCountLogsWithoutToken(t *testing.T) {
	docRepo, db, cleanup := setupDocumentRepo(t)
	defer cleanup()
	repo := NewDocumentShareRepo(db, docRepo)
	if err := db.Migrator().DropTable(&model.DocumentShare{}); err != nil {
		t.Fatal(err)
	}
	const fake = "faketoken-visitcount-SECRET"
	logs := logtest.Capture(t)
	repo.IncrementVisitCount(context.Background(), fake)
	if !strings.Contains(logs.String(), "[share] increment visit count failed") {
		t.Fatalf("应记录访问计数失败: %s", logs.String())
	}
	if strings.Contains(logs.String(), fake) {
		t.Fatalf("日志泄漏 token: %s", logs.String())
	}
}
