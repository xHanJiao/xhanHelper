package service

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"xhan-helper/internal/model"
)

// newBuiltinWorkerRole 按内置模板构造一条角色行（Enabled=true，预算 0=用全局默认）。
func newBuiltinWorkerRole(userID string, spec model.BuiltinWorkerRoleSpec) model.WorkerRole {
	role := model.WorkerRole{
		ID:              uuid.New().String(),
		UserID:          userID,
		Name:            spec.Name,
		Description:     spec.Description,
		Playbook:        spec.Playbook,
		ReasoningEffort: spec.ReasoningEffort,
		IsBuiltin:       true,
		Enabled:         true,
	}
	if role.ReasoningEffort == "" {
		role.ReasoningEffort = model.WorkerRoleEffortDefault
	}
	role.SetRoleConfig(spec.Groups, map[string][]string{})
	return role
}

// seedBuiltinWorkerRolesTx 在用户创建事务内批量插入 4 条内置角色。
// 由 UserRepo.Create / EnsureByUsername 共用（覆盖注册 / admin 建用户 / 本地单用户）；
// 任一步失败随外层事务回滚并向上返回错误。
func seedBuiltinWorkerRolesTx(ctx context.Context, tx *gorm.DB, userID string) error {
	specs := model.BuiltinWorkerRoles()
	roles := make([]model.WorkerRole, 0, len(specs))
	for _, spec := range specs {
		roles = append(roles, newBuiltinWorkerRole(userID, spec))
	}
	if err := tx.WithContext(ctx).Create(&roles).Error; err != nil {
		return fmt.Errorf("seed 内置 worker 角色失败: %w", err)
	}
	return nil
}
