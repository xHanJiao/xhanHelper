package agent

import (
	"context"

	"xhan-helper/internal/model"
)

// noopWorkerRoleStore — 测试用 worker 角色依赖（无角色、无错误）。
type noopWorkerRoleStore struct{}

func (noopWorkerRoleStore) ListEnabledByUser(ctx context.Context, userID string) ([]model.WorkerRole, error) {
	return nil, nil
}

func (noopWorkerRoleStore) FindByName(ctx context.Context, userID, name string) (*model.WorkerRole, error) {
	return nil, nil
}
