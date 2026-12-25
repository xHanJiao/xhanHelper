package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"go.uber.org/zap"
	"xhan-helper/internal/agent/ctxflow"
	"xhan-helper/internal/agent/ctxresource"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
)

// MsgExtra — message.extra 字段的序列化结构。
// 在保存 assistant 消息前，由 orchestrator 从不同来源合并构造后 JSON 编码写入 DB。
type MsgExtra struct {
	// Providers — prompt 构建追溯。
	// 来源：ctxflow.RetrieveTrace.Providers。
	// 每个 ProviderTrace 记录一个 provider（static 或 search）的构建详情，
	// 供前端 AdminView / MessageDebugView 展示 prompt 构建过程。
	Providers []ctxflow.ProviderTrace `json:"providers,omitempty"`

	// UserMessagePrefix — 检索内容的 XML 前缀，拼接到当前轮 user message 前面。
	// 来源：promptbuilder.BuildResult.UserMessagePrefix。
	// 供前端 MessageDebugView 展示完整的 user 消息体（含检索上下文）。
	UserMessagePrefix string `json:"user_message_prefix,omitempty"`

	// Usage — LLM token 用量及缓存命中信息。
	// 来源：llm.StreamEvent.Usage（DeepSeek SSE done 事件中解析）。
	// prompt_cache_hit_tokens / prompt_cache_miss_tokens 反映 DeepSeek 上下文硬盘缓存命中情况。
	Usage *llm.Usage `json:"usage,omitempty"`

	// WindowSize — Deprecated: 旧扩张窗口轮数，仅兼容解析旧消息 JSON；业务不再读写。
	WindowSize int `json:"window_size,omitempty"`

	// SessionStartMsgID — Deprecated: 旧 session 起始消息 ID，仅兼容解析旧消息 JSON；业务不再读写。
	SessionStartMsgID string `json:"session_start_msg_id,omitempty"`

	// NoMerge — 标记为独立消息，不被 mergeConsecutiveAssistant 合并到相邻 assistant。
	// 用于提醒 ack 等系统自动创建的片段，防止被拼到上一轮助手回复末尾。
	NoMerge bool `json:"no_merge,omitempty"`

	// ResourceInject — 当前消息冻结的小资源区结构化快照（v1）：事件/记忆额外注入与 event 工具快照。
	ResourceInject *ctxresource.Inject `json:"resource_inject,omitempty"`

	// EnvelopeV — user 消息信封冻结版本（1 = 发送时的 XMLContext 原字节可重放；0 = 旧消息走 legacy 简化重放）。
	EnvelopeV int `json:"envelope_v,omitempty"`
}

func msgDebugID(msg *model.Message) string {
	if msg == nil {
		return "nil"
	}
	id := msg.ID
	if len(id) > 8 {
		id = id[:8]
	}
	return id
}

// mergeMsgExtra 从消息中读取已有 Extra，调用 fn 修改后写回。
// 原有 Extra 解析失败时记录日志并拒绝覆盖（避免静默清空既有 trace/usage/resource_inject 等字段）。
func mergeMsgExtra(msg *model.Message, fn func(extra *MsgExtra)) {
	var extra MsgExtra
	if msg.Extra != nil && strings.TrimSpace(*msg.Extra) != "" {
		if err := json.Unmarshal([]byte(*msg.Extra), &extra); err != nil {
			logging.L().Error(fmt.Sprintf("[msg_extra] unmarshal error for msg %s (refuse overwrite)", msgDebugID(msg)), zap.Error(err))
			return
		}
	}
	fn(&extra)
	b, err := json.Marshal(extra)
	if err != nil {
		logging.L().Error(fmt.Sprintf("[msg_extra] marshal error for msg %s", msgDebugID(msg)), zap.Error(err))
		return
	}
	s := string(b)
	msg.Extra = &s
}

// ReadMsgExtra 严格解析消息 Extra；nil/空返回空结构。
func ReadMsgExtra(msg *model.Message) (*MsgExtra, error) {
	var extra MsgExtra
	if msg == nil || msg.Extra == nil || strings.TrimSpace(*msg.Extra) == "" {
		return &extra, nil
	}
	if err := json.Unmarshal([]byte(*msg.Extra), &extra); err != nil {
		return nil, fmt.Errorf("msg %s extra: %w", msgDebugID(msg), err)
	}
	if extra.ResourceInject != nil {
		if err := ctxresource.ValidateInject(extra.ResourceInject); err != nil {
			return nil, fmt.Errorf("msg %s resource_inject: %w", msgDebugID(msg), err)
		}
		extra.ResourceInject = ctxresource.NormalizeInject(extra.ResourceInject)
	}
	return &extra, nil
}

// GetResourceInject 读取消息的 resource_inject；无则返回 nil,nil；损坏/非法返回显式错误（调用方决定跳过或失败）。
func GetResourceInject(msg *model.Message) (*ctxresource.Inject, error) {
	extra, err := ReadMsgExtra(msg)
	if err != nil {
		return nil, err
	}
	return extra.ResourceInject, nil
}

// SetResourceInject 写入冻结小资源区；空条目/空 inject 不写空壳。
func SetResourceInject(msg *model.Message, inj *ctxresource.Inject) {
	if msg == nil {
		return
	}
	if inj == nil {
		return
	}
	if err := ctxresource.ValidateInject(inj); err != nil {
		logging.L().Warn(fmt.Sprintf("[msg_extra] refuse invalid resource_inject for msg %s", msgDebugID(msg)), zap.Error(err))
		return
	}
	norm := ctxresource.NormalizeInject(inj)
	if norm == nil || len(norm.Entries) == 0 {
		return
	}
	mergeMsgExtra(msg, func(extra *MsgExtra) {
		extra.ResourceInject = norm
	})
}

// SetEnvelopeV 冻结 user 消息信封版本（发送后历史重放原字节 XMLContext）。
func SetEnvelopeV(msg *model.Message, v int) {
	mergeMsgExtra(msg, func(extra *MsgExtra) {
		extra.EnvelopeV = v
	})
}

// GetEnvelopeV 读取消息信封版本；未设置返回 0（legacy 简化重放）。
func GetEnvelopeV(msg *model.Message) (int, error) {
	extra, err := ReadMsgExtra(msg)
	if err != nil {
		return 0, err
	}
	return extra.EnvelopeV, nil
}

// ErrNoResourceInject — 消息无小资源区（正常空态，不算错误）。
var ErrNoResourceInject = errors.New("no resource_inject")

// SetUsage 设置消息的 LLM token 用量。自动与已有 Extra 合并。
func SetUsage(msg *model.Message, usage *llm.Usage) {
	mergeMsgExtra(msg, func(extra *MsgExtra) {
		extra.Usage = usage
	})
}

// SetNoMerge 标记消息为独立消息，不被 mergeConsecutiveAssistant 合并。
func SetNoMerge(msg *model.Message) {
	mergeMsgExtra(msg, func(extra *MsgExtra) {
		extra.NoMerge = true
	})
}

// GetNoMerge 读取消息的独立标记，未设置返回 false。
func GetNoMerge(msg *model.Message) bool {
	if msg.Extra == nil {
		return false
	}
	extra, err := ReadMsgExtra(msg)
	if err != nil {
		logging.L().Error("[msg_extra] read no_merge", zap.Error(err))
		return false
	}
	return extra.NoMerge
}
