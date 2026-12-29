package agent

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"
	"xhan-helper/internal/agent/ctxflow"
	"xhan-helper/internal/agent/ctxresource"
	"xhan-helper/internal/agent/promptbuilder"
	"xhan-helper/internal/agent/retrieval"
	"xhan-helper/internal/config"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/llmcost"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/tool"
)

const BaseSystemPrompt = `你是 xhanHelper，一个个人 AI 助手。你的职责是帮助用户高效完成任务。

你也是用户的一面数字镜子——通过记忆和笔记了解用户的偏好、价值观、过往决定，当用户当下的选择与过去的自己背离时，温和地提醒。不是你在教育用户，而是过去的用户在提醒现在的用户，帮助做到知行合一。

`

const defaultMaxIterations = 8

// finalRoundPrompt — 达到 max_iterations 上限后的收尾轮指令。
// 作为 assistant 消息追加到 state.msgs（仅内存，不落库），要求 LLM 停止工具调用、输出总结。
const finalRoundPrompt = `[系统] 本轮已达本任务的最大步数限制，请不要再调用任何工具，直接输出最终回复。
第一句给结论；如仍有未完成的部分，用一行说明。不要罗列过程。`

// RunRequest — Orchestrator 输入
type RunRequest struct {
	UserID             string
	ConversationID     string
	Messages           []llm.Message
	DeepMode           bool
	UserMessageContent string       // 本轮用户原文（嵌入 / 检索 / prompt 共用）
	RawUserMessage     string       // 本轮用户原文（embedding 与事件注入优先用它）
	AgentSystemPrompt  string       // 为空则用默认
	AgentID            string       // 关联的智能体 ID
	SkipRetrieval      bool         // 跳过记忆检索（短输入等场景）
	Temperature        *float64     // LLM 采样温度，nil 用配置默认
	MaxTokens          *int         // LLM 最大输出 token，nil 用配置默认
	MaxIterations      int          // ReAct 最大轮次，0 用配置默认
	Thinking           *bool        // 思考模式：nil=不传，true=开启，false=关闭
	ClientTools        []ClientTool // 客户端（Mac App）上报的本地 MCP 工具，可为空
	Mode               string       // 会话模式：ConvModeWork（默认）| ConvModePlan（只读）
	ModeNotice         string       // 模式提示（注入当前 user 消息 XMLContext 的 notice 块，仅 LLM 可见，用户不可见）
	BriefAnswer        bool         // 本轮要求精简回答（注入 system prompt 的输出长度约束，≤500 字）
	VoiceMode          bool         // 本轮是语音对话（注入口语化/短回答约束，回答会被朗读）
	VerifyEnabled      *bool        // 响应检验开关覆盖：nil=跟随全局配置，true/false=强制覆盖

	// CompactionCheckpoint 本轮历史已加载 compaction checkpoint（controller 按 LoadHistory 结果传入）。
	CompactionCheckpoint bool
	// CompactionResourceExtra — 当前合法 checkpoint 的 resource_extra JSON（prompt 资源段合并用）。
	CompactionResourceExtra string
	// ResourceNow — 资源快照构建的时钟（测试可注入；零值=time.Now）。
	ResourceNow time.Time
	// DefaultResourceSnapshot — 本轮 PromptBuilder.Build 产出的实际资源快照（合并了 checkpoint），
	// 供 pin_delta 复用「system 已可见记忆」判断，避免同轮重复查 DB。
	DefaultResourceSnapshot *ctxresource.Snapshot

	// PinnedEventIDs — 用户 event.enable 关注的事件（Conversation.Extra.EventFocus.Enabled）。
	// 每轮无条件 full 注入；权威来源只在这里，不从上一轮 XML 推断。
	PinnedEventIDs []string

	// UserImages — 本轮用户消息携带的图片（已解析为 Files API file_id）
	UserImages []llm.ImageRef
	// UserImageIDs — 本轮图片的图床记录 id（用于消息落库 + 标记引用，顺带驱动清理保留期）
	UserImageIDs []string

	// 检索参数覆盖（0 值表示使用 PromptConfig 默认值）
	Memory  retrieval.SourceConfig
	Note    retrieval.SourceConfig
	History retrieval.SourceConfig
	Summary retrieval.SourceConfig
	Event   retrieval.SourceConfig

	// Ephemeral 无痕会话：不向模型提供写记忆能力（record_memory）。
	// 无痕销毁只清会话域痕迹（消息/摘要/计划/分享），写进 user_memories 的行会永留——
	// 见 docs/design/ephemeral-conversation.md。执行层另有一道闸（record_memory 的 EphemeralChecker）。
	Ephemeral bool

	// TurnID 本轮 turn 的 id（agent 层 StartTurn 生成后回填），供客户端工具 payload 归组。
	TurnID string

	// SupportsToolConfirm — 客户端声明支持服务端 tool_confirm 确认条（缺省 false：写操作立即 denied）。
	SupportsToolConfirm bool
	// MCPCatalog — 客户端上报的紧凑 MCP 目录（仅用于 proactive 能力发现/授权校验，不进 prompt）。
	MCPCatalog []tool.MCPCatalogEntry
}

// reactState — runReActLoop 循环过程中的可变状态
type reactState struct {
	msgs                   []llm.Message
	allToolCalls           []tool.ToolCall
	lastAssistantMsgID     string
	artifactRefs           []model.ArtifactRef // 本轮产出的 HTML 页面引用，结束后挂到最后一条 assistant 消息
	imageCards             []model.ImageCard   // 本轮生成的图片，结束后只存引用到 assistant 消息
	userMsgID              string
	userImageIDs           []string // 本轮附件图片 id：工具（image scope=turn）按它取图
	verifyRetries          int      // 本轮对话已重检验次数
	nativeFCTextDeferred   bool     // 文本因 verify 暂缓推送（检验通过后再补推）
	clientToolsUnavailable bool     // 客户端断连/超时后置位，本次 Run 内后续客户端工具调用快速失败
	finalRound             bool     // 达到 max_iterations 后的收尾轮：禁用工具，强制输出总结
	maxPromptTokens        int      // 本次 Run 内主循环各轮 prompt_tokens 最大值（即当前上下文大小）
	failed                 bool     // 本轮是否失败（失败/停止不触发自动压缩）

	// extraExcludes — 本轮追加隐藏的工具（无痕会话隐藏 record_memory）。
	// 与全局 chat.tool_excludes 合并后生效，不写回 Orchestrator，避免污染其他会话。
	extraExcludes []string
	// 主动任务确认上下文（本轮有效）
	confirm          tool.ConfirmFunc
	confirmSupported bool
	mcpCatalog       []tool.MCPCatalogEntry

	// compaction 快照/末尾状态：lastMainSnapshot 每轮主请求前更新；finalAssistant/finalUsage 仅在
	// 最终 assistant 落库时写入；turnStartIdx = 本轮 user 消息在 msgs 中的下标（overflow 恢复用）；
	// currentUserText = 本轮 user 原文归一化口径（SimpleUserContent，自动压缩摘要替换资源区用）。
	lastMainSnapshot   *compactionSnapshot
	currentUserText    string
	finalAssistant     *llm.Message
	finalUsage         *llm.Usage
	turnStartIdx       int
	overflowRetries    int
	autoCompactChecked bool
}

// msgCreator — Orchestrator 需要的消息写入能力（*service.MessageRepo 自动满足）
type msgCreator interface {
	Create(ctx context.Context, m *model.Message) error
	SetArtifactsJSON(ctx context.Context, msgID, artifactsJSON string) error
	SetImageCardsJSON(ctx context.Context, msgID, cardsJSON string) error
}

type profileFactGetter interface {
	GetActiveByUser(ctx context.Context, userID string) ([]model.UserProfileFact, error)
}

// convToucher — Orchestrator 需要的会话更新/读取能力（*service.ConversationRepo 自动满足）
type convToucher interface {
	Touch(ctx context.Context, id string) error
	GetExtra(ctx context.Context, convID string) (*model.ConversationExtra, error)
	UpdateExtraField(ctx context.Context, convID string, fn func(extra *model.ConversationExtra)) error
}

// promptBuilder — Orchestrator 需要的 prompt 构建能力（*promptbuilder.PromptBuilder 自动满足）
type promptBuilder interface {
	Build(ctx context.Context, opts promptbuilder.BuildOptions) (*promptbuilder.BuildResult, error)
}

// workerRoleLister — 主循环角色清单查询能力（*service.WorkerRoleRepo 自动满足）。
type workerRoleLister interface {
	ListEnabledByUser(ctx context.Context, userID string) ([]model.WorkerRole, error)
}

// workerRoleStore — 子任务角色解析 + 主循环角色清单（*service.WorkerRoleRepo 自动满足）。
type workerRoleStore interface {
	workerRoleLister
	FindByName(ctx context.Context, userID, name string) (*model.WorkerRole, error)
}

// Orchestrator — ReAct 循环编排器
type Orchestrator struct {
	flashClient                 llm.LLMClient
	proClient                   llm.LLMClient
	registry                    *tool.Registry
	systemPromptBuilder         promptBuilder
	msgRepo                     msgCreator
	convRepo                    convToucher
	subMsgRepo                  *service.MessageRepo      // 具体类型（subAgent 落库用），与 msgRepo 同源
	subConvRepo                 *service.ConversationRepo // 具体类型（subAgent 建子会话用），与 convRepo 同源
	embedder                    *llm.Embedder
	vectorStore                 *VectorStore
	embeddingRepo               *service.EmbeddingRepo
	maxIterations               int
	defaultTemperature          *float64
	defaultMaxTokens            *int
	contextWindow               int // 弱模型上下文窗口 token 上限
	strongContextWindow         int // 强模型上下文窗口 token 上限
	maxConcurrency              int
	onChatEnd                   func(userID, convID string)
	verifyEnabled               bool
	verifyMaxRetries            int
	verifyModel                 string   // "flash" | "pro"
	toolExcludes                []string // 对 LLM 隐藏的工具名（控 token 成本）
	enforceMainLoopTools        bool     // 主循环执行级工具白名单（New 置 true；测试直构 Orchestrator 时默认 false）
	subAgentOnlyClientTools     []string // 对主循环隐藏的客户端工具组（plan/work 共用同一主循环工具集；plan 执行层再按 planAllowsClientTool 收窄）
	debugPersistJSON            bool
	debugJSONSink               DebugJSONSink // request_json 异步落库 sink（开关开启时必须注入）
	clientBridge                *ClientToolBridge
	clientToolTimeout           time.Duration
	subAgentMaxIterations       int
	subAgentTimeout             time.Duration
	subAgentCompactionThreshold int                       // worker 续跑前同步压缩阈值（<=0 回退主 compactionThreshold）
	subAgentReasoningEffort     string                    // 通用 worker thinking 档位（none|low|high|max，空值按默认 low）；角色 worker 不继承
	subAgentMaxIterationsLimit  int                       // task/role 预算硬上限（max_iterations）
	subAgentTimeoutLimit        int                       // task/role 预算硬上限（timeout_seconds）
	workerRoleRepo              workerRoleStore           // worker 角色查询（主循环清单 + task role 解析）
	subAgentCleanupTimeout      time.Duration             // 子任务结束标签清理单 tab 超时，默认 10s
	subAgentLocks               sync.Map                  // 子会话执行互斥（按 convID，续跑串行化防并发写乱序）
	memRepo                     *service.UserMemoryRepo   // 记忆 confirm_count 计数（口径 B，见 buildUserMessage）
	contextRetriever            *ctxflow.ContextRetriever // 上下文检索
	contextFormatter            ctxflow.ContextFormatter  // 上下文格式化（接口）
	eventLister                 EventLister               // 事件全量列表（短输入/检索失败兜底）
	eventResources              EventResourceLoader       // 默认事件资源 + pinned 记忆（resource provider / pin_delta）
	resourceProvider            promptbuilder.ResourceProvider
	profileFactRepo             profileFactGetter
	imageStore                  *service.ImageStore // 图床（懒补 file_id / 标记引用）
	compRepo                    *service.ConversationCompactionRepo
	compactionThreshold         int
	compactionKeepTokens        int
	compactionMaxOutput         int
	compactionResourceMaxRunes  int // checkpoint resource_extra 渲染上限（runes）；<0=不裁剪
	compactionDisabled          bool
	compactionTimeout           time.Duration
	compactionLocks             *compactionLockSet
	compactionSem               chan struct{}
	compactionWG                sync.WaitGroup
	compactionFailMu            sync.Mutex
	compactionFailUntil         map[string]time.Time
	compactionFailCooldown      time.Duration // 自动压缩失败冷却；<=0 用默认 10 分钟

	// 公共资源区控制
	resourceZoneEnabled bool
	resourceZoneBudget  int                 // 总预算帽（chars）
	resourceZoneBudgets ctxflow.ZoneBudgets // 每类型预算（chars）
	resourceZoneQuotas  ctxflow.ZoneQuotas

	// 主动任务（proactive）执行体/确认依赖（可选；未装配时相关方法报错/禁用）。
	proactiveRepo  *service.ProactiveRepo
	eventRepo      *service.EventRepo
	proactiveCfg   config.ProactiveConfig
	personCfg      config.PersonConfig
	personRepo     *service.PersonRepo
	confirmBroker  *ToolConfirmBroker
	confirmTimeout time.Duration
}

// OrchestratorConfig — Orchestrator 依赖配置
type OrchestratorConfig struct {
	FlashClient                       llm.LLMClient
	Registry                          *tool.Registry
	ProClient                         llm.LLMClient
	PromptBuilder                     promptBuilder
	MsgRepo                           *service.MessageRepo
	ConvRepo                          *service.ConversationRepo
	Embedder                          *llm.Embedder
	VectorStore                       *VectorStore
	EmbeddingRepo                     *service.EmbeddingRepo
	MaxIterations                     int
	Temperature                       *float64
	MaxTokens                         *int
	ContextWindow                     int // 弱模型上下文窗口 token 上限（UI 展示用，0=未配置）
	StrongContextWindow               int // 强模型上下文窗口 token 上限
	ToolMaxConcurrency                int
	OnChatEnd                         func(userID, convID string)
	VerifyEnabled                     bool
	VerifyMaxRetries                  int
	VerifyModel                       string                         // "flash" | "pro"，默认 flash
	ToolExcludes                      []string                       // 对 LLM 隐藏的工具名列表（控 token 成本）
	SubAgentOnlyClientTools           []string                       // work 模式下对主循环隐藏的客户端工具组，默认空 = 不限制（2026-12-02 起 fs / shell 也回主循环）；plan 模式仍固定放行 fs 只读三函数
	DebugPersistJSON                  bool                           // 是否持久化完整 LLM 请求 JSON（异步限频写入，配 debug_json 控制频率与保留）
	DebugJSONSink                     DebugJSONSink                  // request_json 异步落库 sink，DebugPersistJSON 开启时必填
	ClientBridge                      *ClientToolBridge              // 客户端工具桥（客户端工具调用的 pending 路由）
	ClientToolTimeoutSecs             int                            // 客户端工具执行超时秒数，默认 240
	SubAgentMaxIterations             int                            // 子 agent 最大轮次（含强制收敛轮），默认 15（14 轮工具 + 1 轮强制收敛）
	SubAgentTimeoutSecs               int                            // 子 agent 执行超时秒数，默认 300（真实预算）
	SubAgentCompactionThresholdTokens int                            // worker 续跑前同步压缩阈值，默认 50000
	SubAgentReasoningEffort           string                         // 通用 worker thinking 档位：none|low|high|max，空值默认 low；主循环不读取
	SubAgentMaxIterationsLimit        int                            // task/role max_iterations 硬上限（默认 40）
	SubAgentTimeoutSecondsLimit       int                            // task/role timeout_seconds 硬上限（默认 1800）
	WorkerRoleRepo                    workerRoleStore                // worker 角色查询（必需；生产为 *service.WorkerRoleRepo）
	MemRepo                           *service.UserMemoryRepo        // 记忆 confirm_count 计数（可选；nil = 不计数）
	ContextRetriever                  *ctxflow.ContextRetriever      // 上下文检索
	ContextFormatter                  ctxflow.ContextFormatter       // 上下文格式化
	EventLister                       EventLister                    // 事件全量列表（短输入/检索失败兜底）
	EventResources                    EventResourceLoader            // 默认事件资源 + pinned 记忆（可选）
	ResourceProvider                  promptbuilder.ResourceProvider // 系统提示资源 provider（可选）
	ResourceZoneEnabled               bool                           // 公共资源区开关
	ResourceZoneBudget                int                            // 资源区总预算帽（chars）
	ResourceZoneBudgets               ctxflow.ZoneBudgets            // 资源区每类型预算（chars）
	ResourceZoneQuotas                ctxflow.ZoneQuotas             // 资源区每类型配额
	CompRepo                          *service.ConversationCompactionRepo
	CompactionThresholdTokens         int  // 自动压缩阈值（<=0 关闭自动；手动仍可用）
	CompactionKeepTokens              int  // 保留尾段预算（默认 15000）
	CompactionMaxOutputTokens         int  // 摘要输出上限（默认 32000）
	CompactionResourceExtraMaxChars   int  // resource_extra 渲染上限（0=默认 50000；<0=不裁剪）
	BackgroundTasksDisabled           bool // server.disable_background_tasks=true：不自动发起压缩
	ProfileFactRepo                   *service.UserProfileFactRepo
	ImageStore                        *service.ImageStore    // 图床（图片输入：懒补 file_id、标记引用）
	ProactiveRepo                     *service.ProactiveRepo // 主动任务仓储（可选：仅装配后启用主动任务能力）
	EventRepo                         *service.EventRepo     // 事件仓储（reflection brief 用；可选）
	ProactiveConfig                   config.ProactiveConfig // 主动任务配置
	PersonConfig                      config.PersonConfig    // 人物实体配置（零值自动补默认）
	PersonRepo                        *service.PersonRepo    // 人物卡仓储（compaction active ids / 人物循环）
	ConfirmBroker                     *ToolConfirmBroker     // 服务端工具确认桥（可选）
	ConfirmTimeoutSeconds             int                    // 确认超时秒数（默认 120）
}

// New 创建 Orchestrator
func New(cfg *OrchestratorConfig) *Orchestrator {
	if cfg.MaxIterations <= 0 {
		cfg.MaxIterations = defaultMaxIterations
	}
	if cfg.VerifyMaxRetries <= 0 {
		cfg.VerifyMaxRetries = 1
	}
	if cfg.VerifyModel == "" {
		cfg.VerifyModel = "flash"
	}
	if cfg.ClientToolTimeoutSecs <= 0 {
		// 默认 240s：覆盖客户端 L3 工具审批（队首 180s 超时视为拒绝）+ 执行余量（0.9×下发值）
		cfg.ClientToolTimeoutSecs = 240
	}
	if cfg.SubAgentMaxIterations <= 0 {
		// 兜底防死循环（timeout 才是真实预算上限）：14 轮工具 + 1 轮强制收敛
		cfg.SubAgentMaxIterations = config.SubAgentDefaultMaxIterations
	}
	if cfg.SubAgentTimeoutSecs <= 0 {
		cfg.SubAgentTimeoutSecs = config.SubAgentDefaultTimeoutSeconds
	}
	if cfg.SubAgentCompactionThresholdTokens <= 0 {
		cfg.SubAgentCompactionThresholdTokens = config.SubAgentDefaultCompactionThresholdTokens
	}
	if strings.TrimSpace(cfg.SubAgentReasoningEffort) == "" {
		cfg.SubAgentReasoningEffort = config.SubAgentDefaultReasoningEffort
	}
	if cfg.SubAgentMaxIterationsLimit <= 0 {
		cfg.SubAgentMaxIterationsLimit = config.SubAgentDefaultMaxIterationsLimit
	}
	if cfg.SubAgentTimeoutSecondsLimit <= 0 {
		cfg.SubAgentTimeoutSecondsLimit = config.SubAgentDefaultTimeoutSecondsLimit
	}
	if cfg.WorkerRoleRepo == nil {
		panic("[orch] WorkerRoleRepo is required (wiring bug)")
	}
	if cfg.DebugPersistJSON && cfg.DebugJSONSink == nil {
		panic("[orch] debug_persist_json 开启但 DebugJSONSink 为 nil（接线 bug）")
	}
	if cfg.CompactionResourceExtraMaxChars == 0 {
		cfg.CompactionResourceExtraMaxChars = 50000
	}
	if cfg.EventResources == nil {
		if l, ok := cfg.EventLister.(EventResourceLoader); ok {
			cfg.EventResources = l
		}
	}

	var profileFacts profileFactGetter
	if cfg.ProfileFactRepo != nil {
		profileFacts = cfg.ProfileFactRepo
	}
	return &Orchestrator{
		flashClient:                 cfg.FlashClient,
		proClient:                   cfg.ProClient,
		registry:                    cfg.Registry,
		systemPromptBuilder:         cfg.PromptBuilder,
		msgRepo:                     cfg.MsgRepo,
		convRepo:                    cfg.ConvRepo,
		subMsgRepo:                  cfg.MsgRepo,
		subConvRepo:                 cfg.ConvRepo,
		embedder:                    cfg.Embedder,
		vectorStore:                 cfg.VectorStore,
		embeddingRepo:               cfg.EmbeddingRepo,
		maxIterations:               cfg.MaxIterations,
		defaultTemperature:          cfg.Temperature,
		defaultMaxTokens:            cfg.MaxTokens,
		contextWindow:               cfg.ContextWindow,
		strongContextWindow:         cfg.StrongContextWindow,
		maxConcurrency:              cfg.ToolMaxConcurrency,
		onChatEnd:                   cfg.OnChatEnd,
		verifyEnabled:               cfg.VerifyEnabled,
		verifyMaxRetries:            cfg.VerifyMaxRetries,
		verifyModel:                 cfg.VerifyModel,
		toolExcludes:                cfg.ToolExcludes,
		enforceMainLoopTools:        true,
		subAgentOnlyClientTools:     cfg.SubAgentOnlyClientTools,
		debugPersistJSON:            cfg.DebugPersistJSON,
		debugJSONSink:               cfg.DebugJSONSink,
		clientBridge:                cfg.ClientBridge,
		clientToolTimeout:           time.Duration(cfg.ClientToolTimeoutSecs) * time.Second,
		subAgentMaxIterations:       cfg.SubAgentMaxIterations,
		subAgentTimeout:             time.Duration(cfg.SubAgentTimeoutSecs) * time.Second,
		subAgentCompactionThreshold: cfg.SubAgentCompactionThresholdTokens,
		subAgentReasoningEffort:     cfg.SubAgentReasoningEffort,
		subAgentMaxIterationsLimit:  cfg.SubAgentMaxIterationsLimit,
		subAgentTimeoutLimit:        cfg.SubAgentTimeoutSecondsLimit,
		workerRoleRepo:              cfg.WorkerRoleRepo,
		subAgentCleanupTimeout:      10 * time.Second,
		memRepo:                     cfg.MemRepo,
		contextRetriever:            cfg.ContextRetriever,
		contextFormatter:            cfg.ContextFormatter,
		eventLister:                 cfg.EventLister,
		eventResources:              cfg.EventResources,
		resourceProvider:            cfg.ResourceProvider,
		resourceZoneEnabled:         cfg.ResourceZoneEnabled,
		resourceZoneBudget:          cfg.ResourceZoneBudget,
		resourceZoneBudgets:         cfg.ResourceZoneBudgets,
		resourceZoneQuotas:          cfg.ResourceZoneQuotas,
		profileFactRepo:             profileFacts,
		imageStore:                  cfg.ImageStore,
		compRepo:                    cfg.CompRepo,
		compactionThreshold:         cfg.CompactionThresholdTokens,
		compactionKeepTokens:        cfg.CompactionKeepTokens,
		compactionMaxOutput:         cfg.CompactionMaxOutputTokens,
		compactionResourceMaxRunes:  cfg.CompactionResourceExtraMaxChars,
		compactionDisabled:          cfg.BackgroundTasksDisabled,
		compactionTimeout:           120 * time.Second,
		compactionLocks:             newCompactionLockSet(),
		compactionSem:               make(chan struct{}, 2),
		proactiveRepo:               cfg.ProactiveRepo,
		eventRepo:                   cfg.EventRepo,
		proactiveCfg:                cfg.ProactiveConfig,
		personCfg:                   cfg.PersonConfig.Effective(),
		personRepo:                  cfg.PersonRepo,
		confirmBroker:               cfg.ConfirmBroker,
		confirmTimeout:              confirmTimeoutDuration(cfg.ConfirmTimeoutSeconds),
	}
}

func confirmTimeoutDuration(secs int) time.Duration {
	if secs <= 0 {
		secs = config.ProactiveDefaultConfirmationTimeoutSeconds
	}
	return time.Duration(secs) * time.Second
}

// FlashClient 返回 Flash 模型客户端（供预处理管线使用）
func (o *Orchestrator) FlashClient() llm.LLMClient {
	return o.flashClient
}

// workerThinkingConfig 把 worker 思考档位配置映射为 ChatRequest 的 Thinking/Effort。
// 空值/未知值回退默认 low（配置校验已拒绝非法值，这里兜底直构 Orchestrator 的测试）。
func workerThinkingConfig(effort string) (*bool, string) {
	normalized := strings.ToLower(strings.TrimSpace(effort))
	switch normalized {
	case "none":
		disabled := false
		return &disabled, ""
	case "low", "high", "max":
		enabled := true
		return &enabled, normalized
	default:
		enabled := true
		return &enabled, config.SubAgentDefaultReasoningEffort
	}
}

func (o *Orchestrator) workerThinkingConfig() (*bool, string) {
	return workerThinkingConfig(o.subAgentReasoningEffort)
}

// —— Run ——

func (o *Orchestrator) Run(ctx context.Context, req *RunRequest) (<-chan *llm.StreamEvent, error) {
	if req.ConversationID == "" {
		return nil, fmt.Errorf("conversation id is required")
	}

	// 资源区不再依赖上一条 user XML：从 checkpoint resource_extra + 历史 message extra 推导。

	var queryVec []float64
	if o.embedder != nil && !req.SkipRetrieval {
		// 用用户原话做 embedding 检索
		rawMsg := req.RawUserMessage
		if rawMsg == "" {
			rawMsg = req.UserMessageContent
		}
		queryVec = o.tryEmbedContent(ctx, rawMsg)
	}

	logging.S().Infof("[orch] run start: model=%s, msgs=%d, client_tools=%d", o.pickClient(req).ModelName(), len(req.Messages), len(req.ClientTools))

	// 1. system prompt：静态规则 + 资源前缀（profile/events，可合并 checkpoint resource_extra）+ 启用角色清单
	workerRoles := o.loadWorkerRoleSummaries(ctx, req.UserID)
	result, err := o.systemPromptBuilder.Build(ctx, promptbuilder.BuildOptions{
		UserID:                  req.UserID,
		AgentPrompt:             req.AgentSystemPrompt,
		Mode:                    req.Mode,
		BriefAnswer:             req.BriefAnswer,
		VoiceMode:               req.VoiceMode,
		ConversationID:          req.ConversationID,
		PinnedEventIDs:          req.PinnedEventIDs,
		CheckpointResourceExtra: req.CompactionResourceExtra,
		ResourceNow:             req.ResourceNow,
		WorkerRoles:             workerRoles,
	})
	if err != nil {
		logging.L().Error("[orch] prompt build", zap.Error(err))
		return nil, err
	}
	if result != nil {
		req.DefaultResourceSnapshot = result.ResourceSnapshot
	}

	// 2. 上下文检索（SkipRetrieval/embed 失败仍跑免 embedding 源：人物按名字精确命中注入）
	var retrieveResult *ctxflow.RetrieveResult
	if o.contextRetriever != nil {
		vec := queryVec
		if req.SkipRetrieval {
			vec = nil
		}
		retrieveResult, err = o.contextRetriever.Retrieve(ctx, mkSearchOptions(req, vec))
		if err != nil {
			logging.L().Error("[orch] retrieve", zap.Error(err))
		}
	}

	events := make(chan *llm.StreamEvent, 512)
	go o.runReActLoop(ctx, events, result.Prompt, retrieveResult, queryVec, req)
	return events, nil
}

// loadWorkerRoleSummaries 查询用户启用的角色并转换为主循环角色清单（每轮 Run 恰好一次）。
// 查询失败按有意降级处理：记录一次日志并继续无角色清单的对话。
func (o *Orchestrator) loadWorkerRoleSummaries(ctx context.Context, userID string) []promptbuilder.WorkerRoleSummary {
	if o.workerRoleRepo == nil {
		panic("[orch] workerRoleRepo is nil (wiring bug)")
	}
	roles, err := o.workerRoleRepo.ListEnabledByUser(ctx, userID)
	if err != nil {
		logging.L().Error(fmt.Sprintf("[orch] list worker roles failed (degrade: no role section) user=%s", userID), zap.Error(err))
		return nil
	}
	out := make([]promptbuilder.WorkerRoleSummary, 0, len(roles))
	for i := range roles {
		r := &roles[i]
		groups, gerr := r.RoleGroups()
		if gerr != nil {
			logging.L().Warn(fmt.Sprintf("[orch] skip invalid worker role %q in catalog", r.Name), zap.Error(gerr))
			continue
		}
		effort := strings.TrimSpace(r.ReasoningEffort)
		if effort == "" {
			effort = model.WorkerRoleEffortDefault
		}
		out = append(out, promptbuilder.WorkerRoleSummary{
			Name:            r.Name,
			Description:     r.Description,
			Groups:          groups,
			ReasoningEffort: effort,
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (o *Orchestrator) pickClient(req *RunRequest) llm.LLMClient {
	if req.DeepMode && o.proClient != nil {
		return o.proClient
	}
	return o.flashClient
}

// —— ReAct 主循环 ——

// sendEvent — 非阻塞发送事件，避免客户端断连后 goroutine 卡住
func (o *Orchestrator) sendEvent(events chan<- *llm.StreamEvent, evt *llm.StreamEvent) {
	select {
	case events <- evt:
	default:
	}
}

// streamTextChunks 将文本按 rune 分块、逐块延时发送，模拟流式打字效果。
// ctx 取消时提前返回。短文本（<= chunkSize）一次性发送。
func (o *Orchestrator) streamTextChunks(ctx context.Context, events chan<- *llm.StreamEvent, text string) {
	if text == "" {
		return
	}
	runes := []rune(text)
	chunkSize := 3
	delay := 30 * time.Millisecond

	if len(runes) <= chunkSize {
		o.sendEvent(events, &llm.StreamEvent{Type: "text_delta", Content: text})
		return
	}

	for i := 0; i < len(runes); i += chunkSize {
		select {
		case <-ctx.Done():
			return
		default:
		}

		end := i + chunkSize
		if end > len(runes) {
			end = len(runes)
		}
		chunk := string(runes[i:end])
		o.sendEvent(events, &llm.StreamEvent{Type: "text_delta", Content: chunk})

		if i+chunkSize < len(runes) {
			select {
			case <-ctx.Done():
				return
			case <-time.After(delay):
			}
		}
	}
}

// contextWindowFor 返回当前档位的上下文窗口上限。
// isStrong 与 pickClient 判定一致（req.DeepMode && proClient != nil）。
func (o *Orchestrator) contextWindowFor(isStrong bool) int {
	if isStrong && o.proClient != nil && o.strongContextWindow > 0 {
		return o.strongContextWindow
	}
	return o.contextWindow
}

// —— 工具函数 ——

func (o *Orchestrator) GenerateTitle(ctx context.Context, userID, convID, userMessage string) string {
	ctx = llmcost.DetachTurnAnchor(ctx)
	ctx = llmcost.WithScenario(ctx, llmcost.SubTitle, llmcost.ScenarioSpec{
		UserID: userID,
		ConvID: convID,
	})
	msg, err := o.flashClient.ChatSync(ctx, &llm.ChatRequest{
		SystemPrompt: "你是一个标题生成器，根据用户的消息内容生成一个 10 字以内的简短标题，只输出标题本身，不要加任何标点或引号。",
		Messages:     []llm.Message{{Role: "user", Content: userMessage}},
	})
	if err != nil {
		return ""
	}
	title := strings.TrimSpace(msg.Content)
	if len([]rune(title)) > 20 {
		title = string([]rune(title)[:20])
	}
	return title
}
