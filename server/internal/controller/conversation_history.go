package controller

import (
	"encoding/json"
	"strings"

	"fmt"
	"go.uber.org/zap"
	"xhan-helper/internal/agent"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
)

// cleanMessages 过滤内部消息、清理调试字段、提取 Flash reply。
// 工具结果消息（IsInternal + Role="tool"）的内容会被注入到前一条 assistant 消息的
// tool_calls_json 中，然后丢弃。
func cleanMessages(msgs []model.Message) []model.Message {
	out := make([]model.Message, 0, len(msgs))
	for _, m := range msgs {
		if m.IsInternal {
			if m.Role == "tool" && len(out) > 0 {
				last := &out[len(out)-1]
				if last.Role == "assistant" && last.ToolCallsJSON != nil && *last.ToolCallsJSON != "" {
					injectToolResult(last, m.Content)
				}
			}
			continue
		}
		m.RequestJSON = nil
		m.ResponseJSON = nil
		if m.Role == "user" && m.OriginalContent != nil && *m.OriginalContent != "" {
			m.Content = *m.OriginalContent
		}
		if m.Role == "assistant" && isFlashEnvelope(m.Content) {
			m.Content = extractFlashReply(m.Content)
		}
		out = append(out, m)
	}
	merged := mergeConsecutiveAssistant(out)

	// 过滤掉 content 为空的 assistant 消息（纯工具调用包装，无可见内容）。
	// 例外：挂了生图卡片的消息必须保留，否则纯工具轮会把卡片一起丢掉。
	filtered := make([]model.Message, 0, len(merged))
	for _, m := range merged {
		if m.Role == "assistant" && m.Content == "" &&
			(m.ImageCardsJSON == nil || *m.ImageCardsJSON == "") {
			continue
		}
		filtered = append(filtered, m)
	}
	return filtered
}

// injectToolResult 将一条工具执行结果注入到 msg.ToolCallsJSON 数组中第一个尚未有
// result 字段的 tool call 上。多条 tool 消息按出现顺序依次调用即可一一对应。
func injectToolResult(msg *model.Message, resultJSON string) {
	var tcs []map[string]interface{}
	if err := json.Unmarshal([]byte(*msg.ToolCallsJSON), &tcs); err != nil {
		logging.L().Error(fmt.Sprintf("[conv] parse tool_calls_json for downlink failed: msg=%s", msg.ID), zap.Error(err))
		return
	}
	// 下标与 tcs 对齐：只有 html.get(full) 的整页会被换 stub，其余原样下发（下发不按大小截断）。
	for i := range tcs {
		if _, ok := tcs[i]["result"]; !ok {
			name := ""
			if fn, ok := tcs[i]["function"].(map[string]interface{}); ok {
				name, _ = fn["name"].(string)
			}
			if stub, ok := agent.StubToolResultForHistory(resultJSON, name, 0); ok {
				resultJSON = stub
			}
			var result interface{}
			if err := json.Unmarshal([]byte(resultJSON), &result); err != nil {
				tcs[i]["result"] = resultJSON
			} else {
				tcs[i]["result"] = result
			}
			break
		}
	}
	b, _ := json.Marshal(tcs)
	s := string(b)
	msg.ToolCallsJSON = &s
}

// mergeConsecutiveAssistant 合并连续的 assistant 消息（ReAct 多轮产生的碎片）。
// 拼接所有条的 content 和 reasoning，合并所有条的 tool_calls_json。
func mergeConsecutiveAssistant(msgs []model.Message) []model.Message {
	if len(msgs) <= 1 {
		return msgs
	}
	out := make([]model.Message, 0, len(msgs))
	i := 0
	for i < len(msgs) {
		m := msgs[i]
		if m.Role != "assistant" || agent.GetNoMerge(&m) {
			out = append(out, m)
			i++
			continue
		}
		// 收集连续的 assistant 消息
		group := []model.Message{m}
		j := i + 1
		for j < len(msgs) && msgs[j].Role == "assistant" && !agent.GetNoMerge(&msgs[j]) {
			group = append(group, msgs[j])
			j++
		}
		i = j

		if len(group) == 1 {
			out = append(out, m)
			continue
		}

		// 合并：拼接所有条的 content/reasoning，合并所有条的 tool_calls
		merged := group[len(group)-1]

		// 拼接所有非空 content，还原实时聊天中用户看到的完整文本流
		var contents []string
		for _, gm := range group {
			if gm.Content != "" {
				contents = append(contents, gm.Content)
			}
		}
		merged.Content = strings.Join(contents, "\n\n")

		var allTCs []json.RawMessage
		for _, gm := range group {
			if gm.ToolCallsJSON == nil || *gm.ToolCallsJSON == "" {
				continue
			}
			var tcs []json.RawMessage
			if err := json.Unmarshal([]byte(*gm.ToolCallsJSON), &tcs); err != nil {
				continue
			}
			allTCs = append(allTCs, tcs...)
		}
		if len(allTCs) > 0 {
			b, _ := json.Marshal(allTCs)
			s := string(b)
			merged.ToolCallsJSON = &s
		}
		// 合并 reasoning：拼接所有条有值的
		var reasonings []string
		for _, gm := range group {
			if gm.ReasoningContent != nil && *gm.ReasoningContent != "" {
				reasonings = append(reasonings, *gm.ReasoningContent)
			}
		}
		if len(reasonings) > 0 {
			s := strings.Join(reasonings, "\n\n")
			merged.ReasoningContent = &s
		} else {
			merged.ReasoningContent = nil
		}
		// 生图卡片可能挂在被合并的前一条 assistant 上（工具轮）；残留一份，别让合并吞掉。
		for _, gm := range group {
			if gm.ImageCardsJSON != nil && *gm.ImageCardsJSON != "" {
				merged.ImageCardsJSON = gm.ImageCardsJSON
			}
		}
		out = append(out, merged)
	}
	return out
}

// extractFlashReply 从 Flash LLM 的 JSON 输出中提取 reply 字段 + JSON 前的纯文本
func extractFlashReply(content string) string {
	var parsed struct {
		Reply string `json:"reply"`
	}
	prefix, err := agent.ParseFlashJSON(content, &parsed)
	if err != nil || parsed.Reply == "" {
		return prefix
	}
	if prefix != "" {
		return prefix + "\n\n" + parsed.Reply
	}
	return parsed.Reply
}

// isFlashEnvelope 判断 content 是否为 Flash LLM 的 JSON 信封（含 reply 或 tool_calls 字段，
// 且 JSON 对象之后没有正文）。普通 markdown 正文里嵌的 JSON（代码块/示例/内联 `{}`）不算信封，
// 避免 extractFlashReply 把正文截断到第一个 '{' 之前。
func isFlashEnvelope(content string) bool {
	cleaned := strings.TrimSpace(content)
	cleaned = strings.TrimPrefix(cleaned, "```json")
	cleaned = strings.TrimPrefix(cleaned, "```")
	cleaned = strings.TrimSpace(cleaned)

	start := strings.Index(cleaned, "{")
	if start < 0 {
		return false
	}
	dec := json.NewDecoder(strings.NewReader(cleaned[start:]))
	var raw map[string]json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		return false
	}
	_, hasReply := raw["reply"]
	_, hasTC := raw["tool_calls"]
	if !hasReply && !hasTC {
		return false
	}
	rest := strings.TrimSpace(cleaned[start+int(dec.InputOffset()):])
	return rest == "" || rest == "```"
}
