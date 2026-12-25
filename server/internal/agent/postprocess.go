package agent

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.uber.org/zap"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

// PostProcessScopeType — 后处理水位作用域类型。
type PostProcessScopeType string

const (
	// ScopeConversation — 按会话作用域（profile_extract）。
	ScopeConversation PostProcessScopeType = "conversation"
	// ScopeUser — 按用户作用域（event_assemble）。
	ScopeUser PostProcessScopeType = "user"
)

// PostProcessScope — 后处理作用域。
type PostProcessScope struct {
	Type PostProcessScopeType
	ID   string
}

// PostProcessRun — 一次 consumer 执行输入。
type PostProcessRun struct {
	Scope         PostProcessScope
	Cursor        string
	UserID        string // 会话/用户归属（profile_extract 等需要；由 runner 从会话行取出）
	TriggerConvID string // 触发本次空闲任务的会话 ID（费用场景归属）
}

// PostProcessConsumer — 通用后处理消费接口。
type PostProcessConsumer interface {
	Name() string
	Scope() PostProcessScopeType
	// Run 从 cursor 处理增量；没有新内容时原样返回 cursor。
	// 返回的 nextCursor 只在 Run 成功（err==nil）后由 runner 落库。
	Run(ctx context.Context, run PostProcessRun) (nextCursor string, err error)
	// InitCursor 给升级迁移初始化已有作用域，返回初始 cursor。
	InitCursor(ctx context.Context, scope PostProcessScope) (string, error)
}

// PostProcessBatchInitConsumer — 可选批量初始化接口（避免启动迁移 N+1）。
// 返回 map 的 key 为 scope.ID。
type PostProcessBatchInitConsumer interface {
	InitCursors(ctx context.Context, scopes []PostProcessScope) (map[string]string, error)
}

// PostProcessRegistry — consumer 注册表（appinit 组装后注册）。
type PostProcessRegistry struct {
	consumers []PostProcessConsumer
	names     map[string]bool
}

// NewPostProcessRegistry 创建注册表；nil consumer / 非法 scope / 重名直接 panic（接线 bug）。
func NewPostProcessRegistry(consumers ...PostProcessConsumer) *PostProcessRegistry {
	r := &PostProcessRegistry{names: make(map[string]bool)}
	for _, c := range consumers {
		r.Register(c)
	}
	return r
}

// Register 注册一个 consumer。重复注册或非法 scope 直接 panic。
func (r *PostProcessRegistry) Register(c PostProcessConsumer) {
	if c == nil {
		panic("postprocess: nil consumer (wiring bug)")
	}
	name := c.Name()
	if name == "" {
		panic("postprocess: consumer name is empty (wiring bug)")
	}
	if r.names[name] {
		panic("postprocess: duplicate consumer " + name)
	}
	switch c.Scope() {
	case ScopeConversation, ScopeUser:
	default:
		panic("postprocess: invalid consumer scope for " + name)
	}
	r.names[name] = true
	r.consumers = append(r.consumers, c)
}

// Consumers 按注册顺序返回 consumer 列表。
func (r *PostProcessRegistry) Consumers() []PostProcessConsumer {
	return r.consumers
}

// EphemeralPurger — 无痕会话销毁能力。由 EphemeralDestroyer 实现，测试可注入 double。
type EphemeralPurger interface {
	IsEphemeral(ctx context.Context, convID string) (bool, error)
	BeginDestroy(ctx context.Context, convID, userID string) error // Stage A + 入队 Stage B
	SchedulePurge(ctx context.Context, userID, convID string) error
	RunPurge(ctx context.Context, convID string) error // Stage B（cron 调用）
}

// ConversationIdleProcessor — conversation_idle 任务的执行器（PostProcessRunner 实现）。
type ConversationIdleProcessor interface {
	ProcessConversationIdle(ctx context.Context, convID, userID string) error
}

// PostProcessRunner — 会话空闲任务执行器：无痕销毁分支 + 按 registry 顺序跑各 consumer。
// 当前由 cron 单协程串行调用（profile 写用户级 facts 依赖串行前提）。
type PostProcessRunner struct {
	convRepo  *service.ConversationRepo
	stateRepo *service.PostProcessStateRepo
	registry  *PostProcessRegistry
	purge     EphemeralPurger
	runtime   *service.ConversationRuntime
}

// PostProcessRunnerConfig — PostProcessRunner 依赖配置（必需依赖为 nil 时 panic）。
type PostProcessRunnerConfig struct {
	ConvRepo  *service.ConversationRepo
	StateRepo *service.PostProcessStateRepo
	Registry  *PostProcessRegistry
	Purge     EphemeralPurger
	Runtime   *service.ConversationRuntime
}

// NewPostProcessRunner 创建执行器。
func NewPostProcessRunner(cfg *PostProcessRunnerConfig) *PostProcessRunner {
	if cfg == nil || cfg.ConvRepo == nil || cfg.StateRepo == nil || cfg.Registry == nil || cfg.Purge == nil || cfg.Runtime == nil {
		panic("postprocess: nil dependency (wiring bug)")
	}
	return &PostProcessRunner{
		convRepo:  cfg.ConvRepo,
		stateRepo: cfg.StateRepo,
		registry:  cfg.Registry,
		purge:     cfg.Purge,
		runtime:   cfg.Runtime,
	}
}

// ProcessConversationIdle 执行一个会话的空闲后处理：
//  1. 会话不存在/归属不一致 → 记日志跳过（任务完成）；无痕会话 → 仅执行销毁；
//  2. 普通会话 → 按 registry 依次 Get cursor → Run → 成功 SaveSuccess / 失败 SaveError 后继续下一个；
//  3. 任意 consumer 失败返回聚合 error（触发任务重试），已成功的 consumer 水位不重复推进。
func (r *PostProcessRunner) ProcessConversationIdle(ctx context.Context, convID, userID string) error {
	conv, err := r.convRepo.FindByID(ctx, convID)
	if err != nil {
		return fmt.Errorf("postprocess: find conversation %s: %w", convID, err)
	}
	if conv == nil {
		logging.S().Warnf("[postprocess] conversation %s not found, skip idle task", convID)
		return nil
	}
	if conv.UserID != userID {
		logging.S().Warnf("[postprocess] conversation %s user mismatch (task user=%s conv user=%s), skip", convID, userID, conv.UserID)
		return nil
	}

	ephemeral, err := r.purge.IsEphemeral(ctx, convID)
	if err != nil {
		return fmt.Errorf("postprocess: check ephemeral %s: %w", convID, err)
	}
	if ephemeral {
		logging.S().Warnf("[postprocess] ephemeral conv=%s → destroy (skip all consumers)", shortConvID(convID))
		if err := r.purge.BeginDestroy(ctx, convID, userID); err != nil {
			return fmt.Errorf("postprocess: destroy ephemeral %s: %w", convID, err)
		}
		return nil
	}

	var errs []error
	for _, c := range r.registry.Consumers() {
		scope := PostProcessScope{Type: c.Scope()}
		if c.Scope() == ScopeUser {
			scope.ID = conv.UserID
		} else {
			scope.ID = convID
		}
		snapshot, cursor, gerr := r.readStateSnapshot(ctx, c.Name(), scope)
		if gerr != nil {
			errs = append(errs, fmt.Errorf("%s %w", c.Name(), gerr))
			continue
		}
		next, runErr := c.Run(ctx, PostProcessRun{
			Scope:         scope,
			Cursor:        cursor,
			UserID:        conv.UserID,
			TriggerConvID: convID,
		})
		now := time.Now()
		if runErr != nil {
			saved, serr := r.saveErrorCAS(ctx, c.Name(), scope, snapshot, runErr.Error(), now)
			if serr != nil {
				errs = append(errs, fmt.Errorf("%s save error: %w", c.Name(), serr))
				errs = append(errs, fmt.Errorf("%s: %w", c.Name(), runErr))
				continue
			}
			if saved {
				errs = append(errs, fmt.Errorf("%s: %w", c.Name(), runErr))
			} else {
				logging.L().Error(fmt.Sprintf("[postprocess] %s save error no-op: state changed during run (conv=%s scope=%s/%s)", c.Name(), convID, scope.Type, scope.ID), zap.Error(runErr))
			}
			continue
		}
		saved, serr := r.saveSuccessCAS(ctx, c.Name(), scope, snapshot, next, now)
		if serr != nil {
			errs = append(errs, fmt.Errorf("%s save success: %w", c.Name(), serr))
			continue
		}
		if !saved {
			logging.S().Infof("[postprocess] %s save success no-op: state changed during run (conv=%s scope=%s/%s)", c.Name(), convID, scope.Type, scope.ID)
		}
	}
	return errors.Join(errs...)
}

// readStateSnapshot 在 opLock 内读取 consumer 水位快照（conversation-scope 持会话锁）。
func (r *PostProcessRunner) readStateSnapshot(ctx context.Context, consumer string, scope PostProcessScope) (service.PostProcessStateSnapshot, string, error) {
	unlock := func() {}
	if scope.Type == ScopeConversation {
		unlock = r.runtime.Lock(scope.ID)
	}
	st, err := r.stateRepo.Get(ctx, consumer, string(scope.Type), scope.ID)
	unlock()
	if err != nil {
		return service.PostProcessStateSnapshot{}, "", fmt.Errorf("get state: %w", err)
	}
	if st == nil {
		return service.PostProcessStateSnapshot{Exists: false}, "", nil
	}
	return service.PostProcessStateSnapshot{Exists: true, Revision: st.Revision}, st.Cursor, nil
}

// saveSuccessCAS 在 opLock 内按 revision CAS 保存成功水位；返回 false = no-op（状态已被并发修改）。
func (r *PostProcessRunner) saveSuccessCAS(ctx context.Context, consumer string, scope PostProcessScope, snapshot service.PostProcessStateSnapshot, nextCursor string, at time.Time) (bool, error) {
	unlock := func() {}
	if scope.Type == ScopeConversation {
		unlock = r.runtime.Lock(scope.ID)
	}
	defer unlock()
	return r.stateRepo.SaveSuccessIfRevision(ctx, consumer, string(scope.Type), scope.ID, snapshot, nextCursor, at)
}

// saveErrorCAS 在 opLock 内按 revision CAS 保存失败水位；返回 false = no-op。
func (r *PostProcessRunner) saveErrorCAS(ctx context.Context, consumer string, scope PostProcessScope, snapshot service.PostProcessStateSnapshot, errMsg string, at time.Time) (bool, error) {
	unlock := func() {}
	if scope.Type == ScopeConversation {
		unlock = r.runtime.Lock(scope.ID)
	}
	defer unlock()
	return r.stateRepo.SaveErrorIfRevision(ctx, consumer, string(scope.Type), scope.ID, snapshot, errMsg, at)
}

// 编译期断言：runner 实现 ConversationIdleProcessor。
var _ ConversationIdleProcessor = (*PostProcessRunner)(nil)

// 确保 model 包在迁移文件外也被引用（避免仅迁移文件使用时的导入漂移）。
var _ = model.PostProcessState{}
