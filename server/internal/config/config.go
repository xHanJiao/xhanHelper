package config

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"go.uber.org/zap"
	"gopkg.in/yaml.v3"
	"xhan-helper/internal/logging"
)

// BJ 北京时间（Asia/Shanghai），格式化时间前先 .In(BJ) 统一时区
var BJ *time.Location

func init() {
	var err error
	BJ, err = time.LoadLocation("Asia/Shanghai")
	if err != nil {
		panic(fmt.Sprintf("load timezone Asia/Shanghai: %v", err))
	}
}

// Config — 顶层配置
type Config struct {
	Server            ServerConfig            `yaml:"server"`
	DB                DBConfig                `yaml:"db"`
	LLM               LLMConfig               `yaml:"llm"`
	LLMBg             LLMConfig               `yaml:"llm_bg"` // 后台任务专用 LLM（可选；model 为空则回退主 LLM）
	Embedding         EmbeddingConfig         `yaml:"embedding"`
	Retrieval         RetrievalConfig         `yaml:"retrieval"`
	EventAssembly     EventAssemblyConfig     `yaml:"event_assembly"`
	WebTools          WebToolsConfig          `yaml:"web_tools"`
	ImageGen          ImageGenConfig          `yaml:"image_gen"`
	SubAgent          SubAgentConfig          `yaml:"subagent"`
	Proactive         ProactiveConfig         `yaml:"proactive"`
	Chat              ChatConfig              `yaml:"chat"`
	Archive           ArchiveConfig           `yaml:"archive"`
	ToolProjection    ToolProjectionConfig    `yaml:"tool_projection"`
	RawContents       RawContentsConfig       `yaml:"raw_contents"`
	Compaction        CompactionConfig        `yaml:"compaction"`
	Storage           StorageConfig           `yaml:"storage"`
	Backup            BackupConfig            `yaml:"backup"`
	Snowflake         SnowflakeConfig         `yaml:"snowflake"`
	Vector            VectorConfig            `yaml:"vector"`
	Voice             VoiceConfig             `yaml:"voice"`
	Artifact          ArtifactConfig          `yaml:"artifact"`
	GlobalDefaultRole GlobalDefaultRoleConfig `yaml:"global_default_role"`
	Person            PersonConfig            `yaml:"person"`
}

// PersonConfig — 人物实体注入/构建配置（UX 旋钮；默认值只是起点）。
type PersonConfig struct {
	LoopMaxIterations    int     `yaml:"loop_max_iterations"`
	TopicDedupeSim       float64 `yaml:"topic_dedupe_sim"`
	MaxCards             int     `yaml:"max_cards"`
	MaxCandidates        int     `yaml:"max_candidates"`
	InjectFacts          int     `yaml:"inject_facts"`
	InjectBudgetChars    int     `yaml:"inject_budget_chars"`
	FactQuoteMaxChars    int     `yaml:"fact_quote_max_chars"`
	SummaryMaxRunes      int     `yaml:"summary_max_runes"`
	SummaryMinChars      int     `yaml:"summary_min_chars"`
	SummaryInputFacts    int     `yaml:"summary_input_facts"`
	SummaryInputMaxRunes int     `yaml:"summary_input_max_runes"`
	CoreRelationsMax     int     `yaml:"core_relations_max"`
	FactsPageSize        int     `yaml:"facts_page_size"`
	MaxSnapshotPeople    int     `yaml:"max_snapshot_people"`
}

// Person schema 硬上限常量（固定，不随运行配置变化；与 ctxresource 校验常量同值，单测钉住）。
const (
	PersonSchemaSummaryMaxRunes   = 4000
	PersonSchemaFactQuoteMaxRunes = 2000
	PersonSchemaFactsPageSizeMax  = 50
)

// Person 默认值（与 conf/config.yaml 对齐）。
const (
	PersonDefaultLoopMaxIterations    = 8
	PersonDefaultTopicDedupeSim       = 0.85
	PersonDefaultMaxCards             = 5
	PersonDefaultMaxCandidates        = 3
	PersonDefaultInjectFacts          = 3
	PersonDefaultInjectBudgetChars    = 6000
	PersonDefaultFactQuoteMaxChars    = 200
	PersonDefaultSummaryMaxRunes      = 1200
	PersonDefaultSummaryMinChars      = 200
	PersonDefaultSummaryInputFacts    = 30
	PersonDefaultSummaryInputMaxRunes = 8000
	PersonDefaultCoreRelationsMax     = 12
	PersonDefaultFactsPageSize        = 20
	PersonDefaultMaxSnapshotPeople    = 8
)

// applyPersonDefaults 填充默认值并校验；非法值让启动失败。
func applyPersonDefaults(c *PersonConfig) error {
	if c.LoopMaxIterations == 0 {
		c.LoopMaxIterations = PersonDefaultLoopMaxIterations
	}
	if c.TopicDedupeSim == 0 {
		c.TopicDedupeSim = PersonDefaultTopicDedupeSim
	}
	if c.MaxCards == 0 {
		c.MaxCards = PersonDefaultMaxCards
	}
	if c.MaxCandidates == 0 {
		c.MaxCandidates = PersonDefaultMaxCandidates
	}
	if c.InjectFacts == 0 {
		c.InjectFacts = PersonDefaultInjectFacts
	}
	if c.InjectBudgetChars == 0 {
		c.InjectBudgetChars = PersonDefaultInjectBudgetChars
	}
	if c.FactQuoteMaxChars == 0 {
		c.FactQuoteMaxChars = PersonDefaultFactQuoteMaxChars
	}
	if c.SummaryMaxRunes == 0 {
		c.SummaryMaxRunes = PersonDefaultSummaryMaxRunes
	}
	if c.SummaryMinChars == 0 {
		c.SummaryMinChars = PersonDefaultSummaryMinChars
	}
	if c.SummaryInputFacts == 0 {
		c.SummaryInputFacts = PersonDefaultSummaryInputFacts
	}
	if c.SummaryInputMaxRunes == 0 {
		c.SummaryInputMaxRunes = PersonDefaultSummaryInputMaxRunes
	}
	if c.CoreRelationsMax == 0 {
		c.CoreRelationsMax = PersonDefaultCoreRelationsMax
	}
	if c.FactsPageSize == 0 {
		c.FactsPageSize = PersonDefaultFactsPageSize
	}
	if c.MaxSnapshotPeople == 0 {
		c.MaxSnapshotPeople = PersonDefaultMaxSnapshotPeople
	}
	for _, f := range []struct {
		key string
		val int
	}{
		{"loop_max_iterations", c.LoopMaxIterations},
		{"max_cards", c.MaxCards},
		{"max_candidates", c.MaxCandidates},
		{"inject_facts", c.InjectFacts},
		{"inject_budget_chars", c.InjectBudgetChars},
		{"fact_quote_max_chars", c.FactQuoteMaxChars},
		{"summary_max_runes", c.SummaryMaxRunes},
		{"summary_min_chars", c.SummaryMinChars},
		{"summary_input_facts", c.SummaryInputFacts},
		{"summary_input_max_runes", c.SummaryInputMaxRunes},
		{"core_relations_max", c.CoreRelationsMax},
		{"facts_page_size", c.FactsPageSize},
		{"max_snapshot_people", c.MaxSnapshotPeople},
	} {
		if f.val <= 0 {
			return fmt.Errorf("person.%s must be > 0 (got %d)", f.key, f.val)
		}
	}
	if c.TopicDedupeSim <= 0 || c.TopicDedupeSim > 1 {
		return fmt.Errorf("person.topic_dedupe_sim must be in (0,1] (got %v)", c.TopicDedupeSim)
	}
	if c.SummaryMinChars > c.SummaryMaxRunes {
		return fmt.Errorf("person.summary_min_chars (%d) must be <= summary_max_runes (%d)", c.SummaryMinChars, c.SummaryMaxRunes)
	}
	if c.SummaryMaxRunes > PersonSchemaSummaryMaxRunes {
		return fmt.Errorf("person.summary_max_runes (%d) must be <= %d", c.SummaryMaxRunes, PersonSchemaSummaryMaxRunes)
	}
	if c.FactQuoteMaxChars > PersonSchemaFactQuoteMaxRunes {
		return fmt.Errorf("person.fact_quote_max_chars (%d) must be <= %d", c.FactQuoteMaxChars, PersonSchemaFactQuoteMaxRunes)
	}
	if c.FactsPageSize > PersonSchemaFactsPageSizeMax {
		return fmt.Errorf("person.facts_page_size (%d) must be <= %d", c.FactsPageSize, PersonSchemaFactsPageSizeMax)
	}
	return nil
}

// DefaultPersonConfig 返回 person.* 默认值配置。
func DefaultPersonConfig() PersonConfig {
	c := PersonConfig{}
	if err := applyPersonDefaults(&c); err != nil {
		panic(fmt.Sprintf("config: default person config invalid: %v", err))
	}
	return c
}

// Effective 用默认值补全零值字段（测试/直构 Orchestrator 兜底）。
func (c PersonConfig) Effective() PersonConfig {
	d := DefaultPersonConfig()
	mergePersonConfig(&d, &c)
	return d
}

// mergePersonConfig 非零值覆盖。
func mergePersonConfig(dst, src *PersonConfig) {
	if src.LoopMaxIterations != 0 {
		dst.LoopMaxIterations = src.LoopMaxIterations
	}
	if src.TopicDedupeSim != 0 {
		dst.TopicDedupeSim = src.TopicDedupeSim
	}
	if src.MaxCards != 0 {
		dst.MaxCards = src.MaxCards
	}
	if src.MaxCandidates != 0 {
		dst.MaxCandidates = src.MaxCandidates
	}
	if src.InjectFacts != 0 {
		dst.InjectFacts = src.InjectFacts
	}
	if src.InjectBudgetChars != 0 {
		dst.InjectBudgetChars = src.InjectBudgetChars
	}
	if src.FactQuoteMaxChars != 0 {
		dst.FactQuoteMaxChars = src.FactQuoteMaxChars
	}
	if src.SummaryMaxRunes != 0 {
		dst.SummaryMaxRunes = src.SummaryMaxRunes
	}
	if src.SummaryMinChars != 0 {
		dst.SummaryMinChars = src.SummaryMinChars
	}
	if src.SummaryInputFacts != 0 {
		dst.SummaryInputFacts = src.SummaryInputFacts
	}
	if src.SummaryInputMaxRunes != 0 {
		dst.SummaryInputMaxRunes = src.SummaryInputMaxRunes
	}
	if src.CoreRelationsMax != 0 {
		dst.CoreRelationsMax = src.CoreRelationsMax
	}
	if src.FactsPageSize != 0 {
		dst.FactsPageSize = src.FactsPageSize
	}
	if src.MaxSnapshotPeople != 0 {
		dst.MaxSnapshotPeople = src.MaxSnapshotPeople
	}
}

// VectorConfig — 向量内存治理配置
type VectorConfig struct {
	MessageRetentionDays  int      `yaml:"message_retention_days"`   // message 向量保留天数，<=0 关闭
	SummaryRetentionDays  int      `yaml:"summary_retention_days"`   // summary 向量保留天数，<=0 关闭
	EvictIntervalHours    int      `yaml:"evict_interval_hours"`     // 逐出扫描间隔（小时），<=0 默认 24
	VacuumFreeThresholdMB int      `yaml:"vacuum_free_threshold_mb"` // 删行后空闲页超此 MB 才 VACUUM；<=0 关闭（默认 64）
	ChunkDisabledParents  []string `yaml:"chunk_disabled_parents"`   // 不再建 chunk 的父类型（短文本由 full 向量覆盖）
}

// ChatConfig — 对话配置
type ChatConfig struct {
	// IdlePostprocessMinutes — 会话空闲后处理防抖时长（分钟），默认 30。
	// 未配置（<=0）时回退旧 session_gap_minutes（>0 时打一次 deprecated 日志），否则 30。
	IdlePostprocessMinutes int `yaml:"idle_postprocess_minutes"`
	// Deprecated: 旧 session 间隔键，仅作为 idle_postprocess_minutes 的兼容回退，不再新写。
	SessionGapMinutes int `yaml:"session_gap_minutes"`
	// Deprecated: 历史窗口/摘要附着键（不再读取；保留字段与配置解析兼容旧 config.yaml）。
	HistoryRounds           int      `yaml:"history_rounds"`
	RecentUserMsgs          int      `yaml:"recent_user_msgs"`
	RecentMaxChars          int      `yaml:"recent_max_chars"`
	MaxWindowRounds         int      `yaml:"max_window_rounds"`
	SummaryAttachCount      int      `yaml:"summary_attach_count"`
	SummaryAttachMaxDays    int      `yaml:"summary_attach_max_days"`
	SummaryDedupThreshold   float64  `yaml:"summary_dedup_threshold"`
	ToolExcludes            []string `yaml:"tool_excludes"`              // 对 LLM 隐藏的工具名列表（控 token 成本），默认空
	SubAgentOnlyClientTools []string `yaml:"subagent_only_client_tools"` // 对主循环隐藏的客户端工具组（plan/work 共用同一工具集，开关对两者同样生效）；P3 起主循环固定 fs 只读 + shell.run + browser.list_tabs。填 [fs, shell] 可进一步隐藏
	ImageReplayRounds       int      `yaml:"image_replay_rounds"`        // 历史消息重放图片的最近轮数，默认 10（图片 token 烧钱，不随文本缓存复用）
}

// ChatDefaultIdlePostprocessMinutes — 会话空闲后处理默认防抖时长（分钟）。
const ChatDefaultIdlePostprocessMinutes = 30

// ChatDefaultRecentMaxChars — Deprecated: 旧 <recent> 单条消息默认截断字数（保留常量供旧配置默认填充兼容）。
const ChatDefaultRecentMaxChars = 2000

// ArchiveConfig — 会话自动归档配置
type ArchiveConfig struct {
	AfterDays       int `yaml:"after_days"`       // 无活动天数超过则自动归档；<=0 关闭
	IntervalMinutes int `yaml:"interval_minutes"` // 归档扫描间隔（分钟），<=0 默认 1440（每日一次）
}

// ToolProjectionConfig — 工具结果默认投影配置
type ToolProjectionConfig struct {
	DefaultMaxChars int `yaml:"default_max_chars"` // 默认投影阈值（rune，整条 tool.Result JSON 序列化后），默认 10000
}

// RawContentsConfig — 工具原文存储（raw_contents）清理配置。
// TTL 天数跟随 archive.after_days；archive.after_days<=0（关闭归档）时回退默认 14 天。
type RawContentsConfig struct {
	PurgeAfterHours      int `yaml:"purge_after_hours"`      // 软删后宽限多少小时再物理删除，默认 24
	CleanupIntervalHours int `yaml:"cleanup_interval_hours"` // 清理扫描间隔（小时），默认 24
	CleanupBatchRows     int `yaml:"cleanup_batch_rows"`     // 每批清理行数，默认 500
}

// CompactionConfig — 会话上下文压缩（compaction）配置。
// threshold_tokens 为 nil 用默认 150000；显式 <=0 关闭自动压缩（手动仍可用）。
type CompactionConfig struct {
	ThresholdTokens       *int `yaml:"threshold_tokens"`         // 自动触发阈值（tokens）；nil=默认 150000，<=0 关闭自动
	KeepTokens            int  `yaml:"keep_tokens"`              // 保留尾段预算（tokens）；0=默认 15000
	MaxOutputTokens       int  `yaml:"max_output_tokens"`        // 摘要输出上限（tokens）；0=默认 32000（对齐 opencode 32k 输出地板）
	ResourceExtraMaxChars *int `yaml:"resource_extra_max_chars"` // checkpoint resource_extra 渲染后上限（runes）；nil=默认 50000，<=0 不裁剪
}

const (
	CompactionDefaultThresholdTokens    = 150000
	CompactionDefaultKeepTokens         = 15000
	CompactionDefaultMaxOutputTokens    = 32000
	CompactionDefaultResourceExtraRunes = 50000
	// CompactionWindowReserveTokens — 阈值夹到模型窗口时预留的 token 余量。
	CompactionWindowReserveTokens = 16000
)

// EffectiveThresholdTokens 返回配置阈值：nil 用默认 150000；<=0 表示关闭自动压缩。
func (c CompactionConfig) EffectiveThresholdTokens() int {
	if c.ThresholdTokens == nil {
		return CompactionDefaultThresholdTokens
	}
	return *c.ThresholdTokens
}

func (c CompactionConfig) EffectiveKeepTokens() int {
	if c.KeepTokens <= 0 {
		return CompactionDefaultKeepTokens
	}
	return c.KeepTokens
}

func (c CompactionConfig) EffectiveMaxOutputTokens() int {
	if c.MaxOutputTokens <= 0 {
		return CompactionDefaultMaxOutputTokens
	}
	return c.MaxOutputTokens
}

// EffectiveResourceExtraMaxChars 返回 checkpoint resource_extra 渲染后上限；nil=默认 50000，显式 <=0 = 不裁剪。
func (c CompactionConfig) EffectiveResourceExtraMaxChars() int {
	if c.ResourceExtraMaxChars == nil {
		return CompactionDefaultResourceExtraRunes
	}
	return *c.ResourceExtraMaxChars
}

// EffectiveCompactionThreshold 返回夹取后的自动压缩阈值。
// 阈值大于模型窗口（context_window / strong_context_window 取较小正值）时夹到 window - 预留，
// 第二个返回值为 true 表示发生了夹取（启动时打一次配置告警）。
func (c *Config) EffectiveCompactionThreshold() (int, bool) {
	th := c.Compaction.EffectiveThresholdTokens()
	if th <= 0 {
		return th, false
	}
	window := 0
	for _, w := range []int{c.LLM.ContextWindow, c.LLM.StrongContextWindow} {
		if w > 0 && (window == 0 || w < window) {
			window = w
		}
	}
	if window > 0 && th > window-CompactionWindowReserveTokens {
		clamped := window - CompactionWindowReserveTokens
		if clamped < 1 {
			clamped = 1
		}
		return clamped, clamped != th
	}
	return th, false
}

// RawContentDefaultRetentionDays — archive.after_days<=0 时 raw_contents 的回退 TTL 天数。
const RawContentDefaultRetentionDays = 14

// RawContentRetentionDays 返回 raw_contents 的 TTL 天数：跟随 archive.after_days；
// <=0（关闭归档）时回退默认 14 天，第二个返回值表示是否触发了回退（供启动告警一次）。
func (c *Config) RawContentRetentionDays() (int, bool) {
	if c.Archive.AfterDays <= 0 {
		return RawContentDefaultRetentionDays, true
	}
	return c.Archive.AfterDays, false
}

// StorageConfig — 图片存储配置（图床：文档配图 + 聊天图片输入共用）
type StorageConfig struct {
	ImageDir                string `yaml:"image_dir"`                      // 图片根目录（相对 server 运行目录），默认 data/images
	MaxImageBytes           int64  `yaml:"max_image_bytes"`                // 单图大小上限，默认 32 MiB（对齐 DeepSeek 单图上限）
	ImageTTLDays            int    `yaml:"image_ttl_days"`                 // 被消息引用过的图保留天数；0=默认 15，<0=关闭该类过期清理（文件缺失自愈恒开）
	ImageOrphanTTLDays      int    `yaml:"image_orphan_ttl_days"`          // 从未被引用的图保留天数；0=默认 3，<0=关闭该类过期清理（文件缺失自愈恒开）
	ImageCleanupIntervalMin int    `yaml:"image_cleanup_interval_minutes"` // 清理扫描间隔（分钟），<=0 默认 720（12 小时）
}

// BackupConfig — 本地数据备份配置（仅本地模式生效；云端忽略）
type BackupConfig struct {
	Enabled      bool   `yaml:"enabled"`       // 总开关（默认关，由 Swift 设置页经 env 注入）
	Dest         string `yaml:"dest"`          // 备份目标目录（可为 iCloud Drive 路径）
	IntervalDays int    `yaml:"interval_days"` // 备份间隔天数，<=0 视为 1
	DailyKeep    int    `yaml:"daily_keep"`    // 保留最近几次，<=0 视为 3
	WeeklyKeep   int    `yaml:"weekly_keep"`   // 额外保留几份「≥7 天前」的，<=0 视为 1
}

// WebToolsConfig — 联网工具（DeepSeek 官方 Search / Fetch）配置。
// 设计见 docs/design/web-tools/design.md。key 缺省回退 llm.api_key；enabled 但没有可用 key
// 时启动只告警、不注册（可选能力，不 panic）。
type WebToolsConfig struct {
	Enabled               bool   `yaml:"enabled"`                  // 是否注册 web 工具组（默认 false）
	APIKey                string `yaml:"api_key"`                  // 空则回退 llm.api_key（仅 provider=deepseek 时）
	BaseURL               string `yaml:"base_url"`                 // 默认 https://api.deepseek.com
	TimeoutSeconds        int    `yaml:"timeout_seconds"`          // 单次 HTTP 超时秒数，默认 30
	SearchCount           int    `yaml:"search_count"`             // 模型不传 count 时的条数，默认 5；模型传值夹在 1..20
	MaxContentChars       int    `yaml:"max_content_chars"`        // fetch 正文 / search 单条正文的字符上限，默认 2500
	SearchMaxChars        int    `yaml:"search_max_chars"`         // search 结果投影总预算（字符），默认 3500；超出则截条并在 note 说明
	SearchSummaryMaxChars int    `yaml:"search_summary_max_chars"` // search 单条摘要上限（字符），默认 500
	DailyLimit            int    `yaml:"daily_limit"`              // 每日 search+fetch 合计上限，默认 1000；<0 不限制
}

// ImageGenConfig — 图片生成（方舟 Seedream）配置。设计见 docs/design/image-generation/design.md。
// enabled 用指针：base 显式 false，local/dev 覆盖 true；merge 需要区分「未配置」。
type ImageGenConfig struct {
	Enabled           *bool  `yaml:"enabled"`  // nil = 关闭；显式 true 才注册工具
	Provider          string `yaml:"provider"` // v1 只有 ark
	APIKey            string `yaml:"api_key"`  // 空则回退 embedding.api_key（同一个 Ark 账号）
	BaseURL           string `yaml:"base_url"` // 默认 https://ark.cn-beijing.volces.com/api/v3
	Model             string `yaml:"model"`    // 默认 doubao-seedream-5-0-flash-260915
	DefaultResolution string `yaml:"default_resolution"`
	TimeoutSeconds    int    `yaml:"timeout_seconds"`
	DailyLimit        int    `yaml:"daily_limit"` // <0 不限制
	Watermark         bool   `yaml:"watermark"`
}

// IsEnabled 是否注册生图工具（nil=未显式配置 → 关）。
func (c *ImageGenConfig) IsEnabled() bool {
	return c.Enabled != nil && *c.Enabled
}

const (
	SubAgentDefaultMaxIterations             = 20
	SubAgentDefaultTimeoutSeconds            = 600
	SubAgentDefaultMaxIterationsLimit        = 40
	SubAgentDefaultTimeoutSecondsLimit       = 1800
	SubAgentDefaultCompactionThresholdTokens = 50000
	SubAgentDefaultReasoningEffort           = "low"
)

// SubAgentConfig — 子 agent（task 工具）配置
type SubAgentConfig struct {
	ExploreMaxIterations      int    `yaml:"explore_max_iterations"`      // worker 最大轮次（含强制收敛轮），默认 20（19 轮工具 + 1 轮强制收敛）
	ExploreTimeoutSeconds     int    `yaml:"explore_timeout_seconds"`     // worker 执行超时秒数，默认 600
	MaxIterationsLimit        int    `yaml:"max_iterations_limit"`        // 单任务 max_iterations 硬上限，默认 40
	TimeoutSecondsLimit       int    `yaml:"timeout_seconds_limit"`       // 单任务 timeout_seconds 硬上限，默认 1800
	CompactionThresholdTokens int    `yaml:"compaction_threshold_tokens"` // worker 续跑前同步压缩阈值，默认 50000
	ReasoningEffort           string `yaml:"reasoning_effort"`            // worker thinking 档位：none|low|high|max，默认 low（none 关闭思考）
	UserContextEnabled        *bool  `yaml:"user_context_enabled"`        // 是否向主 LLM 注入 retrieval worker 触发规则（纯 prompt 引导的保险丝）；nil=未显式配置，沿用 base
}

// EffectiveReasoningEffort 返回 worker 思考档位（空值用默认 low）。
func (s SubAgentConfig) EffectiveReasoningEffort() string {
	if v := strings.ToLower(strings.TrimSpace(s.ReasoningEffort)); v != "" {
		return v
	}
	return SubAgentDefaultReasoningEffort
}

// EffectiveCompactionThresholdTokens 返回 worker 压缩阈值（<=0 用默认 50000）。
func (s SubAgentConfig) EffectiveCompactionThresholdTokens() int {
	if s.CompactionThresholdTokens <= 0 {
		return SubAgentDefaultCompactionThresholdTokens
	}
	return s.CompactionThresholdTokens
}

// BackgroundTasksDisabled 是否禁用全部后台任务（nil=未显式配置 → false）。
func (s *ServerConfig) BackgroundTasksDisabled() bool {
	return s.DisableBackgroundTasks != nil && *s.DisableBackgroundTasks
}

// PromptUserContext 是否注入 retrieval worker 触发规则（nil=未显式配置 → false）。
func (s *SubAgentConfig) PromptUserContext() bool {
	return s.UserContextEnabled != nil && *s.UserContextEnabled
}

// ProactiveConfig — 主动任务（proactive）配置，见 docs/design/proactive/tech-design.md §5.5。
type ProactiveConfig struct {
	TickSeconds                int                       `yaml:"tick_seconds"`
	CatchUpWindowHours         int                       `yaml:"catch_up_window_hours"`
	MaxOccurrencesPerDay       int                       `yaml:"max_occurrences_per_day"`
	ScanBatch                  int                       `yaml:"scan_batch"`
	MaxConcurrentRuns          int                       `yaml:"max_concurrent_runs"`
	ConfirmationTimeoutSeconds int                       `yaml:"confirmation_timeout_seconds"`
	DeliveryTTLDays            int                       `yaml:"delivery_ttl_days"`
	DefaultTimezone            string                    `yaml:"default_timezone"`
	DefaultMaxAttempts         int                       `yaml:"default_max_attempts"`
	DefaultDeadlineHours       int                       `yaml:"default_deadline_hours"`
	RunTimeoutSeconds          int                       `yaml:"run_timeout_seconds"`
	RunTimeoutSecondsLimit     int                       `yaml:"run_timeout_seconds_limit"`
	MaxIterations              int                       `yaml:"max_iterations"`
	MaxIterationsLimit         int                       `yaml:"max_iterations_limit"`
	ClientPollSeconds          int                       `yaml:"client_poll_seconds"`
	ClientRetryDelaySeconds    int                       `yaml:"client_retry_delay_seconds"`
	Reflection                 ProactiveReflectionConfig `yaml:"reflection"`
}

// ProactiveReflectionConfig — 主动发现（reflection）配置，见 docs/design/proactive-reflection/tech-design.md §3。
type ProactiveReflectionConfig struct {
	ClientActiveMinutes    int `yaml:"client_active_minutes"`
	IdleResetSeconds       int `yaml:"idle_reset_seconds"`
	MinIntervalMinutes     int `yaml:"min_interval_minutes"`
	MaxEvaluationsPerDay   int `yaml:"max_evaluations_per_day"`
	MaxDeliveriesPerDay    int `yaml:"max_deliveries_per_day"`
	RunTimeoutSeconds      int `yaml:"run_timeout_seconds"`
	MaxIterations          int `yaml:"max_iterations"`
	MaxResearchSubagents   int `yaml:"max_research_subagents"`
	ResearchMaxIterations  int `yaml:"research_max_iterations"`
	ResearchTimeoutSeconds int `yaml:"research_timeout_seconds"`
	FollowUpSoftDays       int `yaml:"follow_up_soft_days"`
	FollowUpHardDays       int `yaml:"follow_up_hard_days"`

	// 0 是合法取值（不限制 / 禁用 research），需区分「未配置」与显式 0。
	minIntervalSet          bool
	maxResearchSubagentsSet bool
}

// UnmarshalYAML — 记录可为 0 的字段是否显式出现，供默认值与 merge 判断。
func (c *ProactiveReflectionConfig) UnmarshalYAML(value *yaml.Node) error {
	type raw ProactiveReflectionConfig
	var r raw
	if err := value.Decode(&r); err != nil {
		return err
	}
	*c = ProactiveReflectionConfig(r)
	for i := 0; i+1 < len(value.Content); i += 2 {
		switch value.Content[i].Value {
		case "min_interval_minutes":
			c.minIntervalSet = true
		case "max_research_subagents":
			c.maxResearchSubagentsSet = true
		}
	}
	return nil
}

const (
	ProactiveDefaultTickSeconds                = 30
	ProactiveDefaultCatchUpWindowHours         = 24
	ProactiveDefaultMaxOccurrencesPerDay       = 96
	ProactiveDefaultScanBatch                  = 200
	ProactiveDefaultMaxConcurrentRuns          = 2
	ProactiveDefaultConfirmationTimeoutSeconds = 120
	ProactiveDefaultDeliveryTTLDays            = 7
	ProactiveDefaultTimezone                   = "Asia/Shanghai"
	ProactiveDefaultMaxAttempts                = 6
	ProactiveDefaultDeadlineHours              = 6
	ProactiveDefaultRunTimeoutSeconds          = 1800
	ProactiveDefaultRunTimeoutSecondsLimit     = 3600
	ProactiveDefaultMaxIterations              = 100
	ProactiveDefaultMaxIterationsLimit         = 200
	ProactiveDefaultClientPollSeconds          = 30
	ProactiveDefaultClientRetryDelaySeconds    = 30

	ProactiveReflectionDefaultClientActiveMinutes    = 30
	ProactiveReflectionDefaultIdleResetSeconds       = 180
	ProactiveReflectionDefaultMinIntervalMinutes     = 240
	ProactiveReflectionDefaultMaxEvaluationsPerDay   = 2
	ProactiveReflectionDefaultMaxDeliveriesPerDay    = 2
	ProactiveReflectionDefaultRunTimeoutSeconds      = 600
	ProactiveReflectionDefaultMaxIterations          = 60
	ProactiveReflectionDefaultMaxResearchSubagents   = 2
	ProactiveReflectionDefaultResearchMaxIterations  = 8
	ProactiveReflectionDefaultResearchTimeoutSeconds = 180
	ProactiveReflectionDefaultFollowUpSoftDays       = 7
	ProactiveReflectionDefaultFollowUpHardDays       = 30
)

// applyProactiveDefaults 填充默认值并校验主动任务配置；非法值让启动失败。
func applyProactiveDefaults(c *ProactiveConfig) error {
	type check struct {
		name, key string
		val, def  int
		min, max  int
	}
	checks := []check{
		{"tick_seconds", "proactive.tick_seconds", c.TickSeconds, ProactiveDefaultTickSeconds, 1, 3600},
		{"catch_up_window_hours", "proactive.catch_up_window_hours", c.CatchUpWindowHours, ProactiveDefaultCatchUpWindowHours, 1, 168},
		{"max_occurrences_per_day", "proactive.max_occurrences_per_day", c.MaxOccurrencesPerDay, ProactiveDefaultMaxOccurrencesPerDay, 1, 1440},
		{"scan_batch", "proactive.scan_batch", c.ScanBatch, ProactiveDefaultScanBatch, 1, 1000},
		{"max_concurrent_runs", "proactive.max_concurrent_runs", c.MaxConcurrentRuns, ProactiveDefaultMaxConcurrentRuns, 1, 8},
		{"confirmation_timeout_seconds", "proactive.confirmation_timeout_seconds", c.ConfirmationTimeoutSeconds, ProactiveDefaultConfirmationTimeoutSeconds, 1, 600},
		{"delivery_ttl_days", "proactive.delivery_ttl_days", c.DeliveryTTLDays, ProactiveDefaultDeliveryTTLDays, 1, 365},
		{"default_max_attempts", "proactive.default_max_attempts", c.DefaultMaxAttempts, ProactiveDefaultMaxAttempts, 1, 20},
		{"default_deadline_hours", "proactive.default_deadline_hours", c.DefaultDeadlineHours, ProactiveDefaultDeadlineHours, 1, 72},
		{"client_poll_seconds", "proactive.client_poll_seconds", c.ClientPollSeconds, ProactiveDefaultClientPollSeconds, 1, 300},
		{"client_retry_delay_seconds", "proactive.client_retry_delay_seconds", c.ClientRetryDelaySeconds, ProactiveDefaultClientRetryDelaySeconds, 1, 300},
	}
	for i, ck := range checks {
		v := ck.val
		if v < 0 {
			return fmt.Errorf("%s 非法: %d（必须 >= 0；0 用默认 %d）", ck.key, v, ck.def)
		}
		if v == 0 {
			v = ck.def
		}
		if v < ck.min || v > ck.max {
			return fmt.Errorf("%s=%d 超出范围 [%d, %d]", ck.key, v, ck.min, ck.max)
		}
		switch i {
		case 0:
			c.TickSeconds = v
		case 1:
			c.CatchUpWindowHours = v
		case 2:
			c.MaxOccurrencesPerDay = v
		case 3:
			c.ScanBatch = v
		case 4:
			c.MaxConcurrentRuns = v
		case 5:
			c.ConfirmationTimeoutSeconds = v
		case 6:
			c.DeliveryTTLDays = v
		case 7:
			c.DefaultMaxAttempts = v
		case 8:
			c.DefaultDeadlineHours = v
		case 9:
			c.ClientPollSeconds = v
		case 10:
			c.ClientRetryDelaySeconds = v
		}
	}
	if err := applyProactiveReflectionDefaults(&c.Reflection); err != nil {
		return err
	}
	if c.DefaultTimezone == "" {
		c.DefaultTimezone = ProactiveDefaultTimezone
	}
	if _, err := time.LoadLocation(c.DefaultTimezone); err != nil {
		return fmt.Errorf("proactive.default_timezone=%q 非法: %v", c.DefaultTimezone, err)
	}
	if c.RunTimeoutSecondsLimit < 0 {
		return fmt.Errorf("proactive.run_timeout_seconds_limit 非法: %d", c.RunTimeoutSecondsLimit)
	}
	if c.RunTimeoutSecondsLimit == 0 {
		c.RunTimeoutSecondsLimit = ProactiveDefaultRunTimeoutSecondsLimit
	}
	if c.RunTimeoutSecondsLimit > 7200 {
		return fmt.Errorf("proactive.run_timeout_seconds_limit=%d 超出上限 7200", c.RunTimeoutSecondsLimit)
	}
	if c.RunTimeoutSeconds < 0 {
		return fmt.Errorf("proactive.run_timeout_seconds 非法: %d", c.RunTimeoutSeconds)
	}
	if c.RunTimeoutSeconds == 0 {
		c.RunTimeoutSeconds = ProactiveDefaultRunTimeoutSeconds
	}
	if c.RunTimeoutSeconds > c.RunTimeoutSecondsLimit {
		return fmt.Errorf("proactive.run_timeout_seconds=%d 不能大于 run_timeout_seconds_limit=%d", c.RunTimeoutSeconds, c.RunTimeoutSecondsLimit)
	}
	if c.MaxIterationsLimit < 0 {
		return fmt.Errorf("proactive.max_iterations_limit 非法: %d", c.MaxIterationsLimit)
	}
	if c.MaxIterationsLimit == 0 {
		c.MaxIterationsLimit = ProactiveDefaultMaxIterationsLimit
	}
	if c.MaxIterationsLimit > 500 {
		return fmt.Errorf("proactive.max_iterations_limit=%d 超出上限 500", c.MaxIterationsLimit)
	}
	if c.MaxIterations < 0 {
		return fmt.Errorf("proactive.max_iterations 非法: %d", c.MaxIterations)
	}
	if c.MaxIterations == 0 {
		c.MaxIterations = ProactiveDefaultMaxIterations
	}
	if c.MaxIterations > c.MaxIterationsLimit {
		return fmt.Errorf("proactive.max_iterations=%d 不能大于 max_iterations_limit=%d", c.MaxIterations, c.MaxIterationsLimit)
	}
	return nil
}

// GlobalDefaultRoleConfig — 全局默认角色（无 agent_id 时生效）
type GlobalDefaultRoleConfig struct {
	SystemPrompt string `yaml:"system_prompt"` // 全局默认角色 system prompt（Markdown）
}

// SnowflakeConfig — Snowflake ID 配置
type SnowflakeConfig struct {
	NodeID int64 `yaml:"node_id"`
}

// ServerConfig — HTTP 服务配置
type ServerConfig struct {
	Host                    string   `yaml:"host"` // 监听地址；空=所有网卡（云端），本地写 127.0.0.1
	Port                    int      `yaml:"port"`
	Mode                    string   `yaml:"mode"`                      // debug | release
	RegistrationEnabled     *bool    `yaml:"registration_enabled"`      // 是否允许新用户注册
	AllowedUsers            []string `yaml:"allowed_users"`             // 允许注册的用户名列表（空=全部允许）
	ProfileStartupMigration bool     `yaml:"profile_startup_migration"` // 启动时异步迁移旧画像（facts 空才迁，单用户场景用）
	// —— 记录循环（记忆决策循环）——
	RecordLoopMaxIterations   int      `yaml:"record_loop_max_iterations"`   // 决策循环轮数上限，默认 6
	MemoryNeighborTopK        int      `yaml:"memory_neighbor_top_k"`        // 预检索近邻条数（每域），默认 5
	MemoryNeighborThreshold   float64  `yaml:"memory_neighbor_threshold"`    // 预检索近邻相似度下限，默认 0.5
	MemoryConfirmThreshold    float64  `yaml:"memory_confirm_threshold"`     // NONE 时「再次确认」的近邻相似度下限，默认 0.80
	MemoryTopicReuseThreshold float64  `yaml:"memory_topic_reuse_threshold"` // topic 复用阈值，默认 0.80
	DisableBackgroundTasks    *bool    `yaml:"disable_background_tasks"`     // 禁用所有后台任务（摘要/画像/事件等）；nil=未显式配置，沿用 base
	SidecarURL                string   `yaml:"sidecar_url"`                  // Python sidecar MCP HTTP 地址
	TokenTTLMinutes           int      `yaml:"token_ttl_minutes"`            // token 过期时间（分钟），默认 5
	MaxTokensPerUser          int      `yaml:"max_tokens_per_user"`          // 同一用户最大 token 数，默认 8
	AdminUsers                []string `yaml:"admin_users"`                  // 管理员用户 ID 列表
	// —— 本地单用户模式（Mac 本地部署）——
	LocalSingleUser bool   `yaml:"local_single_user"` // 免账号密码：凭 local_token 直接进
	LocalUsername   string `yaml:"local_username"`    // 本地单用户的用户名（按它解析/创建，自动 admin）
	LocalToken      string `yaml:"local_token"`       // 本地访问令牌（app 生成，经 ${XHAN_LOCAL_TOKEN} 注入）
	LocalEnv        string `yaml:"local_env"`         // dev | prod：本环境标签，与 APP_ENV / 数据根 / token 前缀交叉断言（第 4 期）
	// ContentOrigin — 低权限内容域（灵阅内容端点 /a /s 与分享 iframe 的来源），release 必须 https 且与 WebOrigin 不同 host。
	ContentOrigin string `yaml:"content_origin"`
	// WebOrigin — Web 登录态主站来源（helper 域）；分享 wrapper 的 frame-ancestors 与 wrapper CSP frame-src 用。
	WebOrigin string `yaml:"web_origin"`
}

// ArtifactConfig — 灵阅安全 HTML Profile 配置。
// AllowScripts 是全局 kill switch（默认 false，进程启动时读取，修改需重启生效）；
// 有效 JS 模式 = AllowScripts && policy_version >= 1。
type ArtifactConfig struct {
	AllowScripts bool `yaml:"allow_scripts"`
}

// EffectiveJS — 某个策略版本在运行期是否允许内联 JS 执行。
func (a ArtifactConfig) EffectiveJS(policyVersion int) bool {
	return a.AllowScripts && policyVersion >= 1
}

// DBConfig — 数据库配置
type DBConfig struct {
	Driver   string `yaml:"driver"` // mysql | sqlite
	Host     string `yaml:"host"`
	Port     int    `yaml:"port"`
	Database string `yaml:"database"`
	User     string `yaml:"user"`
	Password string `yaml:"password"`
	Charset  string `yaml:"charset"`
}

// DSN 返回数据库连接串
func (d DBConfig) DSN() string {
	if d.Driver == "sqlite" {
		return d.Database // SQLite 直接返回文件路径
	}
	return fmt.Sprintf("%s:%s@tcp(%s:%d)/%s?charset=%s&parseTime=true",
		d.User, d.Password, d.Host, d.Port, d.Database, d.Charset)
}

// LLMConfig — LLM 厂商配置
type VerificationConfig struct {
	Enabled    bool   `yaml:"enabled"`     // 是否开启响应检验
	Model      string `yaml:"model"`       // 检验用模型：flash | pro，默认 flash
	MaxRetries int    `yaml:"max_retries"` // 最大重检验次数，默认 1
}

type LLMConfig struct {
	Provider              string             `yaml:"provider"` // doubao | deepseek | ark
	APIKey                string             `yaml:"api_key"`
	Model                 string             `yaml:"model"`                    // 弱模型（日常使用）
	StrongModel           string             `yaml:"strong_model"`             // 强模型（深度思考模式，可选，默认同 Model）
	BaseURL               string             `yaml:"base_url"`                 // LLM API 地址
	HTTPTimeoutSecs       int                `yaml:"http_timeout_secs"`        // Flash LLM HTTP 请求超时秒数，默认 120
	StrongHTTPTimeoutSecs int                `yaml:"strong_http_timeout_secs"` // Pro LLM HTTP 请求超时秒数，默认 600
	MaxIterations         int                `yaml:"max_iterations"`           // ReAct 最大迭代次数（默认 8）
	DefaultTemperature    *float64           `yaml:"default_temperature"`      // 默认采样温度，nil 则用 LLM 自身默认
	DefaultMaxTokens      *int               `yaml:"default_max_tokens"`       // 默认最大输出 token，nil 则用 LLM 自身默认
	ContextWindow         int                `yaml:"context_window"`           // 弱模型（model）上下文窗口 token 上限，用于 UI 展示占用比
	StrongContextWindow   int                `yaml:"strong_context_window"`    // 强模型（strong_model）上下文窗口 token 上限
	ToolMaxConcurrency    int                `yaml:"tool_max_concurrency"`     // 工具并发执行上限，0=不限制，默认 0
	Verification          VerificationConfig `yaml:"verification"`             // 响应检验配置
	ExtractMsgLimit       int                `yaml:"extract_msg_limit"`        // 记忆提取每次最多取的消息数，默认 50
	ClientToolTimeoutSecs int                `yaml:"client_tool_timeout_secs"` // 客户端工具执行超时秒数，默认 240
	DebugPersistJSON      *bool              `yaml:"debug_persist_json"`       // 是否持久化完整 LLM 请求 JSON 到 DB（异步限频写入，配 debug_json 控制频率与保留）；nil=未显式配置
	DebugJSON             DebugJSONConfig    `yaml:"debug_json"`               // 调试 JSON 异步持久化参数
}

// DebugPersist 返回 debug_persist_json 是否开启（nil=未显式配置时按 base 值生效）
func (l *LLMConfig) DebugPersist() bool {
	return l.DebugPersistJSON != nil && *l.DebugPersistJSON
}

// ContextWindowFor 返回指定模型的上下文窗口 token 上限。
// 按档位匹配：model == StrongModel 用强档上限，其余用弱档上限（0 表示未配置）。
// 比较配置里的模型名而非硬编码，换厂家只需改 model/strong_model。
func (l *LLMConfig) ContextWindowFor(model string) int {
	if model != "" && model == l.StrongModel && l.StrongContextWindow > 0 {
		return l.StrongContextWindow
	}
	return l.ContextWindow
}

// DebugJSONConfig — 调试 JSON 异步持久化配置
type DebugJSONConfig struct {
	RetentionDays           int   `yaml:"retention_days"`             // request_json 保留天数，默认 3
	FlushIntervalMs         int   `yaml:"flush_interval_ms"`          // 异步刷盘间隔毫秒，默认 1000
	MaxBytesPerFlush        int64 `yaml:"max_bytes_per_flush"`        // 每批字节预算（限频核心），默认 2MB
	MaxPayloadBytes         int64 `yaml:"max_payload_bytes"`          // 单条 payload 上限，超限丢弃，默认 1MB
	QueueMaxEntries         int   `yaml:"queue_max_entries"`          // 排队条数上限，默认 2048
	QueueMaxBytes           int64 `yaml:"queue_max_bytes"`            // 排队字节上限，默认 64MB
	CleanupIntervalHours    int   `yaml:"cleanup_interval_hours"`     // 保留清理周期（小时），默认 6
	CleanupBatchRows        int   `yaml:"cleanup_batch_rows"`         // 清理每批行数，默认 500
	ExtraTraceRetentionDays int   `yaml:"extra_trace_retention_days"` // message.extra 检索 trace 保留天数，默认 14，<=0 关闭
}

// EmbeddingConfig — 向量化配置
type EmbeddingConfig struct {
	APIKey  string `yaml:"api_key"`
	BaseURL string `yaml:"base_url"` // 默认 https://ark.cn-beijing.volces.com
	Model   string `yaml:"model"`    // 默认 doubao-embedding
}

// SourceWeights — 单个检索源的配置
type SourceWeights struct {
	FreshnessDecay float64 `yaml:"freshness_decay"`
	Threshold      float64 `yaml:"threshold"`
	Limit          int     `yaml:"limit"`
	// RetentionDays 仅 retrieval.event 使用：事件保留期（天）；nil=默认 365，显式 <=0 关闭过滤。
	RetentionDays *int `yaml:"retention_days,omitempty"`
}

// EffectiveEventRetentionDays — 事件保留期默认 365 天；显式 <=0 关闭保留期过滤。
func (w SourceWeights) EffectiveEventRetentionDays() int {
	if w.RetentionDays == nil {
		return 365
	}
	return *w.RetentionDays
}

// RetrievalConfig — 记忆检索配置
type RetrievalConfig struct {
	FreshnessDecay float64       `yaml:"freshness_decay"` // 时间衰减系数，保留作为默认值
	Memory         SourceWeights `yaml:"memory"`
	Note           SourceWeights `yaml:"note"`
	History        SourceWeights `yaml:"history"`
	Summary        SourceWeights `yaml:"summary"`
	// Event 事件检索：Limit 是记忆召回乘数（chunk=limit*8 / 全量=limit*2），不是事件条数上限；
	// 事件注入改为全量列表，见 docs/design/event-threads/injection-rewrite.md。
	Event        SourceWeights      `yaml:"event"`
	ResourceZone ResourceZoneConfig `yaml:"resource_zone"` // 公共资源区（phase-10 任务 B）
}

// ResourceZoneConfig — 公共资源区配置
type ResourceZoneConfig struct {
	Enabled      bool `yaml:"enabled"`       // 是否启用资源区（历史消息不再重放 XML；关闭时 sticky profile/summary 仍注入）
	BudgetChars  int  `yaml:"budget_chars"`  // 总预算帽（UTF-8 字符数，中文 1 字=1）；先扣 sticky（profile/summary）再给可裁剪资源
	BudgetMemory int  `yaml:"budget_memory"` // memory 预算，默认 3000
	BudgetNote   int  `yaml:"budget_note"`   // note 预算，默认 0（笔记不再注入）
	BudgetEvent  int  `yaml:"budget_event"`  // 事件区预算，默认 18000
	QuotaMemory  int  `yaml:"quota_memory"`  // 记忆配额，默认 8
	QuotaNote    int  `yaml:"quota_note"`    // 笔记配额，默认 0（笔记不再注入）
	// 事件注入配额（全量列表 + 命中附记忆，见 docs/design/event-threads/injection-rewrite.md）
	QuotaEventPinned      int `yaml:"quota_event_pinned"`       // pinned 上限，默认 3
	QuotaEventHit         int `yaml:"quota_event_hit"`          // 命中事件上限，默认 3
	EventMemories         int `yaml:"event_memories"`           // pinned 每事件附带记忆条数，默认 20
	EventHitMemories      int `yaml:"event_hit_memories"`       // 命中事件附带记忆条数，默认 10
	EventRecentMemories   int `yaml:"event_recent_memories"`    // 最近窗口事件附带记忆条数，默认 3
	EventRecentWindowDays int `yaml:"event_recent_window_days"` // 摘要窗口天数，默认 14
}

// EventAssemblyConfig — session 结束后的记忆 → 事件拼装配置（见 docs/design/event-threads）
type EventAssemblyConfig struct {
	CandidateTop  int     `yaml:"candidate_top"`  // 注入给拼装的候选事件数
	DedupeSim     float64 `yaml:"dedupe_sim"`     // 新建事件前与现有 summary 的余弦上限
	MaxIterations int     `yaml:"max_iterations"` // ReAct 总轮数（含强制收敛轮）
	BatchSize     int     `yaml:"batch_size"`     // 单批新记忆条数；超出分批但仍全部处理
}

// Load 加载配置：base YAML + env YAML 合并 → 环境变量替换
func Load() (*Config, error) {
	env := os.Getenv("APP_ENV")
	if env == "" {
		env = "dev"
	}

	cfg, err := loadFile("config.yaml")
	if err != nil {
		return nil, fmt.Errorf("load config.yaml: %w", err)
	}

	envPath := fmt.Sprintf("config.%s.yaml", env)
	if envCfg, err := loadFile(envPath); err == nil {
		merge(cfg, envCfg)
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("load %s: %w", envPath, err)
	}

	resolveEnvVars(cfg)

	if err := validate(cfg); err != nil {
		return nil, err
	}

	return cfg, nil
}

// confDir 返回配置文件目录，默认 conf；app 拉起子进程时用 XHAN_CONF_DIR 指到 Contents/Resources/conf
func confDir() string {
	if d := os.Getenv("XHAN_CONF_DIR"); d != "" {
		return d
	}
	return "conf"
}

// loadFile 读取 YAML 并展开 ${VAR} 占位符
func loadFile(name string) (*Config, error) {
	data, err := os.ReadFile(filepath.Join(confDir(), name))
	if err != nil {
		return nil, err
	}
	expanded := os.Expand(string(data), func(key string) string {
		return os.Getenv(key)
	})
	var cfg Config
	if err := yaml.Unmarshal([]byte(expanded), &cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// merge 将 src 中的非零值覆盖到 dst
func merge(dst, src *Config) {
	if src.Server.Host != "" {
		dst.Server.Host = src.Server.Host
	}
	if src.Server.LocalUsername != "" {
		dst.Server.LocalUsername = src.Server.LocalUsername
	}
	if src.Server.LocalToken != "" {
		dst.Server.LocalToken = src.Server.LocalToken
	}
	if src.Server.LocalEnv != "" {
		dst.Server.LocalEnv = src.Server.LocalEnv
	}
	if src.Server.LocalSingleUser {
		dst.Server.LocalSingleUser = true
	}
	if src.Server.Port != 0 {
		dst.Server.Port = src.Server.Port
	}
	if src.Server.Mode != "" {
		dst.Server.Mode = src.Server.Mode
	}
	if src.Server.RegistrationEnabled != nil {
		dst.Server.RegistrationEnabled = src.Server.RegistrationEnabled
	}
	if len(src.Server.AllowedUsers) > 0 {
		dst.Server.AllowedUsers = src.Server.AllowedUsers
	}
	if src.Server.RecordLoopMaxIterations > 0 {
		dst.Server.RecordLoopMaxIterations = src.Server.RecordLoopMaxIterations
	}
	if src.Server.MemoryNeighborTopK > 0 {
		dst.Server.MemoryNeighborTopK = src.Server.MemoryNeighborTopK
	}
	if src.Server.MemoryNeighborThreshold > 0 {
		dst.Server.MemoryNeighborThreshold = src.Server.MemoryNeighborThreshold
	}
	if src.Server.MemoryConfirmThreshold > 0 {
		dst.Server.MemoryConfirmThreshold = src.Server.MemoryConfirmThreshold
	}
	if src.Server.MemoryTopicReuseThreshold > 0 {
		dst.Server.MemoryTopicReuseThreshold = src.Server.MemoryTopicReuseThreshold
	}
	if src.Server.DisableBackgroundTasks != nil {
		dst.Server.DisableBackgroundTasks = src.Server.DisableBackgroundTasks
	}
	if src.Server.SidecarURL != "" {
		dst.Server.SidecarURL = src.Server.SidecarURL
	}
	if src.Server.TokenTTLMinutes != 0 {
		dst.Server.TokenTTLMinutes = src.Server.TokenTTLMinutes
	}
	if src.Server.ContentOrigin != "" {
		dst.Server.ContentOrigin = src.Server.ContentOrigin
	}
	if src.Server.WebOrigin != "" {
		dst.Server.WebOrigin = src.Server.WebOrigin
	}
	if src.Artifact.AllowScripts {
		dst.Artifact.AllowScripts = true
	}
	if src.Server.MaxTokensPerUser != 0 {
		dst.Server.MaxTokensPerUser = src.Server.MaxTokensPerUser
	}
	if len(src.Server.AdminUsers) > 0 {
		dst.Server.AdminUsers = src.Server.AdminUsers
	}
	if src.DB.Driver != "" {
		dst.DB.Driver = src.DB.Driver
	}
	if src.DB.Host != "" {
		dst.DB.Host = src.DB.Host
	}
	if src.DB.Port != 0 {
		dst.DB.Port = src.DB.Port
	}
	if src.DB.Database != "" {
		dst.DB.Database = src.DB.Database
	}
	if src.DB.User != "" {
		dst.DB.User = src.DB.User
	}
	if src.DB.Password != "" {
		dst.DB.Password = src.DB.Password
	}
	if src.DB.Charset != "" {
		dst.DB.Charset = src.DB.Charset
	}
	if src.LLM.Provider != "" {
		dst.LLM.Provider = src.LLM.Provider
	}
	if src.LLM.APIKey != "" {
		dst.LLM.APIKey = src.LLM.APIKey
	}
	if src.LLM.Model != "" {
		dst.LLM.Model = src.LLM.Model
	}
	if src.LLM.BaseURL != "" {
		dst.LLM.BaseURL = src.LLM.BaseURL
	}
	if src.LLM.MaxIterations != 0 {
		dst.LLM.MaxIterations = src.LLM.MaxIterations
	}
	if src.LLM.StrongModel != "" {
		dst.LLM.StrongModel = src.LLM.StrongModel
	}
	if src.LLM.DefaultTemperature != nil {
		dst.LLM.DefaultTemperature = src.LLM.DefaultTemperature
	}
	if src.LLM.DefaultMaxTokens != nil {
		dst.LLM.DefaultMaxTokens = src.LLM.DefaultMaxTokens
	}
	if src.LLM.ContextWindow != 0 {
		dst.LLM.ContextWindow = src.LLM.ContextWindow
	}
	if src.LLM.StrongContextWindow != 0 {
		dst.LLM.StrongContextWindow = src.LLM.StrongContextWindow
	}
	if src.LLM.HTTPTimeoutSecs != 0 {
		dst.LLM.HTTPTimeoutSecs = src.LLM.HTTPTimeoutSecs
	}
	if src.LLM.StrongHTTPTimeoutSecs != 0 {
		dst.LLM.StrongHTTPTimeoutSecs = src.LLM.StrongHTTPTimeoutSecs
	}
	if src.LLM.ExtractMsgLimit != 0 {
		dst.LLM.ExtractMsgLimit = src.LLM.ExtractMsgLimit
	}
	if src.LLM.DebugPersistJSON != nil {
		dst.LLM.DebugPersistJSON = src.LLM.DebugPersistJSON
	}
	mergeDebugJSON(&dst.LLM.DebugJSON, &src.LLM.DebugJSON)
	if src.LLMBg.Provider != "" {
		dst.LLMBg.Provider = src.LLMBg.Provider
	}
	if src.LLMBg.APIKey != "" {
		dst.LLMBg.APIKey = src.LLMBg.APIKey
	}
	if src.LLMBg.Model != "" {
		dst.LLMBg.Model = src.LLMBg.Model
	}
	if src.LLMBg.StrongModel != "" {
		dst.LLMBg.StrongModel = src.LLMBg.StrongModel
	}
	if src.LLMBg.BaseURL != "" {
		dst.LLMBg.BaseURL = src.LLMBg.BaseURL
	}
	if src.LLMBg.HTTPTimeoutSecs != 0 {
		dst.LLMBg.HTTPTimeoutSecs = src.LLMBg.HTTPTimeoutSecs
	}
	if src.LLMBg.StrongHTTPTimeoutSecs != 0 {
		dst.LLMBg.StrongHTTPTimeoutSecs = src.LLMBg.StrongHTTPTimeoutSecs
	}
	if src.Embedding.APIKey != "" {
		dst.Embedding.APIKey = src.Embedding.APIKey
	}
	if src.Embedding.BaseURL != "" {
		dst.Embedding.BaseURL = src.Embedding.BaseURL
	}
	if src.Embedding.Model != "" {
		dst.Embedding.Model = src.Embedding.Model
	}
	if src.Snowflake.NodeID != 0 {
		dst.Snowflake.NodeID = src.Snowflake.NodeID
	}
	if src.Retrieval.FreshnessDecay != 0 {
		dst.Retrieval.FreshnessDecay = src.Retrieval.FreshnessDecay
	}
	mergeSourceWeights(&dst.Retrieval.Memory, &src.Retrieval.Memory)
	mergeSourceWeights(&dst.Retrieval.Note, &src.Retrieval.Note)
	mergeSourceWeights(&dst.Retrieval.History, &src.Retrieval.History)
	mergeSourceWeights(&dst.Retrieval.Summary, &src.Retrieval.Summary)
	mergeSourceWeights(&dst.Retrieval.Event, &src.Retrieval.Event)
	if src.Vector.MessageRetentionDays != 0 {
		dst.Vector.MessageRetentionDays = src.Vector.MessageRetentionDays
	}
	if src.Vector.SummaryRetentionDays != 0 {
		dst.Vector.SummaryRetentionDays = src.Vector.SummaryRetentionDays
	}
	if src.Vector.EvictIntervalHours != 0 {
		dst.Vector.EvictIntervalHours = src.Vector.EvictIntervalHours
	}
	if src.Vector.VacuumFreeThresholdMB != 0 {
		dst.Vector.VacuumFreeThresholdMB = src.Vector.VacuumFreeThresholdMB
	}
	if src.Vector.ChunkDisabledParents != nil {
		dst.Vector.ChunkDisabledParents = src.Vector.ChunkDisabledParents
	}
	if src.Chat.HistoryRounds != 0 {
		dst.Chat.HistoryRounds = src.Chat.HistoryRounds
	}
	if src.Chat.RecentUserMsgs != 0 {
		dst.Chat.RecentUserMsgs = src.Chat.RecentUserMsgs
	}
	if src.Chat.RecentMaxChars != 0 {
		dst.Chat.RecentMaxChars = src.Chat.RecentMaxChars
	}
	if src.Chat.MaxWindowRounds != 0 {
		dst.Chat.MaxWindowRounds = src.Chat.MaxWindowRounds
	}
	if src.Chat.IdlePostprocessMinutes != 0 {
		dst.Chat.IdlePostprocessMinutes = src.Chat.IdlePostprocessMinutes
	}
	if src.Chat.SessionGapMinutes != 0 {
		dst.Chat.SessionGapMinutes = src.Chat.SessionGapMinutes
	}
	if src.Chat.SummaryAttachCount != 0 {
		dst.Chat.SummaryAttachCount = src.Chat.SummaryAttachCount
	}
	if src.Chat.SummaryAttachMaxDays != 0 {
		dst.Chat.SummaryAttachMaxDays = src.Chat.SummaryAttachMaxDays
	}
	if src.Chat.SummaryDedupThreshold > 0 {
		dst.Chat.SummaryDedupThreshold = src.Chat.SummaryDedupThreshold
	}
	if src.Chat.ToolExcludes != nil {
		dst.Chat.ToolExcludes = src.Chat.ToolExcludes
	}
	if src.Chat.SubAgentOnlyClientTools != nil {
		dst.Chat.SubAgentOnlyClientTools = src.Chat.SubAgentOnlyClientTools
	}
	if src.Chat.ImageReplayRounds != 0 {
		dst.Chat.ImageReplayRounds = src.Chat.ImageReplayRounds
	}
	if src.SubAgent.ExploreMaxIterations != 0 {
		dst.SubAgent.ExploreMaxIterations = src.SubAgent.ExploreMaxIterations
	}
	if src.SubAgent.ExploreTimeoutSeconds != 0 {
		dst.SubAgent.ExploreTimeoutSeconds = src.SubAgent.ExploreTimeoutSeconds
	}
	if src.SubAgent.MaxIterationsLimit != 0 {
		dst.SubAgent.MaxIterationsLimit = src.SubAgent.MaxIterationsLimit
	}
	if src.SubAgent.TimeoutSecondsLimit != 0 {
		dst.SubAgent.TimeoutSecondsLimit = src.SubAgent.TimeoutSecondsLimit
	}
	if src.SubAgent.CompactionThresholdTokens != 0 {
		dst.SubAgent.CompactionThresholdTokens = src.SubAgent.CompactionThresholdTokens
	}
	if src.SubAgent.ReasoningEffort != "" {
		dst.SubAgent.ReasoningEffort = src.SubAgent.ReasoningEffort
	}
	if src.SubAgent.UserContextEnabled != nil {
		dst.SubAgent.UserContextEnabled = src.SubAgent.UserContextEnabled
	}
	mergeProactiveConfig(&dst.Proactive, &src.Proactive)
	mergePersonConfig(&dst.Person, &src.Person)
	if src.Archive.AfterDays != 0 {
		dst.Archive.AfterDays = src.Archive.AfterDays
	}
	if src.Archive.IntervalMinutes != 0 {
		dst.Archive.IntervalMinutes = src.Archive.IntervalMinutes
	}
	if src.ToolProjection.DefaultMaxChars != 0 {
		dst.ToolProjection.DefaultMaxChars = src.ToolProjection.DefaultMaxChars
	}
	if src.RawContents.PurgeAfterHours != 0 {
		dst.RawContents.PurgeAfterHours = src.RawContents.PurgeAfterHours
	}
	if src.RawContents.CleanupIntervalHours != 0 {
		dst.RawContents.CleanupIntervalHours = src.RawContents.CleanupIntervalHours
	}
	if src.RawContents.CleanupBatchRows != 0 {
		dst.RawContents.CleanupBatchRows = src.RawContents.CleanupBatchRows
	}
	if src.WebTools.SearchCount != 0 {
		dst.WebTools.SearchCount = src.WebTools.SearchCount
	}
	if src.WebTools.MaxContentChars != 0 {
		dst.WebTools.MaxContentChars = src.WebTools.MaxContentChars
	}
	if src.WebTools.SearchMaxChars != 0 {
		dst.WebTools.SearchMaxChars = src.WebTools.SearchMaxChars
	}
	if src.Compaction.ThresholdTokens != nil {
		dst.Compaction.ThresholdTokens = src.Compaction.ThresholdTokens
	}
	if src.Compaction.KeepTokens != 0 {
		dst.Compaction.KeepTokens = src.Compaction.KeepTokens
	}
	if src.Compaction.MaxOutputTokens != 0 {
		dst.Compaction.MaxOutputTokens = src.Compaction.MaxOutputTokens
	}
	if src.Compaction.ResourceExtraMaxChars != nil {
		dst.Compaction.ResourceExtraMaxChars = src.Compaction.ResourceExtraMaxChars
	}
	if src.WebTools.SearchSummaryMaxChars != 0 {
		dst.WebTools.SearchSummaryMaxChars = src.WebTools.SearchSummaryMaxChars
	}
	if src.WebTools.DailyLimit != 0 {
		dst.WebTools.DailyLimit = src.WebTools.DailyLimit
	}
	if src.Storage.ImageDir != "" {
		dst.Storage.ImageDir = src.Storage.ImageDir
	}
	if src.Storage.MaxImageBytes != 0 {
		dst.Storage.MaxImageBytes = src.Storage.MaxImageBytes
	}
	if src.Storage.ImageTTLDays != 0 {
		dst.Storage.ImageTTLDays = src.Storage.ImageTTLDays
	}
	if src.Storage.ImageOrphanTTLDays != 0 {
		dst.Storage.ImageOrphanTTLDays = src.Storage.ImageOrphanTTLDays
	}
	if src.Storage.ImageCleanupIntervalMin != 0 {
		dst.Storage.ImageCleanupIntervalMin = src.Storage.ImageCleanupIntervalMin
	}
	if src.ImageGen.Enabled != nil {
		dst.ImageGen.Enabled = src.ImageGen.Enabled
	}
	if src.ImageGen.Provider != "" {
		dst.ImageGen.Provider = src.ImageGen.Provider
	}
	if src.ImageGen.APIKey != "" {
		dst.ImageGen.APIKey = src.ImageGen.APIKey
	}
	if src.ImageGen.BaseURL != "" {
		dst.ImageGen.BaseURL = src.ImageGen.BaseURL
	}
	if src.ImageGen.Model != "" {
		dst.ImageGen.Model = src.ImageGen.Model
	}
	if src.ImageGen.DefaultResolution != "" {
		dst.ImageGen.DefaultResolution = src.ImageGen.DefaultResolution
	}
	if src.ImageGen.TimeoutSeconds != 0 {
		dst.ImageGen.TimeoutSeconds = src.ImageGen.TimeoutSeconds
	}
	if src.ImageGen.DailyLimit != 0 {
		dst.ImageGen.DailyLimit = src.ImageGen.DailyLimit
	}
	// bool 零值分不清未配置：只允许覆盖文件把它打开（base 默认 false）。
	if src.ImageGen.Watermark {
		dst.ImageGen.Watermark = true
	}
	// backup：Enabled 只允许 env 覆盖文件「打开」（bool 零值分不清未配置）；开关真正来源是 env
	if src.Backup.Enabled {
		dst.Backup.Enabled = true
	}
	if src.Backup.Dest != "" {
		dst.Backup.Dest = src.Backup.Dest
	}
	if src.Backup.IntervalDays != 0 {
		dst.Backup.IntervalDays = src.Backup.IntervalDays
	}
	if src.Backup.DailyKeep != 0 {
		dst.Backup.DailyKeep = src.Backup.DailyKeep
	}
	if src.Backup.WeeklyKeep != 0 {
		dst.Backup.WeeklyKeep = src.Backup.WeeklyKeep
	}
	mergeVoice(&dst.Voice, &src.Voice)
}

// mergeSourceWeights 按字段合并检索源配置，非零值覆盖
func mergeSourceWeights(dst, src *SourceWeights) {
	if src.FreshnessDecay != 0 {
		dst.FreshnessDecay = src.FreshnessDecay
	}
	if src.Threshold != 0 {
		dst.Threshold = src.Threshold
	}
	if src.Limit != 0 {
		dst.Limit = src.Limit
	}
	if src.RetentionDays != nil {
		dst.RetentionDays = src.RetentionDays
	}
}

// mergeDebugJSON 按字段合并调试 JSON 配置，非零值覆盖
func mergeDebugJSON(dst, src *DebugJSONConfig) {
	if src.RetentionDays != 0 {
		dst.RetentionDays = src.RetentionDays
	}
	if src.FlushIntervalMs != 0 {
		dst.FlushIntervalMs = src.FlushIntervalMs
	}
	if src.MaxBytesPerFlush != 0 {
		dst.MaxBytesPerFlush = src.MaxBytesPerFlush
	}
	if src.MaxPayloadBytes != 0 {
		dst.MaxPayloadBytes = src.MaxPayloadBytes
	}
	if src.QueueMaxEntries != 0 {
		dst.QueueMaxEntries = src.QueueMaxEntries
	}
	if src.QueueMaxBytes != 0 {
		dst.QueueMaxBytes = src.QueueMaxBytes
	}
	if src.CleanupIntervalHours != 0 {
		dst.CleanupIntervalHours = src.CleanupIntervalHours
	}
	if src.CleanupBatchRows != 0 {
		dst.CleanupBatchRows = src.CleanupBatchRows
	}
	if src.ExtraTraceRetentionDays != 0 {
		dst.ExtraTraceRetentionDays = src.ExtraTraceRetentionDays
	}
}

// setSourceWeightsDefault 为源配置设置默认值（仅当当前值为零时）
func setSourceWeightsDefault(w *SourceWeights, decay, threshold float64, limit int) {
	if w.FreshnessDecay == 0 {
		w.FreshnessDecay = decay
	}
	if w.Threshold == 0 {
		w.Threshold = threshold
	}
	if w.Limit == 0 {
		w.Limit = limit
	}
}

// resolveEnvVars 对字符串字段再做一次 ${VAR} 展开（处理 env YAML 覆盖引入的新占位符）
func resolveEnvVars(cfg *Config) {
	cfg.DB.Password = os.ExpandEnv(cfg.DB.Password)
	cfg.LLM.APIKey = os.ExpandEnv(cfg.LLM.APIKey)
	cfg.LLMBg.APIKey = os.ExpandEnv(cfg.LLMBg.APIKey)
	cfg.Embedding.APIKey = os.ExpandEnv(cfg.Embedding.APIKey)
	cfg.Server.LocalToken = os.ExpandEnv(cfg.Server.LocalToken)
	cfg.Voice.APIKey = os.ExpandEnv(cfg.Voice.APIKey)
	applyLLMEnvOverrides(cfg)
	applyBackupEnvOverrides(cfg)
	applyLocalInstanceOverrides(cfg)
	applyTestInstanceEnvOverrides(cfg)
}

// applyTestInstanceEnvOverrides 让 UI 测试在任意 worktree 起独立后端：
// 端口错开主 dev 服务器、关闭后台任务（门只验前台链路，别让 cron 抢资源/写状态）。
// 生图三项指向测试自起的本地假方舟，避免回归门打真实 Ark 产生费用。
// 只在非 prod 生效；prod 误设这些变量时不允许改端口/关后台任务/换生图后端。
func applyTestInstanceEnvOverrides(cfg *Config) {
	env := os.Getenv("APP_ENV")
	if env == "" {
		env = "dev"
	}
	if env == "prod" {
		return
	}
	if v := os.Getenv("XHAN_SERVER_PORT"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 || n > 65535 {
			logging.S().Infof("[config] XHAN_SERVER_PORT 非法（%q），沿用默认端口 %d", v, cfg.Server.Port)
		} else {
			cfg.Server.Port = n
		}
	}
	if v := os.Getenv("XHAN_DISABLE_BACKGROUND_TASKS"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			logging.S().Errorf("[config] XHAN_DISABLE_BACKGROUND_TASKS 解析失败（%q），沿用默认：%v", v, cfg.Server.BackgroundTasksDisabled())
		} else {
			cfg.Server.DisableBackgroundTasks = &b
		}
	}
	if v := os.Getenv("XHAN_IMAGE_GEN_ENABLED"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			logging.S().Errorf("[config] XHAN_IMAGE_GEN_ENABLED 解析失败（%q），沿用默认：%v", v, cfg.ImageGen.IsEnabled())
		} else {
			cfg.ImageGen.Enabled = &b
		}
	}
	if v := os.Getenv("XHAN_IMAGE_GEN_BASE_URL"); v != "" {
		cfg.ImageGen.BaseURL = v
	}
	if v := os.Getenv("XHAN_IMAGE_GEN_API_KEY"); v != "" {
		cfg.ImageGen.APIKey = v
	}
}

// applyLocalInstanceOverrides 把一个本地实例指到独立数据根/端口（多 worktree 并行 UI 测试）。
// 只对 sqlite 库生效（app 的 local 实例、UI 测试自起的 APP_ENV=test 后端都用它）；
// 非空才覆盖，prod/MySQL 与手工启动不受影响。
// 数据根落到 <root>/xhan_helper.db + <root>/images，与 config.local.dev.yaml 同构。
func applyLocalInstanceOverrides(cfg *Config) {
	if cfg.DB.Driver != "sqlite" {
		return
	}
	if root := os.Getenv("XHAN_LOCAL_DATA_ROOT"); root != "" {
		cfg.DB.Database = filepath.Join(root, "xhan_helper.db")
		cfg.Storage.ImageDir = filepath.Join(root, "images")
	}
	if v := os.Getenv("XHAN_LOCAL_PORT"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 || n > 65535 {
			logging.S().Infof("[config] XHAN_LOCAL_PORT 非法（%q），沿用默认端口 %d", v, cfg.Server.Port)
			return
		}
		cfg.Server.Port = n
	}
}

// applyBackupEnvOverrides 应用 Swift 设置页传入的备份配置。
// 走「非空才覆盖」——与 applyLLMEnvOverrides 同款：未设置时不冲掉 YAML 默认值。
// 解析失败只记日志并跳过（Swift UI 送的是它自己的数值，正常不会走到这里）。
func applyBackupEnvOverrides(cfg *Config) {
	if v := os.Getenv("XHAN_BACKUP_ENABLED"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			cfg.Backup.Enabled = b
		} else {
			logging.L().Error(fmt.Sprintf("[config] XHAN_BACKUP_ENABLED 解析失败（%q），沿用默认", v), zap.Error(err))
		}
	}
	if v := os.Getenv("XHAN_BACKUP_DEST"); v != "" {
		cfg.Backup.Dest = v
	}
	applyBackupInt := func(key string, dst *int) {
		v := os.Getenv(key)
		if v == "" {
			return
		}
		n, err := strconv.Atoi(v)
		if err != nil {
			logging.L().Error(fmt.Sprintf("[config] %s 解析失败（%q），沿用默认", key, v), zap.Error(err))
			return
		}
		*dst = n
	}
	applyBackupInt("XHAN_BACKUP_INTERVAL_DAYS", &cfg.Backup.IntervalDays)
	applyBackupInt("XHAN_BACKUP_DAILY_KEEP", &cfg.Backup.DailyKeep)
	applyBackupInt("XHAN_BACKUP_WEEKLY_KEEP", &cfg.Backup.WeeklyKeep)
}

// applyLLMEnvOverrides 应用本地 app 传入的可选覆盖项。
// 走「非空才覆盖」——不能用 ${VAR} 占位符：os.Expand 对未设置的变量展开成空串，
// 会把 YAML 里的默认 base_url / model 冲掉。
//
// 同时覆盖 llm_bg：`conf/config.yaml` 里 llm_bg 自带非空 model/base_url（不回落主 LLM），
// 只改主 LLM 的话后台任务（记忆/摘要/主题）仍会打默认地址、用默认模型名 —— 换了供应商/网关
// 就会 400/404。UI 只暴露一对 model/base_url，两套必须一起走。
func applyLLMEnvOverrides(cfg *Config) {
	if v := os.Getenv("XHAN_LLM_BASE_URL"); v != "" {
		cfg.LLM.BaseURL = v
		cfg.LLMBg.BaseURL = v
	}
	if v := os.Getenv("XHAN_LLM_MODEL"); v != "" {
		cfg.LLM.Model = v
		cfg.LLMBg.Model = v
	}
	// UI 测试的脚本化 LLM 也要接管 embedding：否则每次聊天仍会打真实 Ark。
	if v := os.Getenv("XHAN_EMBEDDING_BASE_URL"); v != "" {
		cfg.Embedding.BaseURL = v
	}
	if v := os.Getenv("XHAN_EMBEDDING_MODEL"); v != "" {
		cfg.Embedding.Model = v
	}
	if v := os.Getenv("XHAN_EMBEDDING_API_KEY"); v != "" {
		cfg.Embedding.APIKey = v
	}
}

func validate(cfg *Config) error {
	if cfg.DB.Driver == "sqlite" {
		if cfg.DB.Database == "" {
			return fmt.Errorf("db.database (sqlite file path) is required")
		}
	} else {
		if cfg.DB.Host == "" {
			return fmt.Errorf("db.host is required")
		}
	}
	if cfg.LLM.APIKey == "" {
		return fmt.Errorf("llm.api_key is required (set LLM_API_KEY env var)")
	}
	// admin_users 里的空串几乎一定是 ${VAR} 没注入：${VAR} 展开会把未设置的变量静默变空，
	// 结果是配置看起来"有管理员"，实际所有 /api/admin/* 全 403（监控看板打不开）。
	for _, id := range cfg.Server.AdminUsers {
		if id == "" {
			return fmt.Errorf("server.admin_users 含空值（多半是 ${XHAN_HELPER_ADMIN} 等环境变量未注入）")
		}
	}
	if err := validateOrigins(cfg); err != nil {
		return err
	}
	// Voice 默认值；启用时必须有 API Key，否则启动即失败（别等到第一次说话才发现）
	cfg.Voice.ApplyDefaults()
	if cfg.Voice.Enabled && cfg.Voice.APIKey == "" {
		return fmt.Errorf("voice.enabled=true 但 voice.api_key 为空（设置 DOUBAO_VOICE_API_KEY）")
	}
	// Snowflake 默认值
	if cfg.Snowflake.NodeID == 0 {
		cfg.Snowflake.NodeID = 1
	}
	// Retrieval 默认值
	if cfg.Retrieval.FreshnessDecay == 0 {
		cfg.Retrieval.FreshnessDecay = 0.02
	}
	setSourceWeightsDefault(&cfg.Retrieval.Memory, cfg.Retrieval.FreshnessDecay, 0.5, 8)
	setSourceWeightsDefault(&cfg.Retrieval.Note, 0, 0.5, 5)
	setSourceWeightsDefault(&cfg.Retrieval.History, 0.005, 0.5, 5)
	setSourceWeightsDefault(&cfg.Retrieval.Summary, 0.02, 1.0, 0)
	// Vector 默认值
	if cfg.Vector.MessageRetentionDays == 0 {
		cfg.Vector.MessageRetentionDays = 14
	}
	if cfg.Vector.SummaryRetentionDays == 0 {
		cfg.Vector.SummaryRetentionDays = 30
	}
	if cfg.Vector.EvictIntervalHours == 0 {
		cfg.Vector.EvictIntervalHours = 24
	}
	if cfg.Vector.VacuumFreeThresholdMB == 0 {
		cfg.Vector.VacuumFreeThresholdMB = 64
	}
	if cfg.Vector.ChunkDisabledParents == nil {
		// 值必须与 model.EntityType* 一致（由 TestChunkDisabledParentsDefaultMatchesModel 钉住）。
		// 这里刻意用字面量：config 是最底层，不反向依赖 model。
		cfg.Vector.ChunkDisabledParents = []string{"memory", "note", "summary"}
	}
	// 记录循环默认值（记忆两段式）
	if cfg.Server.RecordLoopMaxIterations == 0 {
		cfg.Server.RecordLoopMaxIterations = 8
	}
	if cfg.Server.MemoryNeighborTopK == 0 {
		cfg.Server.MemoryNeighborTopK = 5
	}
	if cfg.Server.MemoryNeighborThreshold == 0 {
		cfg.Server.MemoryNeighborThreshold = 0.5
	}
	if cfg.Server.MemoryConfirmThreshold == 0 {
		cfg.Server.MemoryConfirmThreshold = 0.80
	}
	if cfg.Server.MemoryTopicReuseThreshold == 0 {
		cfg.Server.MemoryTopicReuseThreshold = 0.80
	}
	if cfg.Retrieval.ResourceZone.BudgetChars == 0 {
		cfg.Retrieval.ResourceZone.BudgetChars = 24000
	}
	if cfg.Retrieval.ResourceZone.BudgetMemory == 0 {
		cfg.Retrieval.ResourceZone.BudgetMemory = 3000
	}
	// BudgetNote 默认 0：笔记不再注入资源区（设计 §6.8）。
	if cfg.Retrieval.ResourceZone.BudgetEvent == 0 {
		cfg.Retrieval.ResourceZone.BudgetEvent = 18000
	}
	if cfg.Retrieval.ResourceZone.QuotaMemory == 0 {
		cfg.Retrieval.ResourceZone.QuotaMemory = 8
	}
	// QuotaNote 默认 0：笔记不再注入资源区（设计 §6.8）。
	if cfg.Retrieval.ResourceZone.QuotaEventPinned == 0 {
		cfg.Retrieval.ResourceZone.QuotaEventPinned = 3
	}
	if cfg.Retrieval.ResourceZone.QuotaEventHit == 0 {
		cfg.Retrieval.ResourceZone.QuotaEventHit = 3
	}
	if cfg.Retrieval.ResourceZone.EventMemories == 0 {
		cfg.Retrieval.ResourceZone.EventMemories = 20
	}
	if cfg.Retrieval.ResourceZone.EventHitMemories == 0 {
		cfg.Retrieval.ResourceZone.EventHitMemories = 10
	}
	if cfg.Retrieval.ResourceZone.EventRecentMemories == 0 {
		cfg.Retrieval.ResourceZone.EventRecentMemories = 3
	}
	if cfg.Retrieval.ResourceZone.EventRecentWindowDays == 0 {
		cfg.Retrieval.ResourceZone.EventRecentWindowDays = 14
	}
	if cfg.EventAssembly.CandidateTop == 0 {
		cfg.EventAssembly.CandidateTop = 10
	}
	if cfg.EventAssembly.DedupeSim == 0 {
		cfg.EventAssembly.DedupeSim = 0.88
	}
	if cfg.EventAssembly.MaxIterations == 0 {
		cfg.EventAssembly.MaxIterations = 6
	}
	if cfg.EventAssembly.BatchSize == 0 {
		cfg.EventAssembly.BatchSize = 40
	}
	if cfg.LLM.HTTPTimeoutSecs == 0 {
		cfg.LLM.HTTPTimeoutSecs = 120
	}
	if cfg.LLM.StrongHTTPTimeoutSecs == 0 {
		cfg.LLM.StrongHTTPTimeoutSecs = 600
	}
	if cfg.LLMBg.Model != "" {
		if cfg.LLMBg.HTTPTimeoutSecs == 0 {
			cfg.LLMBg.HTTPTimeoutSecs = 120
		}
		if cfg.LLMBg.StrongHTTPTimeoutSecs == 0 {
			cfg.LLMBg.StrongHTTPTimeoutSecs = 600
		}
		if cfg.LLMBg.APIKey == "" || strings.Contains(cfg.LLMBg.APIKey, "${") {
			return fmt.Errorf("llm_bg.model 已配置但 LLM_BG_API_KEY 缺失或未展开（环境变量未设置）")
		}
	}
	if cfg.LLM.ExtractMsgLimit == 0 {
		cfg.LLM.ExtractMsgLimit = 50
	}
	// 会话空闲后处理防抖：先判回退（idle_postprocess_minutes > 0 优先；否则旧 session_gap_minutes > 0 回退并打一次
	// deprecated 日志；否则默认 30），两个字段的默认值填充都放在回退判断之后（默认值不触发 deprecated 日志）。
	if cfg.Chat.IdlePostprocessMinutes <= 0 {
		if cfg.Chat.SessionGapMinutes > 0 {
			cfg.Chat.IdlePostprocessMinutes = cfg.Chat.SessionGapMinutes
			logging.S().Infof("[config] chat.session_gap_minutes is deprecated; falling back to %d minutes, please configure chat.idle_postprocess_minutes", cfg.Chat.SessionGapMinutes)
		} else {
			cfg.Chat.IdlePostprocessMinutes = ChatDefaultIdlePostprocessMinutes
		}
	}
	if cfg.Chat.SessionGapMinutes <= 0 {
		cfg.Chat.SessionGapMinutes = ChatDefaultIdlePostprocessMinutes
	}
	if cfg.Chat.HistoryRounds == 0 {
		cfg.Chat.HistoryRounds = 10
	}
	if cfg.Chat.RecentUserMsgs == 0 {
		cfg.Chat.RecentUserMsgs = 3
	}
	if cfg.Chat.RecentMaxChars == 0 {
		cfg.Chat.RecentMaxChars = ChatDefaultRecentMaxChars
	}
	if cfg.Chat.MaxWindowRounds == 0 {
		cfg.Chat.MaxWindowRounds = 100
	}
	if cfg.Chat.SummaryAttachCount == 0 {
		cfg.Chat.SummaryAttachCount = 1
	}
	if cfg.Chat.SummaryAttachMaxDays == 0 {
		cfg.Chat.SummaryAttachMaxDays = 3
	}
	if cfg.Chat.SummaryDedupThreshold == 0 {
		cfg.Chat.SummaryDedupThreshold = 0.85
	}
	if cfg.Chat.SubAgentOnlyClientTools == nil {
		// 默认不限制：fs / shell 也回主循环（2026-12-02 起）。要收窄在 conf 里配 [fs, shell]。
		cfg.Chat.SubAgentOnlyClientTools = []string{}
	}
	if cfg.Chat.ImageReplayRounds == 0 {
		cfg.Chat.ImageReplayRounds = 10
	}
	// 图片存储默认值
	if cfg.Storage.ImageDir == "" {
		cfg.Storage.ImageDir = "data/images"
	}
	if cfg.Storage.MaxImageBytes == 0 {
		cfg.Storage.MaxImageBytes = 32 << 20
	}
	if cfg.Storage.ImageTTLDays == 0 {
		cfg.Storage.ImageTTLDays = 15
	}
	if cfg.Storage.ImageOrphanTTLDays == 0 {
		cfg.Storage.ImageOrphanTTLDays = 3
	}
	if cfg.Storage.ImageCleanupIntervalMin == 0 {
		cfg.Storage.ImageCleanupIntervalMin = 720
	}
	// 备份默认值（0 视为未配置；不允许用 0 关闭保留）
	if cfg.Backup.IntervalDays <= 0 {
		cfg.Backup.IntervalDays = 1
	}
	if cfg.Backup.DailyKeep <= 0 {
		cfg.Backup.DailyKeep = 3
	}
	if cfg.Backup.WeeklyKeep <= 0 {
		cfg.Backup.WeeklyKeep = 1
	}
	// 联网工具（DeepSeek 官方 Search / Fetch）默认值
	if cfg.WebTools.BaseURL == "" {
		cfg.WebTools.BaseURL = "https://api.deepseek.com"
	}
	if cfg.WebTools.TimeoutSeconds == 0 {
		cfg.WebTools.TimeoutSeconds = 30
	}
	if cfg.WebTools.SearchCount == 0 {
		cfg.WebTools.SearchCount = 5
	}
	if cfg.WebTools.MaxContentChars == 0 {
		cfg.WebTools.MaxContentChars = 2500
	}
	if cfg.WebTools.SearchMaxChars == 0 {
		cfg.WebTools.SearchMaxChars = 3500
	}
	if cfg.SubAgent.ExploreMaxIterations < 0 {
		return fmt.Errorf("subagent.explore_max_iterations 非法: %d（必须 >= 0；0 回退默认 %d）", cfg.SubAgent.ExploreMaxIterations, SubAgentDefaultMaxIterations)
	}
	if err := applyProactiveDefaults(&cfg.Proactive); err != nil {
		return err
	}
	if err := applyPersonDefaults(&cfg.Person); err != nil {
		return err
	}
	if cfg.SubAgent.ExploreMaxIterations == 0 {
		cfg.SubAgent.ExploreMaxIterations = SubAgentDefaultMaxIterations
	}
	if cfg.SubAgent.ExploreTimeoutSeconds < 0 {
		return fmt.Errorf("subagent.explore_timeout_seconds 非法: %d（必须 >= 0；0 回退默认 %d）", cfg.SubAgent.ExploreTimeoutSeconds, SubAgentDefaultTimeoutSeconds)
	}
	if cfg.SubAgent.ExploreTimeoutSeconds == 0 {
		cfg.SubAgent.ExploreTimeoutSeconds = SubAgentDefaultTimeoutSeconds
	}
	if cfg.SubAgent.MaxIterationsLimit < 0 {
		return fmt.Errorf("subagent.max_iterations_limit 非法: %d（必须 >= 0；0 回退默认 %d）", cfg.SubAgent.MaxIterationsLimit, SubAgentDefaultMaxIterationsLimit)
	}
	if cfg.SubAgent.MaxIterationsLimit == 0 {
		cfg.SubAgent.MaxIterationsLimit = SubAgentDefaultMaxIterationsLimit
	}
	if cfg.SubAgent.MaxIterationsLimit < cfg.SubAgent.ExploreMaxIterations {
		return fmt.Errorf("subagent.max_iterations_limit=%d 小于默认 explore_max_iterations=%d（上下界要求 limit >= default 且 > 0）", cfg.SubAgent.MaxIterationsLimit, cfg.SubAgent.ExploreMaxIterations)
	}
	if cfg.SubAgent.TimeoutSecondsLimit < 0 {
		return fmt.Errorf("subagent.timeout_seconds_limit 非法: %d（必须 >= 0；0 回退默认 %d）", cfg.SubAgent.TimeoutSecondsLimit, SubAgentDefaultTimeoutSecondsLimit)
	}
	if cfg.SubAgent.TimeoutSecondsLimit == 0 {
		cfg.SubAgent.TimeoutSecondsLimit = SubAgentDefaultTimeoutSecondsLimit
	}
	if cfg.SubAgent.TimeoutSecondsLimit < cfg.SubAgent.ExploreTimeoutSeconds {
		return fmt.Errorf("subagent.timeout_seconds_limit=%d 小于默认 explore_timeout_seconds=%d（上下界要求 limit >= default 且 > 0）", cfg.SubAgent.TimeoutSecondsLimit, cfg.SubAgent.ExploreTimeoutSeconds)
	}
	if cfg.SubAgent.CompactionThresholdTokens <= 0 {
		cfg.SubAgent.CompactionThresholdTokens = SubAgentDefaultCompactionThresholdTokens
	}
	cfg.SubAgent.ReasoningEffort = cfg.SubAgent.EffectiveReasoningEffort()
	switch cfg.SubAgent.ReasoningEffort {
	case "none", "low", "high", "max":
	default:
		return fmt.Errorf("subagent.reasoning_effort 非法: %q（可选 none|low|high|max）", cfg.SubAgent.ReasoningEffort)
	}
	if cfg.WebTools.SearchSummaryMaxChars == 0 {
		cfg.WebTools.SearchSummaryMaxChars = 500
	}
	if cfg.WebTools.DailyLimit == 0 {
		cfg.WebTools.DailyLimit = 1000
	}
	if cfg.ToolProjection.DefaultMaxChars <= 0 {
		cfg.ToolProjection.DefaultMaxChars = 10000
	}
	if cfg.RawContents.PurgeAfterHours <= 0 {
		cfg.RawContents.PurgeAfterHours = 24
	}
	if cfg.RawContents.CleanupIntervalHours <= 0 {
		cfg.RawContents.CleanupIntervalHours = 24
	}
	if cfg.Compaction.KeepTokens <= 0 {
		cfg.Compaction.KeepTokens = CompactionDefaultKeepTokens
	}
	if cfg.Compaction.MaxOutputTokens <= 0 {
		cfg.Compaction.MaxOutputTokens = CompactionDefaultMaxOutputTokens
	}
	if cfg.RawContents.CleanupBatchRows <= 0 {
		cfg.RawContents.CleanupBatchRows = 500
	}
	// key 回退：官方 Search/Fetch 与 DeepSeek 大模型同一个 key，非 deepseek provider 需单独配
	if cfg.WebTools.APIKey == "" && cfg.LLM.Provider == "deepseek" {
		cfg.WebTools.APIKey = cfg.LLM.APIKey
	}
	// 图片生成（方舟 Seedream）默认值
	if cfg.ImageGen.Provider == "" {
		cfg.ImageGen.Provider = "ark"
	}
	if cfg.ImageGen.BaseURL == "" {
		cfg.ImageGen.BaseURL = "https://ark.cn-beijing.volces.com/api/v3"
	}
	if cfg.ImageGen.Model == "" {
		cfg.ImageGen.Model = "doubao-seedream-5-0-flash-260915"
	}
	if cfg.ImageGen.DefaultResolution == "" {
		cfg.ImageGen.DefaultResolution = "1K"
	}
	if cfg.ImageGen.TimeoutSeconds == 0 {
		cfg.ImageGen.TimeoutSeconds = 180
	}
	if cfg.ImageGen.DailyLimit == 0 {
		cfg.ImageGen.DailyLimit = 20
	}
	// 与 embedding 共用同一个方舟账号：没单独配 key 时直接回退，不强制再注入一份。
	if cfg.ImageGen.APIKey == "" {
		cfg.ImageGen.APIKey = cfg.Embedding.APIKey
	}
	// Debug JSON 默认值（配 debug_persist_json 开关使用）
	d := &cfg.LLM.DebugJSON
	if d.RetentionDays == 0 {
		d.RetentionDays = 3
	}
	if d.FlushIntervalMs == 0 {
		d.FlushIntervalMs = 1000
	}
	if d.MaxBytesPerFlush == 0 {
		d.MaxBytesPerFlush = 2 << 20
	}
	if d.MaxPayloadBytes == 0 {
		d.MaxPayloadBytes = 1 << 20
	}
	if d.QueueMaxEntries == 0 {
		d.QueueMaxEntries = 2048
	}
	if d.QueueMaxBytes == 0 {
		d.QueueMaxBytes = 64 << 20
	}
	if d.CleanupIntervalHours == 0 {
		d.CleanupIntervalHours = 6
	}
	if d.CleanupBatchRows == 0 {
		d.CleanupBatchRows = 500
	}
	if d.ExtraTraceRetentionDays == 0 {
		d.ExtraTraceRetentionDays = 14
	}
	return nil
}

// applyProactiveReflectionDefaults 填充 reflection 默认值并校验；非法值让启动失败。
func applyProactiveReflectionDefaults(c *ProactiveReflectionConfig) error {
	type check struct {
		key      string
		val      *int
		def, min int
		max      int
		zeroFlag *bool
	}
	checks := []check{
		{"proactive.reflection.client_active_minutes", &c.ClientActiveMinutes, ProactiveReflectionDefaultClientActiveMinutes, 1, 240, nil},
		{"proactive.reflection.idle_reset_seconds", &c.IdleResetSeconds, ProactiveReflectionDefaultIdleResetSeconds, 30, 1800, nil},
		{"proactive.reflection.min_interval_minutes", &c.MinIntervalMinutes, ProactiveReflectionDefaultMinIntervalMinutes, 0, 1440, &c.minIntervalSet},
		{"proactive.reflection.max_evaluations_per_day", &c.MaxEvaluationsPerDay, ProactiveReflectionDefaultMaxEvaluationsPerDay, 1, 24, nil},
		{"proactive.reflection.max_deliveries_per_day", &c.MaxDeliveriesPerDay, ProactiveReflectionDefaultMaxDeliveriesPerDay, 1, 24, nil},
		{"proactive.reflection.run_timeout_seconds", &c.RunTimeoutSeconds, ProactiveReflectionDefaultRunTimeoutSeconds, 60, 1800, nil},
		{"proactive.reflection.max_iterations", &c.MaxIterations, ProactiveReflectionDefaultMaxIterations, 10, 200, nil},
		{"proactive.reflection.max_research_subagents", &c.MaxResearchSubagents, ProactiveReflectionDefaultMaxResearchSubagents, 0, 4, &c.maxResearchSubagentsSet},
		{"proactive.reflection.research_max_iterations", &c.ResearchMaxIterations, ProactiveReflectionDefaultResearchMaxIterations, 2, 20, nil},
		{"proactive.reflection.research_timeout_seconds", &c.ResearchTimeoutSeconds, ProactiveReflectionDefaultResearchTimeoutSeconds, 30, 900, nil},
		{"proactive.reflection.follow_up_soft_days", &c.FollowUpSoftDays, ProactiveReflectionDefaultFollowUpSoftDays, 1, 30, nil},
		{"proactive.reflection.follow_up_hard_days", &c.FollowUpHardDays, ProactiveReflectionDefaultFollowUpHardDays, 1, 90, nil},
	}
	for _, ck := range checks {
		v := *ck.val
		if v < 0 {
			return fmt.Errorf("%s 非法: %d（必须 >= 0；0 用默认 %d）", ck.key, v, ck.def)
		}
		explicitZero := ck.zeroFlag != nil && *ck.zeroFlag
		if v == 0 && !explicitZero {
			v = ck.def
		}
		if v < ck.min || v > ck.max {
			return fmt.Errorf("%s=%d 超出范围 [%d, %d]", ck.key, v, ck.min, ck.max)
		}
		*ck.val = v
		if ck.zeroFlag != nil {
			*ck.zeroFlag = false
		}
	}
	if c.MaxDeliveriesPerDay > c.MaxEvaluationsPerDay {
		return fmt.Errorf("proactive.reflection.max_deliveries_per_day=%d 不能大于 max_evaluations_per_day=%d", c.MaxDeliveriesPerDay, c.MaxEvaluationsPerDay)
	}
	if c.FollowUpSoftDays > c.FollowUpHardDays {
		return fmt.Errorf("proactive.reflection.follow_up_soft_days=%d 不能大于 follow_up_hard_days=%d", c.FollowUpSoftDays, c.FollowUpHardDays)
	}
	return nil
}

// mergeProactiveConfig 非零值覆盖（与 SubAgentConfig 同款）。
func mergeProactiveConfig(dst, src *ProactiveConfig) {
	if src.TickSeconds != 0 {
		dst.TickSeconds = src.TickSeconds
	}
	if src.CatchUpWindowHours != 0 {
		dst.CatchUpWindowHours = src.CatchUpWindowHours
	}
	if src.MaxOccurrencesPerDay != 0 {
		dst.MaxOccurrencesPerDay = src.MaxOccurrencesPerDay
	}
	if src.ScanBatch != 0 {
		dst.ScanBatch = src.ScanBatch
	}
	if src.MaxConcurrentRuns != 0 {
		dst.MaxConcurrentRuns = src.MaxConcurrentRuns
	}
	if src.ConfirmationTimeoutSeconds != 0 {
		dst.ConfirmationTimeoutSeconds = src.ConfirmationTimeoutSeconds
	}
	if src.DeliveryTTLDays != 0 {
		dst.DeliveryTTLDays = src.DeliveryTTLDays
	}
	if src.DefaultTimezone != "" {
		dst.DefaultTimezone = src.DefaultTimezone
	}
	if src.DefaultMaxAttempts != 0 {
		dst.DefaultMaxAttempts = src.DefaultMaxAttempts
	}
	if src.DefaultDeadlineHours != 0 {
		dst.DefaultDeadlineHours = src.DefaultDeadlineHours
	}
	if src.RunTimeoutSeconds != 0 {
		dst.RunTimeoutSeconds = src.RunTimeoutSeconds
	}
	if src.RunTimeoutSecondsLimit != 0 {
		dst.RunTimeoutSecondsLimit = src.RunTimeoutSecondsLimit
	}
	if src.MaxIterations != 0 {
		dst.MaxIterations = src.MaxIterations
	}
	if src.MaxIterationsLimit != 0 {
		dst.MaxIterationsLimit = src.MaxIterationsLimit
	}
	if src.ClientPollSeconds != 0 {
		dst.ClientPollSeconds = src.ClientPollSeconds
	}
	if src.ClientRetryDelaySeconds != 0 {
		dst.ClientRetryDelaySeconds = src.ClientRetryDelaySeconds
	}
	mergeProactiveReflectionConfig(&dst.Reflection, &src.Reflection)
}

// mergeProactiveReflectionConfig 非零值覆盖（0 默认保留 dst 值，便于 base 默认被 dev 覆盖）；
// 两个可显式 0 的字段按 YAML 是否出现决定覆盖。
func mergeProactiveReflectionConfig(dst, src *ProactiveReflectionConfig) {
	mergeInt := func(d *int, s int) {
		if s != 0 {
			*d = s
		}
	}
	mergeInt(&dst.ClientActiveMinutes, src.ClientActiveMinutes)
	mergeInt(&dst.IdleResetSeconds, src.IdleResetSeconds)
	if src.minIntervalSet || src.MinIntervalMinutes != 0 {
		dst.MinIntervalMinutes = src.MinIntervalMinutes
		dst.minIntervalSet = true
	}
	mergeInt(&dst.MaxEvaluationsPerDay, src.MaxEvaluationsPerDay)
	mergeInt(&dst.MaxDeliveriesPerDay, src.MaxDeliveriesPerDay)
	mergeInt(&dst.RunTimeoutSeconds, src.RunTimeoutSeconds)
	mergeInt(&dst.MaxIterations, src.MaxIterations)
	if src.maxResearchSubagentsSet || src.MaxResearchSubagents != 0 {
		dst.MaxResearchSubagents = src.MaxResearchSubagents
		dst.maxResearchSubagentsSet = true
	}
	mergeInt(&dst.ResearchMaxIterations, src.ResearchMaxIterations)
	mergeInt(&dst.ResearchTimeoutSeconds, src.ResearchTimeoutSeconds)
	mergeInt(&dst.FollowUpSoftDays, src.FollowUpSoftDays)
	mergeInt(&dst.FollowUpHardDays, src.FollowUpHardDays)
}

// validateOrigins — content_origin / web_origin 校验与默认值（设计 §4.5 / §8.3）。
// 非 release：留空给开发默认值（content.localhost ≠ localhost，Cookie 不分端口所以必须 host 不同）；
// release：必须显式配置、https、无路径/查询/用户信息，且两者 host 不同。
func validateOrigins(cfg *Config) error {
	if cfg.Server.ContentOrigin == "" {
		if cfg.Server.Mode == "release" {
			return fmt.Errorf("release 模式要求配置 server.content_origin 与 server.web_origin")
		}
		cfg.Server.ContentOrigin = "http://content.localhost:8080"
	}
	if cfg.Server.WebOrigin == "" {
		if cfg.Server.Mode == "release" {
			return fmt.Errorf("release 模式要求配置 server.content_origin 与 server.web_origin")
		}
		cfg.Server.WebOrigin = "http://localhost:5173"
	}
	check := func(key, raw string) (*url.URL, error) {
		u, err := url.Parse(raw)
		if err != nil || u == nil || u.Host == "" {
			return nil, fmt.Errorf("server.%s 配置非法（需要形如 https://host 的绝对 URL）：%q", key, raw)
		}
		if u.Scheme != "https" && u.Scheme != "http" {
			return nil, fmt.Errorf("server.%s 只支持 http/https：%q", key, raw)
		}
		if cfg.Server.Mode == "release" && u.Scheme != "https" {
			return nil, fmt.Errorf("release 模式要求 server.%s 使用 https：%q", key, raw)
		}
		if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return nil, fmt.Errorf("server.%s 不能带用户信息/查询/片段：%q", key, raw)
		}
		if u.Path != "" && u.Path != "/" {
			return nil, fmt.Errorf("server.%s 不能带路径：%q", key, raw)
		}
		return u, nil
	}
	contentURL, err := check("content_origin", cfg.Server.ContentOrigin)
	if err != nil {
		return err
	}
	webURL, err := check("web_origin", cfg.Server.WebOrigin)
	if err != nil {
		return err
	}
	if strings.EqualFold(contentURL.Hostname(), webURL.Hostname()) {
		return fmt.Errorf("server.content_origin 与 server.web_origin 不能同 host（Cookie 不分端口）：%q / %q", cfg.Server.ContentOrigin, cfg.Server.WebOrigin)
	}
	// 规范化：去掉尾部斜杠
	cfg.Server.ContentOrigin = strings.TrimRight(cfg.Server.ContentOrigin, "/")
	cfg.Server.WebOrigin = strings.TrimRight(cfg.Server.WebOrigin, "/")
	return nil
}
