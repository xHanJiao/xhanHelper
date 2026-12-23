package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"xhan-helper/internal/model"
)

// WorkerRoleRepo — worker 角色数据访问（按 user_id 隔离）。
type WorkerRoleRepo struct {
	db *gorm.DB
}

// NewWorkerRoleRepo 创建 WorkerRoleRepo。
func NewWorkerRoleRepo(db *gorm.DB) *WorkerRoleRepo {
	return &WorkerRoleRepo{db: db}
}

// Create 新增角色（唯一索引 (user_id,name) 冲突时返回错误）。
func (r *WorkerRoleRepo) Create(ctx context.Context, role *model.WorkerRole) error {
	if err := r.db.WithContext(ctx).Create(role).Error; err != nil {
		return fmt.Errorf("创建角色 %q 失败: %w", role.Name, err)
	}
	return nil
}

// FindByName 按 name + user 查找；不存在返回 nil, nil。
func (r *WorkerRoleRepo) FindByName(ctx context.Context, userID, name string) (*model.WorkerRole, error) {
	var role model.WorkerRole
	err := r.db.WithContext(ctx).Where("user_id = ? AND name = ?", userID, name).First(&role).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("查询角色 %q 失败: %w", name, err)
	}
	return &role, nil
}

// FindByID 按 id + user 查找；不存在返回 nil, nil。
func (r *WorkerRoleRepo) FindByID(ctx context.Context, userID, id string) (*model.WorkerRole, error) {
	var role model.WorkerRole
	err := r.db.WithContext(ctx).Where("user_id = ? AND id = ?", userID, id).First(&role).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("查询角色 id=%q 失败: %w", id, err)
	}
	return &role, nil
}

// ListByUser 列出用户全部角色（含禁用），按 name 字典序。
func (r *WorkerRoleRepo) ListByUser(ctx context.Context, userID string) ([]model.WorkerRole, error) {
	var roles []model.WorkerRole
	if err := r.db.WithContext(ctx).Where("user_id = ?", userID).Order("name ASC").Find(&roles).Error; err != nil {
		return nil, fmt.Errorf("列出角色失败: %w", err)
	}
	return roles, nil
}

// ListEnabledByUser 列出用户启用的角色，按 name 字典序（主循环 prompt 与 task 解析用）。
func (r *WorkerRoleRepo) ListEnabledByUser(ctx context.Context, userID string) ([]model.WorkerRole, error) {
	var roles []model.WorkerRole
	if err := r.db.WithContext(ctx).Where("user_id = ? AND enabled = ?", userID, true).Order("name ASC").Find(&roles).Error; err != nil {
		return nil, fmt.Errorf("列出启用角色失败: %w", err)
	}
	return roles, nil
}

// Update 受控全字段更新（不能改 UserID/Name/IsBuiltin；显式 0/false 必须落库）。
func (r *WorkerRoleRepo) Update(ctx context.Context, role *model.WorkerRole) error {
	res := r.db.WithContext(ctx).Model(&model.WorkerRole{}).
		Where("id = ? AND user_id = ?", role.ID, role.UserID).
		Updates(map[string]any{
			"description":      role.Description,
			"playbook":         role.Playbook,
			"groups_json":      role.GroupsJSON,
			"whitelist_json":   role.WhitelistJSON,
			"reasoning_effort": role.ReasoningEffort,
			"max_iterations":   role.MaxIterations,
			"timeout_seconds":  role.TimeoutSeconds,
			"enabled":          role.Enabled,
			"updated_at":       time.Now(),
		})
	if res.Error != nil {
		return fmt.Errorf("更新角色 %q 失败: %w", role.Name, res.Error)
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("角色 %q 不存在", role.Name)
	}
	return nil
}

// Delete 删除非内置角色（内置拒绝）。
func (r *WorkerRoleRepo) Delete(ctx context.Context, userID, name string) error {
	role, err := r.FindByName(ctx, userID, name)
	if err != nil {
		return err
	}
	if role == nil {
		return fmt.Errorf("角色 %q 不存在", name)
	}
	if role.IsBuiltin {
		return fmt.Errorf("内置角色 %q 不可删除（可编辑或禁用）", name)
	}
	if err := r.db.WithContext(ctx).Where("id = ? AND user_id = ?", role.ID, userID).Delete(&model.WorkerRole{}).Error; err != nil {
		return fmt.Errorf("删除角色 %q 失败: %w", name, err)
	}
	return nil
}

// SeedBuiltinRoles 给存量用户补缺内置角色：按用户分页（每页 200），每页一次查已有
// (user_id,name) + 一次批量插入缺失角色，OnConflict DoNothing 保证并发幂等；不覆盖已编辑内置角色。
func (r *WorkerRoleRepo) SeedBuiltinRoles(ctx context.Context) error {
	const pageSize = 200
	specs := model.BuiltinWorkerRoles()
	lastID := ""
	for {
		var users []model.User
		q := r.db.WithContext(ctx).Select("id").Order("id ASC").Limit(pageSize)
		if lastID != "" {
			q = q.Where("id > ?", lastID)
		}
		if err := q.Find(&users).Error; err != nil {
			return fmt.Errorf("seed 内置角色：分页读取用户失败: %w", err)
		}
		if len(users) == 0 {
			break
		}
		userIDs := make([]string, len(users))
		for i, u := range users {
			userIDs[i] = u.ID
		}
		var existing []model.WorkerRole
		if err := r.db.WithContext(ctx).Select("user_id", "name").
			Where("user_id IN ?", userIDs).Find(&existing).Error; err != nil {
			return fmt.Errorf("seed 内置角色：查询已有角色失败: %w", err)
		}
		have := make(map[string]bool, len(existing))
		for _, role := range existing {
			have[role.UserID+"\x00"+role.Name] = true
		}
		var missing []model.WorkerRole
		for _, uid := range userIDs {
			for _, spec := range specs {
				if have[uid+"\x00"+spec.Name] {
					continue
				}
				missing = append(missing, newBuiltinWorkerRole(uid, spec))
			}
		}
		if len(missing) > 0 {
			if err := r.db.WithContext(ctx).
				Clauses(clause.OnConflict{DoNothing: true}).
				Create(&missing).Error; err != nil {
				return fmt.Errorf("seed 内置角色：批量插入失败: %w", err)
			}
		}
		lastID = users[len(users)-1].ID
		if len(users) < pageSize {
			break
		}
	}
	return nil
}
