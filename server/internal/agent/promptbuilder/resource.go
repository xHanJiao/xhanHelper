package promptbuilder

import (
	"context"
	"time"

	"xhan-helper/internal/agent/ctxresource"
)

// ResourceBuildOptions — 默认资源快照构建入参（profile + 无条件 events）。
type ResourceBuildOptions struct {
	UserID         string
	ConversationID string
	PinnedEventIDs []string
	Now            time.Time
}

// ResourceProvider — 系统提示资源段（profile/events）与首次 compaction 默认基线共用同一实现。
type ResourceProvider interface {
	BuildDefault(ctx context.Context, opts ResourceBuildOptions) (*ctxresource.Snapshot, error)
	Render(ctx context.Context, snap *ctxresource.Snapshot) (string, error)
}
