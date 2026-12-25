package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"strings"
	"unicode/utf8"

	"go.uber.org/zap"

	"xhan-helper/internal/config"
	"xhan-helper/internal/idgen"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/llmcost"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/profilefield"
	"xhan-helper/internal/service"
	"xhan-helper/internal/tool"
)

// 共享 System Prompt — 所有后处理 worker（summary/memory/state/profile 等）共用，
// 前缀固定以利用 LLM provider 的 prompt 缓存。每个 worker 的差异化内容全部放 user message。
const postChatSharedSystemPrompt = `你是一个对话后处理助手。负责对用户对话记录进行批量处理与分析。
输入的消息均为用户角色的发言，按时间顺序排列。`

// coldStartUserMessage — 冷启动 ReAct 的初始 user 消息（极简触发，具体指令在 system prompt 里）。
const coldStartUserMessage = "请搜索并提取我的用户画像。"

// coldStartMaxIterations — 冷启动 mini ReAct 最大轮次（含强制收敛轮，计入总数）。
const coldStartMaxIterations = 6

// coldStartFinalRoundPrompt — 冷启动强制收敛轮指令：主循环耗尽后逼出画像 JSON。
const coldStartFinalRoundPrompt = `[系统] 本轮已达最大步数限制。请不要再调用任何工具，直接根据你已收集到的信息输出用户画像 JSON。
按输出格式要求输出：{"字段名":["事实1","事实2"]}。没找到信息的字段省略；完全没找到输出 {}。`

// coldStartTools — 冷启动开放的只读工具（统一搜索覆盖 memory/note/summary/event/history 五个域）。
const coldStartTools = "unified_search"

// profileRules — 正常增量提取的规则（注入 user message XML <rules>）。
var profileRules = []string{
	"事实短句：无引导词（不写\"用户表示/他认为\"），直接写事实",
	"并列项用分号分隔；禁散文长句、禁重复",
	"已有事实未过时必须原样保留（复制原文）；已过时的省略",
	"若某字段所有事实均已过时，输出空数组表示清空该字段（如{\"长期目标\":[]}）",
	"只输出有变化或需修订的字段；无变化输出 {}",
	"只提取用户明确陈述的事实，不要从对话中推断",
	"无法确定的信息宁可省略，不要猜测",
	"画像只写稳定属性：条目不出现具体日期、金额、地点组合（如\"11-13青岛鲜啤\"\"喝了打200块\"\"10-17东京\"），出现即说明这是事件，整条不写",
	"每条必须能脱离上下文独立成立：不写\"以前\"\"上周\"\"某天\"这类时间参照，不写代词",
	"同字段内语义互斥时只保留最新一条（如\"已戒酒\"覆盖\"喝酒\"），不并存",
	"旅行、出差、看房、聚会这类有具体起止时间的安排属于事件，不进画像（任何字段都不要）",
}

// profileOutputFormat — 正常增量提取的输出格式约束（注入 user message XML <output_format>）。
const profileOutputFormat = `输出纯JSON（不要用markdown代码块包裹）：{"字段名":["事实1","事实2"],...}。
每个字段输出其完整事实列表（含保留的旧事实，原样复制原文）；仅输出本次有新信息或需修订的字段；无变化输出 {}。
单值字段输出长度为1的数组，如{"称呼":["哥"]}。`

// profileLegacyTask — 延迟迁移模式的 task 提示（facts 表为空、旧表有值时）。
const profileLegacyTask = "从以下对话记录中提取用户画像。注意：existing_profile 中的值是历史画像文本（可能混装多条事实），请拆分为独立事实列表后按格式输出"

// profileMigrationTask — 启动迁移的 task（纯拆分历史画像，无新对话）。
const profileMigrationTask = "请将以下历史画像文本拆分为独立事实列表"

// profileMigrationRules — 启动迁移专用规则（与增量不同：要求全量输出所有字段）。
var profileMigrationRules = []string{
	"对所有已有画像字段输出完整事实列表（拆分为独立事实）",
	"事实短句：无引导词，直接写事实；并列项用分号分隔；禁散文长句",
	"未过时的信息必须保留（可适当压缩原文）；不确定的信息保留原文",
	"单值字段输出长度为 1 的数组",
	"画像只写稳定属性：条目不出现具体日期、金额、地点组合，出现即说明这是事件，整条不搬",
	"每条必须能脱离上下文独立成立：不写\"以前\"\"上周\"\"某天\"这类时间参照，不写代词",
}

// profileMigrationOutputFormat — 启动迁移输出格式（全量，非"仅变化字段"）。
const profileMigrationOutputFormat = `输出纯JSON（不要用markdown代码块包裹）：{"字段名":["事实1","事实2"],...}。
对所有已有画像字段输出完整事实列表；单值字段输出长度为1的数组，如{"称呼":["哥"]}。
如果完全没有可拆分的信息，输出 {}。`

// quotaRetryMax — 配额校验失败后反馈 LLM 重新生成的最大次数。
const quotaRetryMax = 2

// cleanOutdatedKeepBatches — outdated 审计保留的批次数量，更旧的物理清理。
const cleanOutdatedKeepBatches = 3

// profilePlaceholders — LLM 可能输出的占位值，视为无信息，跳过写入。
var profilePlaceholders = map[string]bool{
	"": true, "未知": true, "无": true, "暂无": true, "不详": true,
}

// UserProfileWorker — 用户画像稳定层提取（PostChatWorker）。
// 双模式：
//   - 冷启动（facts 表为空且旧表为空）：mini ReAct（deep mode，Pro 模型，可选），LLM 用 unified_search 自主搜集信息后生成画像
//   - 正常增量（已有画像）：单次 Flash 提取当前 session user 消息中的新事实
//   - 延迟迁移（facts 表为空但旧表有值）：增量提取路径，existing 用旧表整段值，LLM 拆分后写入 facts 表
//
// 稳定层只走本 worker 单一写入通道，不向对话 LLM 提供画像修改工具。
type UserProfileWorker struct {
	flashClient  llm.LLMClient
	strongClient llm.LLMClient // 可选：冷启动用 Pro 模型（deep mode），nil 回退 Flash
	registry     *tool.Registry
	profileRepo  *service.UserProfileRepo // 旧表（延迟迁移读取）
	factRepo     *service.UserProfileFactRepo
	userRepo     *service.UserRepo    // 启动迁移遍历用户
	msgRepo      *service.MessageRepo // 会话水位查询（profile_extract consumer）
}

// UserProfileWorkerConfig — UserProfileWorker 依赖配置。
type UserProfileWorkerConfig struct {
	FlashClient  llm.LLMClient
	StrongClient llm.LLMClient // 可选：冷启动用 Pro 模型（deep mode），nil 回退 Flash
	Registry     *tool.Registry
	ProfileRepo  *service.UserProfileRepo
	FactRepo     *service.UserProfileFactRepo
	UserRepo     *service.UserRepo    // 启动迁移遍历用户；nil 时 RunStartupMigration 直接返回
	MsgRepo      *service.MessageRepo // profile_extract 水位查询；必需
}

// NewUserProfileWorker 创建画像提取 worker。必需依赖为 nil 时 panic（接线 bug 暴露在明处）。
func NewUserProfileWorker(cfg *UserProfileWorkerConfig) *UserProfileWorker {
	if cfg.FlashClient == nil || cfg.Registry == nil || cfg.ProfileRepo == nil || cfg.FactRepo == nil || cfg.MsgRepo == nil {
		panic("profile worker: required dependency nil (wiring bug)")
	}
	return &UserProfileWorker{
		flashClient:  cfg.FlashClient,
		strongClient: cfg.StrongClient,
		registry:     cfg.Registry,
		profileRepo:  cfg.ProfileRepo,
		factRepo:     cfg.FactRepo,
		userRepo:     cfg.UserRepo,
		msgRepo:      cfg.MsgRepo,
	}
}

// profileConsumerName — profile_extract consumer 名（postprocess_states.consumer）。
const profileConsumerName = "profile_extract"

// Name 实现 PostProcessConsumer。
func (w *UserProfileWorker) Name() string { return profileConsumerName }

// Scope 实现 PostProcessConsumer：画像水位按会话记录。
func (w *UserProfileWorker) Scope() PostProcessScopeType { return ScopeConversation }

// Run 实现 PostProcessConsumer：从 cursor 之后取会话原始 user 消息，提取并写入画像事实。
// 解析/冷启动/写库失败返回原 cursor + error（不推进水位）；成功后返回最后一条已处理消息坐标。
func (w *UserProfileWorker) Run(ctx context.Context, run PostProcessRun) (string, error) {
	if run.Scope.Type != ScopeConversation || run.Scope.ID == "" {
		return run.Cursor, fmt.Errorf("profile_extract: invalid scope %s/%s", run.Scope.Type, run.Scope.ID)
	}
	if run.UserID == "" {
		return run.Cursor, fmt.Errorf("profile_extract: missing user id for conv %s", run.Scope.ID)
	}
	coord, err := service.DecodeMessageCursor(run.Cursor)
	if err != nil {
		return run.Cursor, fmt.Errorf("profile_extract decode cursor: %w", err)
	}
	msgs, err := w.msgRepo.ListUserMessagesAfterCoord(ctx, run.Scope.ID, coord.Time, coord.ID)
	if err != nil {
		return run.Cursor, fmt.Errorf("profile_extract list user messages: %w", err)
	}
	if len(msgs) == 0 {
		return run.Cursor, nil
	}
	if err := w.ProcessMessages(ctx, run.UserID, run.Scope.ID, msgs); err != nil {
		return run.Cursor, err
	}
	last := msgs[len(msgs)-1]
	return service.EncodeMessageCursor(last.CreatedAt, last.ID), nil
}

// InitCursor 实现 PostProcessConsumer：会话迁移初始水位 = 最后一条同口径 user 消息坐标（无消息为空串）。
func (w *UserProfileWorker) InitCursor(ctx context.Context, scope PostProcessScope) (string, error) {
	coords, err := w.msgRepo.LatestUserMessageCoords(ctx, []string{scope.ID})
	if err != nil {
		return "", fmt.Errorf("profile_extract init cursor: %w", err)
	}
	return coords[scope.ID], nil
}

// InitCursors 实现 PostProcessBatchInitConsumer：按 200 会话分块批量取会话最后一条 user 消息坐标。
func (w *UserProfileWorker) InitCursors(ctx context.Context, scopes []PostProcessScope) (map[string]string, error) {
	out := make(map[string]string, len(scopes))
	const chunkSize = 200
	for start := 0; start < len(scopes); start += chunkSize {
		end := min(start+chunkSize, len(scopes))
		ids := make([]string, 0, end-start)
		for _, sc := range scopes[start:end] {
			ids = append(ids, sc.ID)
		}
		coords, err := w.msgRepo.LatestUserMessageCoords(ctx, ids)
		if err != nil {
			return nil, fmt.Errorf("profile_extract init cursors: %w", err)
		}
		for _, id := range ids {
			out[id] = coords[id]
		}
	}
	return out, nil
}

// ProcessMessages 按画像是否存在分流冷启动 / 正常增量。
func (w *UserProfileWorker) ProcessMessages(ctx context.Context, userID, convID string, userMsgs []model.Message) error {
	ctx = llmcost.WithScenario(ctx, llmcost.SubProfileExtract, llmcost.ScenarioSpec{
		UserID: userID,
		ConvID: convID,
	})
	hasFacts, err := w.factRepo.HasActive(ctx, userID)
	if err != nil {
		return fmt.Errorf("profile: HasActive: %w", err)
	}
	if hasFacts {
		return w.extractNormal(ctx, userID, convID, userMsgs, false)
	}
	hasLegacy, err := w.profileRepo.HasAny(ctx, userID)
	if err != nil {
		return fmt.Errorf("profile: HasAny(legacy): %w", err)
	}
	if !hasLegacy {
		logging.L().Info("[profile] cold start", zap.String("user_id", userID), zap.String("conv_id", shortConvID(convID)))
		return w.runColdStartReAct(ctx, userID, convID)
	}
	logging.L().Info("[profile] legacy migration", zap.String("user_id", userID), zap.String("conv_id", shortConvID(convID)))
	return w.extractNormal(ctx, userID, convID, userMsgs, true)
}

// ==================== 冷启动：mini ReAct ====================

// coldStartSystemPrompt 构建冷启动 system prompt（纯文本分节，含工具指引 + 字段定义 + 输出格式 + 规则）。
func coldStartSystemPrompt() string {
	return fmt.Sprintf(`你是一个用户画像提取助手。你的任务是搜索用户的记忆、笔记、
历史对话，了解用户的基本背景信息，然后提取用户画像。

—————— 可用工具 ——————

你只有一个工具：unified_search
- unified_search.semantic_search(query, types, top_k)
  语义搜索。types 可选 memory/note/summary/event/history，默认 memory/note/summary/event（不含 history；查历史需显式传 history）。top_k 默认 5
- unified_search.keyword_search(keywords, types, topic, top_k)
  关键词搜索。keywords 用空格/逗号分隔。types 同上（默认不含 history）；history 只搜最近 90 天，无命中放宽到 365 天。topic 仅对 memory/note 生效

建议先做一次宽泛搜索了解用户，再针对需要的字段做精确搜索。

—————— 提取字段 ——————

%s

—————— 输出格式 ——————

信息收集完成后，输出纯 JSON（不要用 markdown 代码块包裹）：
{"字段名":["事实1","事实2"],...}
每个字段输出完整事实列表；单值字段输出长度为1的数组，如{"称呼":["哥"]}。

没找到信息的字段直接省略，不要填"未知"、"无"等占位符。
如果完全没有找到任何信息，输出 {}。

—————— 重要规则 ——————

- 事实短句：无引导词，直接写事实；并列项分号分隔，禁散文长句
- 只填写用户明确陈述过的事实，禁止用你的推断填充
- 若某字段所有事实均已过时，输出空数组表示清空该字段（如{"长期目标":[]}）
- 不确定的信息宁可省略，不要猜测
- 画像只写稳定属性：条目不出现具体日期、金额、地点组合（如"11-13青岛鲜啤""喝了打200块"），出现即说明这是事件，整条不写
- 每条必须能脱离上下文独立成立：不写"以前""上周""某天"这类时间参照，不写代词
- 同字段内语义互斥时只保留最新一条（如"已戒酒"覆盖"喝酒"），不并存
- 旅行、出差、看房、聚会这类有具体起止时间的安排属于事件，不进画像（任何字段都不要）
- 你最多有 6 轮搜索机会，合理规划搜索内容`, profilefield.ProfileExtractFieldText())
}

// runColdStartReAct 冷启动：LLM 用 unified_search 自主搜集信息，输出画像 JSON 后写入 facts 表。
// 使用通用 MiniReAct 组件执行循环。失败（终止早/空内容/解析失败/写库失败）返回 error，不推进水位。
func (w *UserProfileWorker) runColdStartReAct(ctx context.Context, userID, convID string) error {
	ctx = llmcost.WithScenario(ctx, llmcost.SubProfileColdStart, llmcost.ScenarioSpec{
		UserID: userID,
		ConvID: convID,
	})
	tools := w.registry.GetLLMToolsFiltered([]string{coldStartTools, "raw_content"}) // unified_search 超阈值投影成 raw_id 后可续读

	// 冷启动用 deep mode（Pro 模型）提升提取质量；未注入 StrongClient 时回退 Flash
	client := w.flashClient
	var thinking *bool
	if w.strongClient != nil {
		client = w.strongClient
		t := true
		thinking = &t
	}

	react := NewMiniReAct(&MiniReActConfig{
		Client:           client,
		Tools:            tools,
		ToolRegistry:     w.registry,
		SystemPrompt:     coldStartSystemPrompt(),
		FinalRoundPrompt: coldStartFinalRoundPrompt,
		Thinking:         thinking,
		UserID:           userID,
		MaxIterations:    coldStartMaxIterations,
		Caller:           "profile-coldstart",
	})
	logging.L().Info("[profile] cold start",
		zap.String("model", client.ModelName()),
		zap.Int("max_iter", coldStartMaxIterations))
	result, err := react.Run(ctx, coldStartUserMessage)
	if err != nil {
		return fmt.Errorf("profile: cold start: %w", err)
	}
	if result.TerminatedEarly || result.FinalContent == "" {
		logging.L().Error("[profile] cold start ended without final JSON", zap.Int("iterations", result.Iterations))
		return fmt.Errorf("profile: cold start ended without final JSON (iterations=%d)", result.Iterations)
	}

	// 无工具调用 → 解析最终画像 JSON
	extracted, err := parseExtractedFacts(result.FinalContent)
	if err != nil {
		logging.L().Error("[profile] cold start final JSON parse error",
			zap.Int("content_chars", utf8.RuneCountInString(result.FinalContent)),
			zap.Error(err))
		return fmt.Errorf("profile: cold start parse: %w", err)
	}
	logging.L().Info("[profile] cold start extracted",
		zap.Int("fields", len(extracted)),
		zap.Int("iterations", result.Iterations))
	// 冷启动的事实来自历史记忆（用户过去确实说过），不是本轮推断 → 全部按用户自陈落 active
	if err := w.applyExtracted(ctx, userID, extracted, ""); err != nil {
		return fmt.Errorf("profile: cold start apply: %w", err)
	}
	return nil
}

// ==================== 正常增量提取 ====================

// extractNormal 正常增量：加载已有画像 + 本轮 session user 消息编码为 XML，单次 Flash 提取新事实。
// legacy=true 时（facts 空 + 旧表有值）走延迟迁移：existing 用旧表整段值，LLM 拆分为事实列表。
// 配额校验失败时反馈 LLM 重新生成（最多 quotaRetryMax 次），仍失败则截断兜底。
func (w *UserProfileWorker) extractNormal(ctx context.Context, userID, convID string, userMsgs []model.Message, legacy bool) error {
	if len(userMsgs) == 0 {
		return nil
	}

	userMsg, err := w.buildExtractionXML(ctx, userID, userMsgs, legacy)
	if err != nil {
		return err
	}

	extracted, err := w.chatExtractWithQuotaRetry(ctx, userID, userMsg)
	if err != nil {
		return err
	}
	if len(extracted) == 0 {
		return nil
	}
	logging.L().Info("[profile] normal extracted",
		zap.Int("fields", len(extracted)),
		zap.String("conv_id", shortConvID(convID)))
	return w.applyExtracted(ctx, userID, extracted, joinUserMessageText(userMsgs))
}

// chatExtractWithQuotaRetry 公共提取调用：ChatSync → parse → 配额校验，违规反馈 LLM 重新生成
// （最多 quotaRetryMax 次）；重试耗尽仍超限 → 截断兜底（返回 parsed，调用方 applyExtracted 时
// filterFacts 截断）。extractNormal 与 RunStartupMigration 共用。
func (w *UserProfileWorker) chatExtractWithQuotaRetry(ctx context.Context, userID, userMsg string) (map[string][]string, error) {
	messages := []llm.Message{{Role: "user", Content: userMsg}}
	var extracted map[string][]string
	for attempt := 0; ; attempt++ {
		resp, err := w.flashClient.ChatSync(ctx, &llm.ChatRequest{
			SystemPrompt: postChatSharedSystemPrompt,
			Messages:     messages,
			UserID:       userID,
		})
		if err != nil {
			return nil, fmt.Errorf("profile: extract chat: %w", err)
		}
		parsed, err := parseExtractedFacts(resp.Content)
		if err != nil {
			logging.L().Error("[profile] extract JSON parse error",
				zap.Int("content_chars", utf8.RuneCountInString(resp.Content)),
				zap.Error(err))
			return nil, fmt.Errorf("profile: extract parse: %w", err)
		}
		violations := w.validateQuota(ctx, userID, parsed)
		if len(violations) == 0 {
			extracted = parsed
			break
		}
		if attempt >= quotaRetryMax {
			// 重试仍超限（极罕见）→ 截断兜底 + log，保留信息主体
			logging.L().Warn("[profile] extract quota retries exhausted, truncate fallback",
				zap.Int("retries", quotaRetryMax),
				zap.String("violations", strings.Join(violations, "; ")))
			return parsed, nil
		}
		logging.L().Warn("[profile] extract quota violation",
			zap.Int("attempt", attempt+1),
			zap.String("violations", strings.Join(violations, "; ")))
		messages = append(messages,
			llm.Message{Role: "assistant", Content: resp.Content},
			llm.Message{Role: "user", Content: buildQuotaFeedback(violations)},
		)
	}
	return extracted, nil
}

// ==================== 解析与写入 ====================

// parseExtractedFacts 解析 LLM 输出 JSON。兼容字符串单值（"字段":"值"）与数组（"字段":["f1","f2"]）。
func parseExtractedFacts(content string) (map[string][]string, error) {
	var raw map[string]json.RawMessage
	if _, err := ParseFlashJSON(content, &raw); err != nil {
		return nil, err
	}
	out := make(map[string][]string, len(raw))
	for field, r := range raw {
		var s string
		if err := json.Unmarshal(r, &s); err == nil {
			out[field] = []string{s}
			continue
		}
		var arr []string
		if err := json.Unmarshal(r, &arr); err != nil {
			logging.L().Warn("[profile] field value not string or []string",
				zap.String("field", field),
				zap.Int("value_bytes", len(r)))
			continue
		}
		out[field] = arr
	}
	return out, nil
}

// quotaViolation — 配额校验违规项（文案直接给 LLM 看）。
type quotaViolation struct {
	Field string
	Msg   string
}

// validateQuota 校验提取结果的配额（MaxLen 单条长度 / MaxFacts 条数）。
// 只校验配额，不校验白名单（白名单外的字段在 applyExtracted 静默丢弃，不浪费重生成）。
// 返回违规列表，空 = 合规。
func (w *UserProfileWorker) validateQuota(_ context.Context, _ string, extracted map[string][]string) []string {
	var violations []string
	for field, facts := range extracted {
		def := profilefield.ProfileFieldDesc(field)
		if def == nil {
			continue
		}
		for i, f := range facts {
			if utf8.RuneCountInString(f) > def.MaxLen {
				violations = append(violations, fmt.Sprintf("字段\"%s\"第 %d 条 %d 字，超过上限 %d 字", field, i+1, utf8.RuneCountInString(f), def.MaxLen))
			}
		}
		if len(facts) > def.MaxFacts {
			violations = append(violations, fmt.Sprintf("字段\"%s\"共 %d 条，超过上限 %d 条", field, len(facts), def.MaxFacts))
		}
	}
	return violations
}

// buildQuotaFeedback 把违规项拼成给 LLM 的反馈（要求重新输出）。
func buildQuotaFeedback(violations []string) string {
	return "以下输出不满足约束：\n" + strings.Join(violations, "\n") + "\n请精简/拆分/删除违规内容后，按原格式重新输出完整 JSON（不要用 markdown 代码块包裹）。"
}

// applyExtracted 按白名单过滤并以单事务原子写入 facts 表（任何字段写库失败整体回滚并返回 error）。
// 每字段走 ReconcileFieldsAtomic 内的对账语义：仍在输出里的续命、消失的置过时、新增的按证据分档。
// evidenceText 是本 session 用户消息的原文：事实能在里面找到 → 判定用户自陈，直接 active；
// 找不到（LLM 改写或推断）→ 先进 pending，下次再被提及才晋升。
// evidenceText 为空（冷启动 / 启动迁移）视为全部用户自陈 —— 那些事实来自历史记忆，不是本轮推断。
// 超限兜底：单条 rune 截断、条数截取前 N（重试耗尽后的降级路径）。
func (w *UserProfileWorker) applyExtracted(ctx context.Context, userID string, extracted map[string][]string, evidenceText string) error {
	batchID := idgen.Next()
	normEvidence := normFactText(evidenceText)
	fieldInputs := make(map[string][]service.FactInput, len(extracted))

	for field, facts := range extracted {
		if !profilefield.InProfileWhitelist(field) {
			logging.L().Warn("[profile] field not in whitelist, drop", zap.Int("field_chars", utf8.RuneCountInString(field)))
			continue
		}
		def := profilefield.ProfileFieldDesc(field)
		// 空数组 = 清空意图（LLM 判定该字段所有事实均已过时；用户手写行不受影响）
		if len(facts) == 0 {
			fieldInputs[field] = nil
			continue
		}
		facts = filterFacts(facts, def)
		if len(facts) == 0 {
			continue // 过滤后变空（全是占位符）→ 忽略，不当作清空
		}
		inputs := make([]service.FactInput, 0, len(facts))
		stated, inferred := 0, 0
		for _, f := range facts {
			isStated := evidenceText == "" || strings.Contains(normEvidence, normFactText(f))
			if isStated {
				stated++
			} else {
				inferred++
			}
			inputs = append(inputs, service.FactInput{Value: f, UserStated: isStated})
		}
		fieldInputs[field] = inputs
		logging.L().Info("[profile] reconcile field",
			zap.String("field", field),
			zap.Int("facts", len(facts)),
			zap.Int("stated", stated),
			zap.Int("inferred", inferred))
	}

	if err := w.factRepo.ReconcileFieldsAtomic(ctx, userID, fieldInputs, batchID); err != nil {
		return fmt.Errorf("profile: reconcile fields: %w", err)
	}

	// outdated 审计保留最近 N 批，更旧物理清理（失败仅日志，不阻塞水位推进）
	if n, err := w.factRepo.CleanupOutdated(ctx, userID, cleanOutdatedKeepBatches); err != nil {
		logging.L().Warn("[profile] CleanupOutdated error", zap.Error(err))
	} else if n > 0 {
		logging.L().Info("[profile] cleaned outdated facts", zap.Int64("facts", n), zap.String("user_id", userID))
	}
	return nil
}

// normFactText 归一化用于「是否在本轮对话里说过」的判断：去空白、统一小写。
func normFactText(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(s), ""))
}

// filterFacts 过滤占位值 + 超限兜底截断（按 MaxLen 截单条、MaxFacts 截条数）。
func filterFacts(facts []string, def *profilefield.ProfileFieldDef) []string {
	out := make([]string, 0, len(facts))
	for _, f := range facts {
		f = strings.TrimSpace(f)
		if profilePlaceholders[f] {
			continue
		}
		if utf8.RuneCountInString(f) > def.MaxLen {
			logging.L().Warn("[profile] fact too long, truncate",
				zap.String("field", def.Field),
				zap.Int("chars", utf8.RuneCountInString(f)),
				zap.Int("max_chars", def.MaxLen))
			f = truncateRunes(f, def.MaxLen)
		}
		out = append(out, f)
	}
	if len(out) > def.MaxFacts {
		logging.L().Warn("[profile] too many facts, keep first",
			zap.String("field", def.Field),
			zap.Int("facts", len(out)),
			zap.Int("max_facts", def.MaxFacts))
		out = out[:def.MaxFacts]
	}
	return out
}

// joinUserMessageText 把本 session 的用户消息拼成一段纯文本（证据判定用）。
func joinUserMessageText(msgs []model.Message) string {
	var sb strings.Builder
	for _, m := range msgs {
		sb.WriteString(m.Content)
		sb.WriteString("\n")
	}
	return sb.String()
}

// factObservedDate 返回事实的观察日期（给提取 prompt 看"这条是什么时候知道的"）。
// observed_at 缺失时回退 created_at（老数据），格式 YYYY-MM-DD。
func factObservedDate(f model.UserProfileFact) string {
	t := f.CreatedAt
	if f.ObservedAt != nil {
		t = *f.ObservedAt
	}
	return t.In(config.BJ).Format("2006-01-02")
}

func truncateRunes(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n])
}

// ==================== 启动迁移 ====================

// RunStartupMigration 启动时异步迁移旧画像：对 facts 表为空但旧表有数据的用户，
// 用专用 prompt 全量拆分旧值写入 facts 表。幂等（HasActive 已迁则跳过），
// 失败只打日志不阻塞（下次启动重试；空闲任务 profile_extract 的 legacy 分支也会走拆分提取）。
// 单用户场景配置开关控制，迁移完成后可关闭。
func (w *UserProfileWorker) RunStartupMigration(ctx context.Context) {
	if w.userRepo == nil {
		logging.L().Warn("[profile] startup migration: userRepo nil, skip")
		return
	}
	users, err := w.userRepo.ListAll(ctx)
	if err != nil {
		logging.L().Error("[profile] startup migration: ListAll error", zap.Error(err))
		return
	}
	for _, u := range users {
		hasFacts, err := w.factRepo.HasActive(ctx, u.ID)
		if err != nil {
			logging.L().Error("[profile] startup migration: HasActive error", zap.String("user_id", shortID(u.ID)), zap.Error(err))
			continue
		}
		if hasFacts {
			continue // 已迁移（或已有增量数据），跳过
		}
		legacy, err := w.profileRepo.GetByUser(ctx, u.ID)
		if err != nil {
			logging.L().Error("[profile] startup migration: GetByUser error", zap.String("user_id", shortID(u.ID)), zap.Error(err))
			continue
		}
		if len(legacy) == 0 {
			continue
		}
		logging.L().Info("[profile] startup migration",
			zap.String("user_id", shortID(u.ID)),
			zap.Int("legacy_fields", len(legacy)))
		ctx = llmcost.WithScenario(ctx, llmcost.SubProfileExtract, llmcost.ScenarioSpec{
			UserID: u.ID,
		})
		userMsg, err := w.buildMigrationXML(ctx, legacy)
		if err != nil {
			logging.L().Error("[profile] startup migration: build XML error", zap.String("user_id", shortID(u.ID)), zap.Error(err))
			continue
		}
		extracted, err := w.chatExtractWithQuotaRetry(ctx, u.ID, userMsg)
		if err != nil {
			logging.L().Error("[profile] startup migration: chat error", zap.String("user_id", shortID(u.ID)), zap.Error(err))
			continue
		}
		if len(extracted) == 0 {
			continue
		}
		logging.L().Info("[profile] startup migration extracted",
			zap.String("user_id", shortID(u.ID)),
			zap.Int("fields", len(extracted)))
		if err := w.applyExtracted(ctx, u.ID, extracted, ""); err != nil {
			logging.L().Error("[profile] startup migration: apply error", zap.String("user_id", shortID(u.ID)), zap.Error(err))
		}
	}
	logging.L().Info("[profile] startup migration: done")
}

// buildMigrationXML 构造启动迁移的 user message XML（existing = 旧表全部字段，无 messages）。
func (w *UserProfileWorker) buildMigrationXML(ctx context.Context, legacy []model.UserProfile) (string, error) {
	doc := profileExtractionXML{
		Task:         profileMigrationTask,
		Fields:       profilefield.ProfileExtractFieldTextBrief(),
		Rules:        profileMigrationRules,
		OutputFormat: profileMigrationOutputFormat,
	}
	if len(legacy) > 0 {
		ex := &existingProfileXML{Fields: make([]existingFieldXML, 0, len(legacy))}
		for _, p := range legacy {
			ex.Fields = append(ex.Fields, existingFieldXML{Key: p.Field, Value: p.FieldValue})
		}
		doc.ExistingProfile = ex
	}
	var buf bytes.Buffer
	enc := xml.NewEncoder(&buf)
	enc.Indent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return "", fmt.Errorf("profile: encode migration XML: %w", err)
	}
	return buf.String(), nil
}

// ==================== XML 编码 ====================

// profileExtractionXML — 正常增量 user message 的 XML 结构。
type profileExtractionXML struct {
	XMLName         struct{}            `xml:"profile_extraction"`
	Task            string              `xml:"task"`
	ExistingProfile *existingProfileXML `xml:"existing_profile,omitempty"`
	Fields          string              `xml:"fields"`
	Messages        []profileMsgXML     `xml:"messages>msg"`
	Rules           []string            `xml:"rules>rule"`
	OutputFormat    string              `xml:"output_format"`
}

type existingProfileXML struct {
	Fields []existingFieldXML `xml:"field"`
}

type existingFieldXML struct {
	Key   string            `xml:"key,attr"`
	Facts []existingFactXML `xml:"fact"`
	Value string            `xml:"chardata,omitempty"` // legacy 模式（旧表整段值）
}

type existingFactXML struct {
	CreatedAt string `xml:"created_at,attr,omitempty"`
	Text      string `xml:",chardata"`
}

type profileMsgXML struct {
	Time string `xml:"time,attr"`
	Text string `xml:",chardata"`
}

// buildExtractionXML 构建增量提取的 user message XML。
// 优先用 facts 表 active 事实；legacy=true 时用旧表整段值（延迟迁移拆分）。
func (w *UserProfileWorker) buildExtractionXML(ctx context.Context, userID string, userMsgs []model.Message, legacy bool) (string, error) {
	doc := profileExtractionXML{
		Fields:       profilefield.ProfileExtractFieldTextBrief(),
		Messages:     buildProfileMsgs(userMsgs),
		Rules:        profileRules,
		OutputFormat: profileOutputFormat,
	}

	if legacy {
		doc.Task = profileLegacyTask
		existing, err := w.profileRepo.GetByUser(ctx, userID)
		if err != nil {
			return "", fmt.Errorf("profile: GetByUser(legacy): %w", err)
		}
		if len(existing) > 0 {
			ex := &existingProfileXML{Fields: make([]existingFieldXML, 0, len(existing))}
			for _, p := range existing {
				ex.Fields = append(ex.Fields, existingFieldXML{
					Key:   p.Field,
					Value: p.FieldValue,
				})
			}
			doc.ExistingProfile = ex
		}
	} else {
		doc.Task = "从以下对话记录中提取用户新画像信息"
		existing, err := w.factRepo.GetActiveByUser(ctx, userID)
		if err != nil {
			return "", fmt.Errorf("profile: GetActiveByUser: %w", err)
		}
		if len(existing) > 0 {
			byField := make(map[string][]existingFactXML)
			for _, f := range existing {
				byField[f.Field] = append(byField[f.Field], existingFactXML{
					CreatedAt: factObservedDate(f),
					Text:      f.Value,
				})
			}
			ex := &existingProfileXML{Fields: make([]existingFieldXML, 0, len(byField))}
			for field, facts := range byField {
				ex.Fields = append(ex.Fields, existingFieldXML{Key: field, Facts: facts})
			}
			doc.ExistingProfile = ex
		}
	}

	var buf bytes.Buffer
	enc := xml.NewEncoder(&buf)
	enc.Indent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return "", fmt.Errorf("profile: encode extraction XML: %w", err)
	}
	return buf.String(), nil
}

// buildProfileMsgs 把 session user 消息编码为 <messages> 块。
func buildProfileMsgs(msgs []model.Message) []profileMsgXML {
	out := make([]profileMsgXML, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, profileMsgXML{
			Time: m.CreatedAt.In(config.BJ).Format("2006-01-02 15:04"),
			Text: m.Content,
		})
	}
	return out
}

// truncateStr 截断长字符串用于日志。
func truncateStr(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
