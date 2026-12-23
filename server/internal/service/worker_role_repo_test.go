package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"gorm.io/gorm"

	"xhan-helper/internal/model"
)

func newWorkerRoleSvcDB(t *testing.T) *gorm.DB {
	t.Helper()
	return newSvcTestDB(t, &model.User{}, &model.UserToken{}, &model.WorkerRole{})
}

func TestWorkerRoleRepo_AutoMigrateJSONAndEnabledFalse(t *testing.T) {
	db := newWorkerRoleSvcDB(t)
	repo := NewWorkerRoleRepo(db)
	ctx := context.Background()

	role := &model.WorkerRole{
		ID: "r1", UserID: "u1", Name: "custom", Description: "d", Playbook: "p",
		ReasoningEffort: "low", Enabled: false, IsBuiltin: false,
	}
	role.SetRoleConfig([]string{"content", "bookkeeping"}, map[string][]string{"bookkeeping": {"query_bills"}, "fs": {}})
	if err := repo.Create(ctx, role); err != nil {
		t.Fatal(err)
	}
	got, err := repo.FindByName(ctx, "u1", "custom")
	if err != nil || got == nil {
		t.Fatalf("FindByName: %+v err=%v", got, err)
	}
	if got.Enabled {
		t.Fatal("显式 Enabled=false 必须落库为 false")
	}
	groups, err := got.RoleGroups()
	if err != nil || strings.Join(groups, ",") != "content,bookkeeping" {
		t.Fatalf("groups roundtrip = %v err=%v", groups, err)
	}
	wl, err := got.RoleWhitelist()
	if err != nil || len(wl["bookkeeping"]) != 1 || wl["fs"] == nil || len(wl["fs"]) != 0 {
		t.Fatalf("whitelist roundtrip = %#v err=%v", wl, err)
	}
	trueRole := &model.WorkerRole{
		ID: "r2", UserID: "u1", Name: "enabled_role", Description: "d", Playbook: "p",
		ReasoningEffort: "low", Enabled: true, WhitelistJSON: "", GroupsJSON: `["content"]`,
	}
	if err := repo.Create(ctx, trueRole); err != nil {
		t.Fatal(err)
	}
	got2, _ := repo.FindByName(ctx, "u1", "enabled_role")
	if got2 == nil || !got2.Enabled {
		t.Fatalf("显式 true 应落 true: %+v", got2)
	}
	// 唯一索引 (user_id,name)
	dup := &model.WorkerRole{ID: "r3", UserID: "u1", Name: "custom", Description: "d", Playbook: "p", Enabled: true}
	if err := repo.Create(ctx, dup); err == nil {
		t.Fatal("重名应触发唯一索引错误")
	}
	// 不同用户同名允许
	other := &model.WorkerRole{ID: "r4", UserID: "u2", Name: "custom", Description: "d", Playbook: "p", Enabled: true}
	if err := repo.Create(ctx, other); err != nil {
		t.Fatalf("跨用户同名应允许: %v", err)
	}
}

func TestWorkerRoleRepo_CRUDIsolationAndBuiltinProtection(t *testing.T) {
	db := newWorkerRoleSvcDB(t)
	repo := NewWorkerRoleRepo(db)
	ctx := context.Background()
	for _, r := range []*model.WorkerRole{
		{ID: "b1", UserID: "u1", Name: "zeta", Description: "d", Playbook: "p", ReasoningEffort: "low", Enabled: true, IsBuiltin: true},
		{ID: "c1", UserID: "u1", Name: "alpha", Description: "d", Playbook: "p", ReasoningEffort: "low", Enabled: false},
		{ID: "c2", UserID: "u2", Name: "alpha", Description: "d", Playbook: "p", ReasoningEffort: "low", Enabled: true},
	} {
		r.SetRoleConfig([]string{"content"}, map[string][]string{})
		if err := repo.Create(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	list, err := repo.ListByUser(ctx, "u1")
	if err != nil || len(list) != 2 || list[0].Name != "alpha" || list[1].Name != "zeta" {
		t.Fatalf("ListByUser 排序 = %+v err=%v", list, err)
	}
	enabled, err := repo.ListEnabledByUser(ctx, "u1")
	if err != nil || len(enabled) != 1 || enabled[0].Name != "zeta" {
		t.Fatalf("ListEnabledByUser 应排除禁用 = %+v err=%v", enabled, err)
	}
	if got, err := repo.FindByID(ctx, "u2", "b1"); err != nil || got != nil {
		t.Fatalf("跨用户 FindByID 应返回 nil: %+v err=%v", got, err)
	}
	if got, err := repo.FindByID(ctx, "u1", "b1"); err != nil || got == nil || got.Name != "zeta" {
		t.Fatalf("FindByID = %+v err=%v", got, err)
	}
	if got, err := repo.FindByName(ctx, "u2", "zeta"); err != nil || got != nil {
		t.Fatalf("跨用户 FindByName 应返回 nil: %+v err=%v", got, err)
	}
	// Update 受控字段：即便结构体改了 UserID/Name/IsBuiltin 也不能生效；显式 0/false 落库。
	upd := list[1]
	upd.Name = "changed"
	upd.IsBuiltin = false
	upd.Description = "new"
	upd.Playbook = "new-playbook"
	upd.ReasoningEffort = "max"
	upd.Enabled = false
	upd.MaxIterations = 0
	upd.TimeoutSeconds = 0
	upd.SetRoleConfig([]string{"retrieval"}, map[string][]string{})
	if err := repo.Update(ctx, &upd); err != nil {
		t.Fatal(err)
	}
	after, _ := repo.FindByID(ctx, "u1", "b1")
	if after == nil || after.Name != "zeta" || after.UserID != "u1" || !after.IsBuiltin || after.Enabled ||
		after.Description != "new" || after.Playbook != "new-playbook" || after.ReasoningEffort != "max" {
		t.Fatalf("Update 后 = %+v", after)
	}
	// 跨用户/不存在行报错（WHERE 带 user_id）
	cross := list[1]
	cross.UserID = "u2"
	if err := repo.Update(ctx, &cross); err == nil {
		t.Fatal("跨用户更新应报错")
	}
	missing := list[1]
	missing.ID = "nope"
	if err := repo.Update(ctx, &missing); err == nil {
		t.Fatal("更新不存在角色应报错")
	}
	// 内置不可删；跨用户删不到；自定义可删。
	if err := repo.Delete(ctx, "u1", "zeta"); err == nil || !strings.Contains(err.Error(), "内置") {
		t.Fatalf("内置删除应拒绝: %v", err)
	}
	if err := repo.Delete(ctx, "u2", "nope"); err == nil || !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("不存在删除应报错: %v", err)
	}
	if err := repo.Delete(ctx, "u1", "alpha"); err != nil {
		t.Fatalf("删除自定义失败: %v", err)
	}
	// 禁用角色 FindByName 仍能查到
	disabled, err := repo.FindByName(ctx, "u1", "zeta")
	if err != nil || disabled == nil {
		t.Fatalf("禁用角色仍应可查: %+v err=%v", disabled, err)
	}
}

func TestWorkerRoleRepo_SeedBuiltinRoles(t *testing.T) {
	db := newWorkerRoleSvcDB(t)
	repo := NewWorkerRoleRepo(db)
	ctx := context.Background()
	// 205 个用户触发分页（每页 200）。
	users := make([]model.User, 205)
	for i := range users {
		users[i] = model.User{ID: "user-" + pad3(i), Username: "u" + pad3(i), PasswordHash: "x"}
	}
	if err := db.Create(&users).Error; err != nil {
		t.Fatal(err)
	}
	qCount := 0
	if err := db.Callback().Query().Before("gorm:query").Register("test:count_q", func(*gorm.DB) { qCount++ }); err != nil {
		t.Fatal(err)
	}
	if err := db.Callback().Create().Before("gorm:create").Register("test:count_c", func(*gorm.DB) { qCount++ }); err != nil {
		t.Fatal(err)
	}
	qCount = 0
	if err := repo.SeedBuiltinRoles(ctx); err != nil {
		t.Fatalf("SeedBuiltinRoles: %v", err)
	}
	if qCount > 12 {
		t.Fatalf("seed 不应 per-user 查询（分页批量）：SQL 次数=%d", qCount)
	}
	var total int64
	db.Model(&model.WorkerRole{}).Count(&total)
	if total != int64(len(users))*4 {
		t.Fatalf("seed 后角色数 = %d, want %d", total, len(users)*4)
	}
	// 字段与内置定义一致
	var first model.WorkerRole
	if err := db.Where("user_id = ? AND name = ?", users[0].ID, "researcher").First(&first).Error; err != nil {
		t.Fatal(err)
	}
	groups, _ := first.RoleGroups()
	wl, _ := first.RoleWhitelist()
	if !first.IsBuiltin || !first.Enabled || first.ReasoningEffort != "low" || first.MaxIterations != 0 || first.TimeoutSeconds != 0 ||
		strings.Join(groups, ",") != "content,retrieval,browser" || len(wl) != 0 {
		t.Fatalf("researcher 字段 = %+v groups=%v wl=%v", first, groups, wl)
	}
	// 幂等：重复 seed 不新增、不覆盖用户编辑（禁用/改描述）
	if err := db.Model(&model.WorkerRole{}).Where("user_id = ? AND name = ?", users[0].ID, "researcher").
		Updates(map[string]any{"enabled": false, "description": "我的调研员"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := repo.SeedBuiltinRoles(ctx); err != nil {
		t.Fatal(err)
	}
	var total2 int64
	db.Model(&model.WorkerRole{}).Count(&total2)
	if total2 != total {
		t.Fatalf("重复 seed 不应新增: %d -> %d", total, total2)
	}
	edited, _ := repo.FindByName(ctx, users[0].ID, "researcher")
	if edited == nil || edited.Enabled || edited.Description != "我的调研员" {
		t.Fatalf("重复 seed 不应覆盖编辑: %+v", edited)
	}
	// 真实 DB 错误向上返回（不吞）
	if err := db.Migrator().DropTable(&model.WorkerRole{}); err != nil {
		t.Fatal(err)
	}
	if err := repo.SeedBuiltinRoles(ctx); err == nil {
		t.Fatal("表缺失应返回错误")
	}
}

func pad3(i int) string {
	s := "000" + itoa(i)
	return s[len(s)-3:]
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b []byte
	for i > 0 {
		b = append([]byte{byte('0' + i%10)}, b...)
		i /= 10
	}
	return string(b)
}

func TestUserRepoCreateAndEnsureSeedRoles(t *testing.T) {
	db := newSvcTestDB(t, &model.User{}, &model.UserToken{}, &model.WorkerRole{})
	repo := NewUserRepo(db, 5, 4)
	ctx := context.Background()
	user, _, err := repo.Create(ctx, "alice", "password-123", "")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	roles, err := NewWorkerRoleRepo(db).ListByUser(ctx, user.ID)
	if err != nil || len(roles) != 4 {
		t.Fatalf("Create 应同事务 seed 4 条角色, got %d err=%v", len(roles), err)
	}
	ensured, err := repo.EnsureByUsername(ctx, "local")
	if err != nil {
		t.Fatalf("EnsureByUsername: %v", err)
	}
	roles2, err := NewWorkerRoleRepo(db).ListByUser(ctx, ensured.ID)
	if err != nil || len(roles2) != 4 {
		t.Fatalf("EnsureByUsername 应 seed 4 条角色, got %d err=%v", len(roles2), err)
	}
	// 已存在用户 Ensure 不再新增
	again, _, err := repo.Create(ctx, "bob", "password-123", "")
	if err != nil {
		t.Fatal(err)
	}
	_ = again
	// seed 失败回滚用户创建：删除 worker_roles 表后 Create 失败，用户不应落库
	if err := db.Migrator().DropTable(&model.WorkerRole{}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := repo.Create(ctx, "carol", "password-123", ""); err == nil {
		t.Fatal("seed 失败 Create 应报错")
	}
	var count int64
	db.Model(&model.User{}).Where("username = ?", "carol").Count(&count)
	if count != 0 {
		t.Fatalf("seed 失败应回滚用户创建, got %d", count)
	}
	if _, err := repo.EnsureByUsername(ctx, "dave"); err == nil {
		t.Fatal("seed 失败 EnsureByUsername 应报错")
	}
	db.Model(&model.User{}).Where("username = ?", "dave").Count(&count)
	if count != 0 {
		t.Fatalf("EnsureByUsername seed 失败应回滚用户创建, got %d", count)
	}
}

func TestWorkerRoleRepo_SeedBuiltinRolesConcurrentIdempotent(t *testing.T) {
	db := newWorkerRoleSvcDB(t)
	repo := NewWorkerRoleRepo(db)
	ctx := context.Background()
	users := []model.User{{ID: "u1", Username: "u1", PasswordHash: "x"}, {ID: "u2", Username: "u2", PasswordHash: "x"}}
	if err := db.Create(&users).Error; err != nil {
		t.Fatal(err)
	}
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() { errs <- repo.SeedBuiltinRoles(ctx) }()
	}
	for i := 0; i < 2; i++ {
		if err := <-errs; err != nil {
			t.Fatalf("并发 seed 应幂等不报错: %v", err)
		}
	}
	var total int64
	db.Model(&model.WorkerRole{}).Count(&total)
	if total != 8 {
		t.Fatalf("并发 seed 后角色数 = %d, want 8", total)
	}
}

func TestWorkerRoleRepo_ErrorBranches(t *testing.T) {
	db := newWorkerRoleSvcDB(t)
	repo := NewWorkerRoleRepo(db)
	ctx := context.Background()
	// 空用户表 seed 直接返回（分页 break 分支）
	if err := repo.SeedBuiltinRoles(ctx); err != nil {
		t.Fatalf("空库 seed 应成功: %v", err)
	}
	// 有用户但失败注入：用户分页查询 / 已有角色查询 / 批量插入 三个错误分支
	u := model.User{ID: "u1", Username: "u1", PasswordHash: "x"}
	if err := db.Create(&u).Error; err != nil {
		t.Fatal(err)
	}
	boom := errors.New("boom")
	fail := map[string]bool{}
	if err := db.Callback().Query().Before("gorm:query").Register("test:fail_q", func(tx *gorm.DB) {
		if fail["query"] {
			_ = tx.AddError(boom)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Callback().Create().Before("gorm:create").Register("test:fail_c", func(tx *gorm.DB) {
		if fail["create"] {
			_ = tx.AddError(boom)
		}
	}); err != nil {
		t.Fatal(err)
	}
	// 用户查询失败
	fail["query"] = true
	if err := repo.SeedBuiltinRoles(ctx); err == nil || !strings.Contains(err.Error(), "分页读取用户失败") {
		t.Fatalf("用户查询失败应返回: %v", err)
	}
	fail["query"] = false
	// 已有角色查询失败（只让 worker_roles 表查询失败）
	if err := db.Callback().Query().Before("gorm:query").Register("test:fail_role_q", func(tx *gorm.DB) {
		if fail["role_query"] && tx.Statement.Table == "worker_roles" {
			_ = tx.AddError(boom)
		}
	}); err != nil {
		t.Fatal(err)
	}
	fail["role_query"] = true
	if err := repo.SeedBuiltinRoles(ctx); err == nil || !strings.Contains(err.Error(), "查询已有角色失败") {
		t.Fatalf("已有角色查询失败应返回: %v", err)
	}
	fail["role_query"] = false
	// 批量插入失败
	fail["create"] = true
	if err := repo.SeedBuiltinRoles(ctx); err == nil || !strings.Contains(err.Error(), "批量插入失败") {
		t.Fatalf("批量插入失败应返回: %v", err)
	}
	fail["create"] = false
	// 删表后所有读写方法错误路径
	if err := db.Migrator().DropTable(&model.WorkerRole{}); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.FindByName(ctx, "u1", "x"); err == nil {
		t.Fatal("FindByName 应报错")
	}
	if _, err := repo.FindByID(ctx, "u1", "x"); err == nil {
		t.Fatal("FindByID 应报错")
	}
	if _, err := repo.ListByUser(ctx, "u1"); err == nil {
		t.Fatal("ListByUser 应报错")
	}
	if _, err := repo.ListEnabledByUser(ctx, "u1"); err == nil {
		t.Fatal("ListEnabledByUser 应报错")
	}
	role := &model.WorkerRole{ID: "r1", UserID: "u1", Name: "x", Description: "d", Playbook: "p", ReasoningEffort: "low", Enabled: true}
	if err := repo.Create(ctx, role); err == nil {
		t.Fatal("Create 应报错")
	}
	if err := repo.Update(ctx, role); err == nil {
		t.Fatal("Update 应报错")
	}
	if err := repo.Delete(ctx, "u1", "x"); err == nil {
		t.Fatal("Delete 应报错")
	}
}
