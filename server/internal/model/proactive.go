package model

import (
	"encoding/json"
	"time"
)

// 主动任务（proactive）常量。状态机与边界口径见 docs/design/proactive/tech-design.md。
const (
	ProactiveTaskActive    = "active"
	ProactiveTaskPaused    = "paused"
	ProactiveTaskCompleted = "completed"
	ProactiveTaskDeleted   = "deleted"

	ProactiveScheduleOnce = "once"
	ProactiveScheduleCron = "cron"

	ProactiveTriggerScheduled  = "scheduled"
	ProactiveTriggerManual     = "manual"
	ProactiveTriggerReflection = "reflection"

	ProactiveOriginUser       = "user"
	ProactiveOriginReflection = "reflection"

	ProactiveTriggerKindSchedule     = "schedule"
	ProactiveTriggerKindClientActive = "client_active"

	ProactiveRunPendingClient = "pending_client"
	ProactiveRunPending       = "pending"
	ProactiveRunRunning       = "running"
	ProactiveRunDone          = "done"
	ProactiveRunNeedUser      = "need_user"
	ProactiveRunFailed        = "failed"
	ProactiveRunMissed        = "missed"
	ProactiveRunCancelled     = "cancelled"
	ProactiveRunSilent        = "silent"

	ProactiveDeliveryResult     = "result"
	ProactiveDeliveryQuestion   = "question"
	ProactiveDeliveryPermission = "permission"

	ProactiveDeliveryPending   = "pending"
	ProactiveDeliveryOpened    = "opened"
	ProactiveDeliveryDismissed = "dismissed"
	ProactiveDeliveryExpired   = "expired"

	ProactiveGrantVersion = 1

	ProactiveArtifactDocument = "document"
	ProactiveArtifactHTML     = "html"
)

// ProactiveTask — 已确认生效的主动任务配置（无草稿态）。
type ProactiveTask struct {
	ID                  string     `gorm:"primaryKey;size:36" json:"id"`
	UserID              string     `gorm:"size:36;not null;index:idx_proactive_tasks_user_status,priority:1" json:"user_id"`
	Name                string     `gorm:"size:200;not null" json:"name"`
	Instruction         string     `gorm:"type:text;not null" json:"instruction"`
	Status              string     `gorm:"size:20;not null;index:idx_proactive_tasks_user_status,priority:2;index:idx_proactive_tasks_status_next,priority:1" json:"status"`
	Origin              string     `gorm:"size:16;not null;default:'user'" json:"origin"`
	TriggerKind         string     `gorm:"size:20;not null;default:'schedule'" json:"trigger_kind"`
	SystemKey           *string    `gorm:"size:64;uniqueIndex" json:"system_key,omitempty"`
	ScheduleKind        string     `gorm:"size:10;not null" json:"schedule_kind"`
	RunAt               *time.Time `json:"run_at,omitempty"`
	CronExpr            string     `gorm:"size:100" json:"cron_expr,omitempty"`
	Timezone            string     `gorm:"size:64;not null" json:"timezone"`
	NextScheduledFor    *time.Time `gorm:"index:idx_proactive_tasks_status_next,priority:2" json:"next_scheduled_for,omitempty"`
	LastScheduledFor    *time.Time `json:"last_scheduled_for,omitempty"`
	GrantJSON           string     `gorm:"type:text;not null" json:"grant_json"`
	RequiredOutputsJSON string     `gorm:"type:text;not null" json:"required_outputs_json"`
	ConfirmedAt         *time.Time `json:"confirmed_at,omitempty"`
	CreatedAt           time.Time  `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt           time.Time  `gorm:"autoUpdateTime" json:"updated_at"`
}

// ProactiveRun — 一个计划 occurrence 或一次手动触发的运行记录。
type ProactiveRun struct {
	ID                 string     `gorm:"primaryKey;size:36" json:"id"`
	UserID             string     `gorm:"size:36;not null;index:idx_proactive_runs_user_created,priority:1" json:"user_id"`
	TaskID             string     `gorm:"size:36;not null;uniqueIndex:idx_proactive_runs_task_occ,priority:1" json:"task_id"`
	Trigger            string     `gorm:"size:10;not null" json:"trigger"`
	OccurrenceKey      string     `gorm:"size:80;not null;uniqueIndex:idx_proactive_runs_task_occ,priority:2" json:"occurrence_key"`
	ScheduledFor       time.Time  `gorm:"not null" json:"scheduled_for"`
	ConfigSnapshotJSON string     `gorm:"type:text;not null" json:"config_snapshot_json"`
	RequiresClient     bool       `gorm:"not null;default:false" json:"requires_client"`
	State              string     `gorm:"size:20;not null;index:idx_proactive_runs_state_next,priority:1" json:"state"`
	AttemptCount       int        `gorm:"not null;default:0" json:"attempt_count"`
	MaxAttempts        int        `gorm:"not null;default:6" json:"max_attempts"`
	DeadlineAt         *time.Time `json:"deadline_at,omitempty"`
	NextAttemptAt      time.Time  `gorm:"not null;index:idx_proactive_runs_state_next,priority:2" json:"next_attempt_at"`
	StartedAt          *time.Time `json:"started_at,omitempty"`
	FinishedAt         *time.Time `json:"finished_at,omitempty"`
	Summary            string     `gorm:"type:text" json:"summary,omitempty"`
	ArtifactsJSON      string     `gorm:"type:text" json:"artifacts_json,omitempty"`
	Error              string     `gorm:"type:text" json:"error,omitempty"`
	RetryReason        string     `gorm:"type:text" json:"retry_reason,omitempty"`
	RefusalsJSON       string     `gorm:"type:text" json:"refusals_json,omitempty"`
	WorkerConvID       string     `gorm:"size:36" json:"-"`
	CreatedAt          time.Time  `gorm:"autoCreateTime;index:idx_proactive_runs_user_created,priority:2" json:"created_at"`
	UpdatedAt          time.Time  `gorm:"autoUpdateTime" json:"updated_at"`
}

// ProactiveDelivery — 独立投递记录（一个 run 至多一条）。
type ProactiveDelivery struct {
	ID       string  `gorm:"primaryKey;size:36" json:"id"`
	UserID   string  `gorm:"size:36;not null;index:idx_proactive_deliveries_user_state,priority:1;uniqueIndex:idx_proactive_deliveries_user_ref,priority:1;index:idx_proactive_deliveries_user_created,priority:1" json:"user_id"`
	TaskID   string  `gorm:"size:36;not null" json:"task_id"`
	TaskName string  `gorm:"size:200;not null" json:"task_name"`
	RunID    string  `gorm:"size:36;not null;uniqueIndex" json:"run_id"`
	RefKey   *string `gorm:"size:80;uniqueIndex:idx_proactive_deliveries_user_ref,priority:2" json:"ref_key,omitempty"`
	Kind     string  `gorm:"size:20;not null" json:"kind"`
	Title    string  `gorm:"size:200;not null" json:"title"`
	Body     string  `gorm:"type:text;not null" json:"body"`
	// CardTitle / CardBody — 通知卡片展示文案（空=展示层回退 Title/Body）。不加 not null：
	// SQLite 老库 ALTER TABLE ADD COLUMN 不接受无默认值 NOT NULL（同 artifact.SourceHTML）。
	CardTitle            string     `gorm:"size:200" json:"-"`
	CardBody             string     `gorm:"type:text" json:"-"`
	Question             string     `gorm:"type:text" json:"-"`
	PermissionDeniedJSON string     `gorm:"type:text" json:"-"`
	State                string     `gorm:"size:20;not null;index:idx_proactive_deliveries_user_state,priority:2;index:idx_proactive_deliveries_expires_state,priority:2" json:"state"`
	ConversationID       string     `gorm:"size:36" json:"conversation_id,omitempty"`
	CreatedAt            time.Time  `gorm:"autoCreateTime;index:idx_proactive_deliveries_user_created,priority:2" json:"created_at"`
	OpenedAt             *time.Time `json:"opened_at,omitempty"`
	ExpiresAt            time.Time  `gorm:"not null;index:idx_proactive_deliveries_expires_state,priority:1" json:"expires_at"`
}

// ProactiveGrant — 任务权限清单（任务创建/修改时经用户确认）。
type ProactiveGrant struct {
	Version int                 `json:"version"`
	Server  map[string][]string `json:"server,omitempty"`
	MCP     []ProactiveMCPGrant `json:"mcp,omitempty"`
	Client  map[string][]string `json:"client,omitempty"`
}

// ProactiveMCPGrant — MCP 服务 + 工具名配对白名单。
type ProactiveMCPGrant struct {
	Server string   `json:"server"`
	Tools  []string `json:"tools"`
}

// RequiresClient 由 grant 推导：含 MCP 或客户端能力即需要 Mac 客户端。
func (g ProactiveGrant) RequiresClient() bool {
	return len(g.MCP) > 0 || len(g.Client) > 0
}

// ProactiveRequiredOutputs — 任务产出要求（summary 恒必须）。
type ProactiveRequiredOutputs struct {
	RequireArtifact string `json:"require_artifact,omitempty"`
}

// ProactiveArtifact — finish 返回的产出引用。
type ProactiveArtifact struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

// ProactiveConfigSnapshot — run 物化时冻结的任务配置快照。
type ProactiveConfigSnapshot struct {
	TaskName        string                   `json:"task_name"`
	Instruction     string                   `json:"instruction"`
	ScheduleKind    string                   `json:"schedule_kind"`
	CronExpr        string                   `json:"cron_expr,omitempty"`
	RunAt           *time.Time               `json:"run_at,omitempty"`
	Timezone        string                   `json:"timezone"`
	Grant           ProactiveGrant           `json:"grant"`
	RequiredOutputs ProactiveRequiredOutputs `json:"required_outputs"`
	MaxAttempts     int                      `json:"max_attempts,omitempty"`
	Origin          string                   `json:"origin,omitempty"`
}

// ParseSnapshot 解析 run 配置快照。
func (r *ProactiveRun) ParseSnapshot() (*ProactiveConfigSnapshot, error) {
	var s ProactiveConfigSnapshot
	if err := json.Unmarshal([]byte(r.ConfigSnapshotJSON), &s); err != nil {
		return nil, err
	}
	return &s, nil
}

// ParseGrant 解析任务 grant。空串返回空 grant。
func (t *ProactiveTask) ParseGrant() (*ProactiveGrant, error) {
	g := &ProactiveGrant{Version: ProactiveGrantVersion}
	if t.GrantJSON == "" {
		return g, nil
	}
	if err := json.Unmarshal([]byte(t.GrantJSON), g); err != nil {
		return nil, err
	}
	return g, nil
}

// ParseRequiredOutputs 解析产出要求。
func (t *ProactiveTask) ParseRequiredOutputs() (*ProactiveRequiredOutputs, error) {
	o := &ProactiveRequiredOutputs{}
	if t.RequiredOutputsJSON == "" {
		return o, nil
	}
	if err := json.Unmarshal([]byte(t.RequiredOutputsJSON), o); err != nil {
		return nil, err
	}
	return o, nil
}

// ParseArtifacts 解析 run artifacts。
func (r *ProactiveRun) ParseArtifacts() ([]ProactiveArtifact, error) {
	if r.ArtifactsJSON == "" {
		return nil, nil
	}
	var out []ProactiveArtifact
	if err := json.Unmarshal([]byte(r.ArtifactsJSON), &out); err != nil {
		return nil, err
	}
	return out, nil
}

// ParseRefusals 解析 run 权限拒绝记录。
func (r *ProactiveRun) ParseRefusals() ([]ProactiveRefusal, error) {
	if r.RefusalsJSON == "" {
		return nil, nil
	}
	var out []ProactiveRefusal
	if err := json.Unmarshal([]byte(r.RefusalsJSON), &out); err != nil {
		return nil, err
	}
	return out, nil
}

// ProactiveRefusal — 一次被拒绝的越权调用记录；Grantable 标记是否可进入权限申请清单。
type ProactiveRefusal struct {
	Tool      string `json:"tool,omitempty"`
	Function  string `json:"function,omitempty"`
	Server    string `json:"server,omitempty"`
	MCPTool   string `json:"mcp_tool,omitempty"`
	Grantable bool   `json:"grantable"`
}

// Display 可读的能力描述（权限申请清单/排障）。
func (r ProactiveRefusal) Display() string {
	if r.Server != "" && r.MCPTool != "" {
		return "mcp: " + r.Server + " / " + r.MCPTool
	}
	if r.Tool != "" && r.Function != "" {
		return r.Tool + "." + r.Function
	}
	return r.Tool + r.Function
}

// ProactiveContext — 投递打开后的会话关联上下文（Conversation.Extra.proactive_context）。
type ProactiveContext struct {
	Items []ProactiveContextItem `json:"items"`
}

// ProactiveContextItem — 单条投递的会话上下文。
type ProactiveContextItem struct {
	TaskID           string   `json:"task_id"`
	TaskName         string   `json:"task_name"`
	DeliveryID       string   `json:"delivery_id"`
	RunID            string   `json:"run_id"`
	Kind             string   `json:"kind"`
	Question         string   `json:"question,omitempty"`
	Summary          string   `json:"summary,omitempty"`
	PermissionDenied []string `json:"permission_denied,omitempty"`
}
