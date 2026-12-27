package model

import "time"

// 人物实体（people）状态。
const (
	PersonStatusActive    = "active"
	PersonStatusMerged    = "merged"
	PersonStatusForgotten = "forgotten"
)

// PersonFact 状态。
const (
	PersonFactStatusActive   = "active"
	PersonFactStatusReplaced = "replaced"
	PersonFactStatusRemoved  = "removed"
)

// PersonFact 来源类型。
const (
	PersonSourceMessage = "message"
	PersonSourceMemory  = "memory"
	PersonSourceProfile = "profile"
)

// Person 分组枚举。
const (
	PersonCircleFamily    = "家人"
	PersonCirclePartner   = "伴侣"
	PersonCircleFriend    = "朋友"
	PersonCircleColleague = "同事"
	PersonCircleNeighbor  = "邻居"
	PersonCircleOther     = "其他"
)

// PersonCircleValues — circle 允许的空或枚举值。
func PersonCircleValues() []string {
	return []string{
		PersonCircleFamily, PersonCirclePartner, PersonCircleFriend,
		PersonCircleColleague, PersonCircleNeighbor, PersonCircleOther,
	}
}

// Person — 人物卡（只增不物理删；merged/forgotten 为软状态）。
type Person struct {
	ID              string     `gorm:"primaryKey;size:36" json:"id"`
	UserID          string     `gorm:"size:36;not null;index:idx_people_user_status,priority:1" json:"user_id"`
	Name            string     `gorm:"size:64;not null" json:"name"`
	Aliases         string     `gorm:"type:text;not null" json:"aliases"` // JSON []string
	Circle          string     `gorm:"size:16;not null;default:''" json:"circle"`
	Relation        string     `gorm:"size:128;not null;default:''" json:"relation"`
	IsCore          bool       `gorm:"not null;default:false;index:idx_people_user_status_core,priority:3" json:"is_core"`
	Summary         string     `gorm:"type:text;not null" json:"summary"`
	Status          string     `gorm:"size:16;not null;default:active;index:idx_people_user_status,priority:2;index:idx_people_user_status_core,priority:2" json:"status"`
	MergedInto      *string    `gorm:"size:36" json:"merged_into,omitempty"`
	LastMentionedAt *time.Time `json:"last_mentioned_at,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

// PersonFact — 人物事实（用户原话 / memory / profile 原文）。
type PersonFact struct {
	ID           string    `gorm:"primaryKey;size:36" json:"id"`
	UserID       string    `gorm:"size:36;not null;index:idx_person_facts_user_status,priority:1" json:"user_id"`
	PersonID     string    `gorm:"size:36;not null;index:idx_person_facts_person_status_said,priority:1;uniqueIndex:uniq_person_fact_source_quote,priority:1" json:"person_id"`
	Quote        string    `gorm:"type:text;not null" json:"quote"`
	QuoteHash    string    `gorm:"size:64;not null;uniqueIndex:uniq_person_fact_source_quote,priority:4" json:"quote_hash"`
	Topic        string    `gorm:"size:32;not null;default:''" json:"topic"`
	SaidAt       time.Time `gorm:"index:idx_person_facts_person_status_said,priority:3" json:"said_at"`
	SourceType   string    `gorm:"size:16;not null;uniqueIndex:uniq_person_fact_source_quote,priority:2" json:"source_type"`
	SourceID     string    `gorm:"size:64;not null;default:'';uniqueIndex:uniq_person_fact_source_quote,priority:3" json:"source_id"`
	SourceConvID *string   `gorm:"size:36;index" json:"source_conv_id,omitempty"`
	EventID      *string   `gorm:"size:36" json:"event_id,omitempty"`
	MemoryID     *string   `gorm:"size:36" json:"memory_id,omitempty"`
	Status       string    `gorm:"size:16;not null;default:active;index:idx_person_facts_person_status_said,priority:2;index:idx_person_facts_user_status,priority:2" json:"status"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// PersonTopic — 用户级 topic 词表（含种子与 embedding）。
type PersonTopic struct {
	ID        string    `gorm:"primaryKey;size:36" json:"id"`
	UserID    string    `gorm:"size:36;not null;uniqueIndex:uniq_person_topic_user_name,priority:1" json:"user_id"`
	Name      string    `gorm:"size:32;not null;uniqueIndex:uniq_person_topic_user_name,priority:2" json:"name"`
	Embedding string    `gorm:"type:text" json:"embedding"` // JSON []float64
	IsSeed    bool      `gorm:"not null;default:false" json:"is_seed"`
	CreatedAt time.Time `gorm:"autoCreateTime" json:"created_at"`
}

// PersonBuildRun 状态。
const (
	PersonBuildStatusApplied    = "applied"
	PersonBuildStatusRolledBack = "rolled_back"
)

// PersonBuildRun — person-build 每次用户级构建记录（manifest 含完整行快照，供回滚）。
type PersonBuildRun struct {
	ID           string     `gorm:"primaryKey;size:36" json:"id"`
	BatchID      string     `gorm:"size:36;not null;index" json:"batch_id"`
	UserID       string     `gorm:"size:36;not null;index:idx_person_build_runs_user_created,priority:1" json:"user_id"`
	Mode         string     `gorm:"size:16;not null" json:"mode"`
	Status       string     `gorm:"size:16;not null;default:applied" json:"status"`
	ManifestJSON string     `gorm:"type:longtext;not null" json:"manifest_json"`
	CreatedAt    time.Time  `gorm:"autoCreateTime;index:idx_person_build_runs_user_created,priority:2" json:"created_at"`
	RolledBackAt *time.Time `json:"rolled_back_at,omitempty"`
}
