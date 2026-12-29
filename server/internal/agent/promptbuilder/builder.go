package promptbuilder

import (
	"context"
	"strings"
	"time"

	"fmt"
	"go.uber.org/zap"
	"xhan-helper/internal/agent/ctxresource"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/tool"
)

// PromptBuilder — system prompt 构建器，只负责静态 prompt 拼装。
// 上下文检索已迁移到 ctxflow 包；画像/摘要等动态内容注入 user 消息资源区，不进 system prompt。
type PromptBuilder struct {
	preRoleStatic    []StaticProvider
	postRoleStatic   []StaticProvider
	toolRules        []StaticProvider // Layer 3.5：工具选择/动作规则（plan/work 共用，限制在执行层）
	basePrompt       string
	promptResolver   PromptResolver
	resourceProvider ResourceProvider
}

// NewPromptBuilder 创建构建器。
// registry 用于生成主循环的 worker 工具能力目录；nil 仅用于测试降级（只输出固定提示，无能力目录）。
func NewPromptBuilder(
	basePrompt string,
	registry *tool.Registry,
	promptResolver PromptResolver,
	enableUserContextTrigger bool,
) *PromptBuilder {
	preRoleStatic := []StaticProvider{&corePrinciplesProvider{}}
	// reply_form 常驻（不随请求变化，保前缀缓存稳定）
	preRoleStatic = append(preRoleStatic, &replyFormProvider{})
	// answer_length 排在最后，仍按 opts.BriefAnswer 条件注入
	preRoleStatic = append(preRoleStatic, &answerLengthProvider{})
	// 主聊天只走原生 FC：工具定义随请求体 tools 下发；prompt 注入由 registry 生成的能力目录（无 schema）。
	postRoleStatic := []StaticProvider{&toolCatalogProvider{registry: registry}}

	// 工具规则：跟着工具目录走，不再混进行为准则（人格 ≠ 工具操作）。
	// plan/work 共用同一份 system prompt（字节稳定）；plan 限制在执行层。
	toolRules := []StaticProvider{&subagentPriorityProvider{}, &eventOverviewProvider{}, &personRuleProvider{}}
	if enableUserContextTrigger {
		toolRules = append(toolRules, &userContextTriggerProvider{})
	}

	return &PromptBuilder{
		basePrompt:     basePrompt,
		promptResolver: promptResolver,
		preRoleStatic:  preRoleStatic,
		postRoleStatic: postRoleStatic,
		toolRules:      toolRules,
	}
}

// SetResourceProvider 注入动态资源 provider（profile + 无条件 events）。nil = 纯静态（测试/worker 场景）。
func (b *PromptBuilder) SetResourceProvider(p ResourceProvider) { b.resourceProvider = p }

// BuildDefaultResource 返回当前默认资源快照（首次 compaction 基线，与无 checkpoint 时 Build 的资源段同口径）。
func (b *PromptBuilder) BuildDefaultResource(ctx context.Context, opts BuildOptions) (*ctxresource.Snapshot, error) {
	if b.resourceProvider == nil {
		return &ctxresource.Snapshot{V: ctxresource.SchemaVersion}, nil
	}
	return b.resourceProvider.BuildDefault(ctx, resourceBuildOptions(opts))
}

func resourceBuildOptions(opts BuildOptions) ResourceBuildOptions {
	now := opts.ResourceNow
	if now.IsZero() {
		now = time.Now()
	}
	return ResourceBuildOptions{
		UserID:         opts.UserID,
		ConversationID: opts.ConversationID,
		PinnedEventIDs: opts.PinnedEventIDs,
		Now:            now,
	}
}

// Build 构建 system prompt（行为准则 + 角色定义 + 工具定义 + 资源前缀 profile/events）。
//
// 前缀缓存说明：本函数输出是 system prompt，会话内字节稳定才命中 DeepSeek 前缀缓存。
// 现有按请求变化的判断（BriefAnswer / VoiceMode）都属于
// 「刻意为之的逐请求变化」：带 brief_answer 的那一轮及其后一轮会丢失消息历史的缓存复用
// （system prompt 在 |S| 处分叉）。低频动作（如用户主动开「精炼回答」）可接受，
// 高频路径不要往这里加条件。
func (b *PromptBuilder) Build(ctx context.Context, opts BuildOptions) (*BuildResult, error) {
	var sb strings.Builder

	// Layer 1: 行为准则
	for _, sp := range b.preRoleStatic {
		// 回答长度约束只在 brief_answer 轮注入；语音轮由末尾的 voice_mode 段接管
		if sp.Name() == "answer_length" && (!opts.BriefAnswer || opts.VoiceMode) {
			continue
		}
		if s := sp.Render(ctx); s != "" {
			if title := sp.SectionTitle(); title != "" {
				sb.WriteString("## ")
				sb.WriteString(title)
				sb.WriteString("\n\n")
			}
			sb.WriteString(s)
			sb.WriteString("\n")
		}
	}

	// Layer 2: 角色定义
	sb.WriteString("\n## 角色定义\n\n")
	rolePrompt := b.resolveRolePrompt(ctx, opts)
	for _, line := range strings.Split(rolePrompt, "\n") {
		sb.WriteString("> ")
		sb.WriteString(line)
		sb.WriteString("\n")
	}

	// Layer 3: 输出规范 + 工具定义
	// plan/work 共用同一份 system prompt（字节稳定，前缀缓存友好）；plan 限制放执行层，
	// 模式提示由 controller 经 ModeNotice 注入当前 user 消息。
	for _, sp := range b.postRoleStatic {
		section := renderStaticWithOptions(ctx, sp, opts)
		if section == "" {
			continue
		}
		if title := sp.SectionTitle(); title != "" {
			sb.WriteString("## ")
			sb.WriteString(title)
			sb.WriteString("\n\n")
		}
		sb.WriteString(section)
		sb.WriteString("\n")
	}

	// Layer 3.5: 工具规则——子任务/事件全貌/用户信息深挖/HTML 改版。
	// 紧跟工具目录，规则贴着它管的工具；plan/work 同一份（限制在执行层）。
	for _, sp := range b.toolRules {
		s := sp.Render(ctx)
		if s == "" {
			continue
		}
		if title := sp.SectionTitle(); title != "" {
			sb.WriteString("## ")
			sb.WriteString(title)
			sb.WriteString("\n\n")
		}
		sb.WriteString(s)
		sb.WriteString("\n")
	}

	// Layer 3.6: 资源前缀——profile + 无条件 events（recent-14 summary+3 / 老 index），
	// 并与 checkpoint.resource_extra 合并。放静态规则之后、语音约束之前，保证跨轮字节稳定。
	// 主链路读取失败按有意降级处理：记录 error 日志并跳过对应资源，避免坏 checkpoint/DB 故障让会话永久不可聊；
	// compaction 首次基线走 BuildDefaultResource（仍严格返回错误）。
	var resourceSnap *ctxresource.Snapshot
	if b.resourceProvider != nil {
		snap, err := b.resourceProvider.BuildDefault(ctx, resourceBuildOptions(opts))
		if err != nil {
			logging.L().Warn(fmt.Sprintf("[promptbuilder] WARNING: build default resources failed (degrade: skip resources) conv=%s", opts.ConversationID), zap.Error(err))
		} else {
			if opts.CheckpointResourceExtra != "" {
				cp, perr := ctxresource.ParseSnapshot(opts.CheckpointResourceExtra)
				if perr != nil {
					logging.L().Warn(fmt.Sprintf("[promptbuilder] WARNING: invalid checkpoint resource_extra (degrade: ignore checkpoint) conv=%s", opts.ConversationID), zap.Error(perr))
				} else {
					snap = ctxresource.MergeSnapshotsForSystem(snap, cp, opts.PinnedEventIDs)
				}
			}
			rendered, rerr := b.resourceProvider.Render(ctx, snap)
			if rerr != nil {
				logging.L().Warn(fmt.Sprintf("[promptbuilder] WARNING: render resources failed (degrade: skip resource prefix) conv=%s", opts.ConversationID), zap.Error(rerr))
			} else {
				// 只有 render 成功才把快照视为「system 实际可见资源」；渲染失败置 nil，避免 pin_delta 误判已投递。
				resourceSnap = snap
				if rendered != "" {
					logging.S().Infof("[promptbuilder] resource_prefix: conv=%s runes=%d bytes=%d", opts.ConversationID, len([]rune(rendered)), len(rendered))
					sb.WriteString("\n")
					sb.WriteString(rendered)
					sb.WriteString("\n")
				}
			}
		}
	}

	// Layer 4: 语音约束（仅语音轮）——放最后一段，位置贴近用户消息，遵循度最高。
	// 非语音轮整段不输出，system prompt 与平时逐字节相同（前缀缓存不受影响）。
	if opts.VoiceMode {
		sp := &voiceModeProvider{}
		sb.WriteString("## ")
		sb.WriteString(sp.SectionTitle())
		sb.WriteString("\n\n")
		sb.WriteString(sp.Render(ctx))
		sb.WriteString("\n")
	}

	return &BuildResult{Prompt: sb.String(), ResourceSnapshot: resourceSnap}, nil
}

// renderStaticWithOptions 优先调用 OptionsStaticProvider.RenderWithOptions（拿到 BuildOptions），否则回落 Render。
func renderStaticWithOptions(ctx context.Context, sp StaticProvider, opts BuildOptions) string {
	if p, ok := sp.(OptionsStaticProvider); ok {
		return p.RenderWithOptions(ctx, opts)
	}
	return sp.Render(ctx)
}

// resolveRolePrompt — 角色定义解析。优先级: AgentPrompt > UserPrompt > basePrompt。
func (b *PromptBuilder) resolveRolePrompt(ctx context.Context, opts BuildOptions) string {
	if opts.AgentPrompt != "" {
		return opts.AgentPrompt
	}
	if b.promptResolver != nil {
		if custom := b.promptResolver.ResolveActive(ctx, opts.UserID, "flash"); custom != "" {
			return custom
		}
	}
	return b.basePrompt
}
