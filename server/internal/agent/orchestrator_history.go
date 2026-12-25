package agent

import (
	"encoding/json"
	"fmt"

	"go.uber.org/zap"
	"xhan-helper/internal/config"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

// SimpleUserContent 生成历史 user 消息的简化内容：原文 + 时间戳（资源区方案）。
// 优先 OriginalContent（历史消息里的原始输入），否则用 Content。
// 时间戳按北京时间，格式 `[2006-01-02 15:04] `（带年份，跨年回放时相对日期才不算错年）。
func SimpleUserContent(m *model.Message) string {
	text := m.Content
	if m.OriginalContent != nil && *m.OriginalContent != "" {
		text = *m.OriginalContent
	}
	return fmt.Sprintf("[%s] %s", m.CreatedAt.In(config.BJ).Format("2006-01-02 15:04"), text)
}

// isNativeToolCallID 判断 tool_call_id 是否为 LLM 原生 FC 返回的真实 ID。
// idgen 使用 Snowflake，ID 为纯数字字符串；LLM 返回的 tool_call ID 含字母。
func isNativeToolCallID(id string) bool {
	for _, c := range id {
		if c < '0' || c > '9' {
			return true
		}
	}
	return false
}

// BuildMessagesForFlash 将数据库标准消息转换为 LLM 消息格式。
// useNativeFC=true 时保留 role=tool 和 tool_call_id（供原生 function calling）。
// 历史重放直接使用落库原字节（稳定投影在首次发送前已完成），不再做 replay stub / 截断。
func BuildMessagesForFlash(history []model.Message, useNativeFC bool) []llm.Message {
	return buildMessagesForFlash(history, useNativeFC, true)
}

// BuildMessagesForSummary 供 compaction 摘要输入：所有 user 消息统一简化为 `[时间] 原文`，
// 不把历史小资源区/信封注入摘要请求（与当前 user 归一化口径一致）。
func BuildMessagesForSummary(history []model.Message) []llm.Message {
	return buildMessagesForFlash(history, true, false)
}

func buildMessagesForFlash(history []model.Message, useNativeFC bool, replayFrozen bool) []llm.Message {
	msgs := make([]llm.Message, 0, len(history))
	for _, m := range history {
		// 过滤内部系统消息（检验请求/反馈），避免泄露到 LLM 对话
		if m.Role == "system" {
			continue
		}
		if m.Role == "tool" {
			content := m.Content
			if useNativeFC && m.ToolCallID != nil && isNativeToolCallID(*m.ToolCallID) {
				// 原生 FC：保留 role=tool，关联 tool_call_id
				msgs = append(msgs, llm.Message{
					Role:       "tool",
					Content:    content,
					ToolCallID: *m.ToolCallID,
				})
			} else {
				// prompt engineering：包装成 user 消息
				msgs = append(msgs, llm.Message{
					Role:    "user",
					Content: content,
				})
			}
		} else {
			content := m.Content
			hasXML := m.XMLContext != nil && *m.XMLContext != ""
			if m.Role == "user" && hasXML {
				if !replayFrozen {
					content = SimpleUserContent(&m)
				} else {
					// 缓存友好布局：新消息发送时冻结信封（envelope_v=1），历史重放原字节 XMLContext；
					// 旧消息无标记走 legacy 简化重放（原文 + 时间戳），不迁移旧数据。
					v, err := GetEnvelopeV(&m)
					switch {
					case err != nil:
						logging.L().Warn(fmt.Sprintf("[orch] envelope_v parse failed msg=%s, fallback legacy", m.ID), zap.Error(err))
						content = SimpleUserContent(&m)
					case v >= 1:
						content = *m.XMLContext
					default:
						content = SimpleUserContent(&m)
					}
				}
			} else if m.Role == "user" && service.GetForkLegacyReplay(&m) {
				// fork 复制的 legacy user 消息已裁掉 XML 并写入显式标记：回退 SimpleUserContent 重放。
				content = SimpleUserContent(&m)
			}
			msg := llm.Message{ID: m.ID, Role: m.Role, Content: content}
			if m.Role == "user" {
				// 只带引用 id，具体 file_id 由 AttachReplayImages 按重放窗口解析（需 I/O + 懒上传）
				msg.ImageIDs = GetImageIDs(&m)
			}
			if m.ToolCallID != nil {
				msg.ToolCallID = *m.ToolCallID
			}
			// 必须回传 reasoning_content：ReAct 循环内发送的 assistant 消息带思维链，
			// 若重放时省略，请求字节与上一轮不一致，破坏 DeepSeek 上下文前缀缓存。
			// （DeepSeek 文档：工具调用轮的 reasoning_content 必须回传；纯文本轮回传会被忽略，无害）
			if m.ReasoningContent != nil {
				msg.ReasoningContent = *m.ReasoningContent
			}
			// 方舟思考模型要求回传 encrypted_content（加密思考原文），同理随消息恢复
			if m.EncryptedContent != nil {
				msg.EncryptedContent = *m.EncryptedContent
			}
			if m.ToolCallsJSON != nil && *m.ToolCallsJSON != "" {
				var tcs []llm.ToolCall
				if err := json.Unmarshal([]byte(*m.ToolCallsJSON), &tcs); err != nil {
					logging.L().Error(fmt.Sprintf("[orch] parse tool_calls for history replay failed: msg=%s", m.ID), zap.Error(err))
				} else if useNativeFC {
					msg.ToolCalls = tcs
				}
			}

			msgs = append(msgs, msg)
		}
	}
	if useNativeFC {
		msgs = sanitizeOrphanToolMsgs(msgs)
		sanitizeOrphanToolCalls(msgs)
	}
	return msgs
}

// sanitizeOrphanToolMsgs 清理孤儿 tool 消息（与 sanitizeOrphanToolCalls 反向）：
// role=tool 消息的 tool_call_id 必须能对应到其前侧最近一个携带 tool_calls 的
// assistant 消息，且两者之间不能被 user 等其他消息隔断。
//
// 产生背景：同一会话并发执行两个 ReAct 循环（旧循环客户端工具超时等待期间，
// 用户重发消息启动新循环）且写入交叉时，DB 会留下 assistant(tool_calls) → user →
// tool 的错位结构。DeepSeek 对 role=tool 校验"必须是前置 assistant tool_calls 的
// 响应"，此时返回 400 拒绝整个请求，会话后续所有消息报废。
//
// 孤儿 tool 消息降级为 role=user（保留工具结果内容，LLM 仍可引用），随后
// sanitizeOrphanToolCalls 会把对应 assistant 上已无结果的 tool_calls 剔除，
// 两者组合保证发给 LLM 的消息结构合法。
func sanitizeOrphanToolMsgs(msgs []llm.Message) []llm.Message {
	for i := range msgs {
		if msgs[i].Role != "tool" {
			continue
		}
		matched := false
		for j := i - 1; j >= 0; j-- {
			if msgs[j].Role == "tool" {
				continue
			}
			// 遇到非 tool 消息即停止：最近的相关消息不是 assistant(tool_calls)
			// （user 隔断 / assistant 无 tool_calls / 序列开头）则视为孤儿
			if msgs[j].Role == "assistant" {
				for _, tc := range msgs[j].ToolCalls {
					if tc.ID == msgs[i].ToolCallID {
						matched = true
						break
					}
				}
			}
			break
		}
		if !matched {
			logging.S().Infof("[orch] sanitize: degrading orphan tool result (no matching preceding tool_calls), tool_call_id=%s → role=tool becomes user", msgs[i].ToolCallID)
			msgs[i].Role = "user"
			// tool_call_id 仅对 role=tool 合法，降级后必须清掉
			msgs[i].ToolCallID = ""
		}
	}
	return msgs
}

// sanitizeOrphanToolCalls 清理孤儿 tool_calls：
// DB 中若某条 assistant 消息声明了 tool_calls，但对应的 tool 结果消息被手动删除，
// 则 DeepSeek API 会返回 400 "insufficient tool messages following tool_calls message"。
// 此函数扫描消息列表，将没有匹配 tool 结果的 tool_call 剔除，并记录日志。
func sanitizeOrphanToolCalls(msgs []llm.Message) {
	for i := 0; i < len(msgs); i++ {
		if msgs[i].Role != "assistant" || len(msgs[i].ToolCalls) == 0 {
			continue
		}
		// 收集该 assistant 后面连续 role=tool 消息的 tool_call_id
		seen := make(map[string]bool)
		for j := i + 1; j < len(msgs); j++ {
			if msgs[j].Role == "tool" {
				seen[msgs[j].ToolCallID] = true
			} else {
				break
			}
		}
		// 剔除孤儿 tool_call
		var kept []llm.ToolCall
		for _, tc := range msgs[i].ToolCalls {
			if seen[tc.ID] {
				kept = append(kept, tc)
			} else {
				logging.S().Warnf("[orch] sanitize: dropping orphan tool_call id=%s func=%s — no matching tool result in history", tc.ID, tc.Function.Name)
			}
		}
		if len(kept) != len(msgs[i].ToolCalls) {
			msgs[i].ToolCalls = kept
		}
	}
}
