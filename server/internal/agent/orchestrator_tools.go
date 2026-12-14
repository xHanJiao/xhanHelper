package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/tool"
)

// filterToolDefs 从工具定义中剔除配置排除的工具（按工具名精确匹配，控 token 成本）。
func filterToolDefs(defs []llm.ToolDefinition, excludes []string) []llm.ToolDefinition {
	if len(excludes) == 0 {
		return defs
	}
	excluded := make(map[string]bool, len(excludes))
	for _, n := range excludes {
		excluded[n] = true
	}
	kept := make([]llm.ToolDefinition, 0, len(defs))
	for _, d := range defs {
		if !excluded[d.Name] {
			kept = append(kept, d)
		}
	}
	return kept
}

// collectToolResultsNative 原生 FC 路径：工具结果以 role=tool 保存，关联真实 tool_call_id。
func (o *Orchestrator) collectToolResultsNative(ctx context.Context, internalTCs []tool.ToolCall, nativeTCs []llm.ToolCall, toolCallResults []toolExecResult, events chan<- *llm.StreamEvent, convID string, userID string, msgs []llm.Message, hidden bool) []llm.Message {
	for i := range internalTCs {
		// res 由 executeConcurrently 保证每个下标都有值；这里不解引用兜底：缺了就该炸在明处。
		res := toolCallResults[i].result
		resJSON, err := json.Marshal(res)
		if err == nil {
			if limit := mainLoopResultCap(internalTCs[i]); limit > 0 && len(resJSON) > limit {
				resJSON = truncateToolResultJSON(resJSON, limit)
			}
		}
		eventJSON := resJSON
		if err != nil {
			// 只记一次：事件里同样塞不进 id（同一根因），客户端退回 FIFO 配对。
			log.Printf("[orch] tool result marshal error: %v", err)
			resJSON = []byte(fmt.Sprintf(`{"success":false,"error":"marshal failed: %s"}`, res.Error))
			eventJSON = resJSON
		} else if b, eventErr := json.Marshal(toolResultEvent{Result: *res, ToolCallID: nativeTCs[i].ID, Writes: res.Writes}); eventErr != nil {
			log.Printf("[orch] tool result event marshal error: %v", eventErr)
		} else {
			eventJSON = b
		}
		// 事件层带上 LLM tool_call id：客户端按 id 配对（tool_call 的到达顺序 ≠ 结果顺序）。
		// 落库/回灌 LLM 用 resJSON（不可信来源再包来源信封），不能把展示字段写进上下文。
		// 客户端展示用原始结果；LLM 上下文与落库用带来源信封的版本（不可信内容必须可追溯）。
		llmJSON := wrapUntrustedToolResult(internalTCs[i], res, resJSON)
		o.sendEvent(events, &llm.StreamEvent{Type: "tool_result", Content: string(eventJSON)})
		o.saveToolMsg(ctx, convID, userID, nativeTCs[i].ID, string(llmJSON), hidden)
		msgs = append(msgs, llm.Message{
			Role:       "tool",
			Content:    string(llmJSON),
			ToolCallID: nativeTCs[i].ID,
		})
	}
	return msgs
}

// toolResultEvent — tool_result SSE 事件的外壳：原样展开 tool.Result，额外带 tool_call_id。
// 只用于事件，不进 DB / 不进 LLM 上下文（见 collectToolResultsNative）。
type toolResultEvent struct {
	tool.Result
	ToolCallID string `json:"tool_call_id,omitempty"`
	// Writes 展示用副作用清单（task 专用）：Result.Writes 带 json:"-"，事件层显式展开，
	// 让客户端拿到文档/灵阅写的权威结果去出卡；LLM 与 DB 用的 resJSON 不含它。
	Writes []tool.WorkerWrite `json:"writes,omitempty"`
}

// —— 并发执行 ——

type toolExecResult struct {
	tc     tool.ToolCall
	result *tool.Result
}

// injectExcludeIDs 将 exclude_ids（已注入的记忆 ID）注入到 memory_search 工具的 args 中
func (o *Orchestrator) executeConcurrently(ctx context.Context, events chan<- *llm.StreamEvent, userID, convID, turnID string,
	registry *tool.Registry, toolCalls []tool.ToolCall, clientIdx map[string]bool, state *reactState,
	mode string, clientTools []tool.ClientToolInfo) []toolExecResult {

	limit := o.maxConcurrency
	if limit <= 0 {
		limit = len(toolCalls) // 不限制
	}
	if len(toolCalls) >= 2 {
		log.Printf("[orch] concurrent exec %d tools (limit=%d)", len(toolCalls), limit)
	}

	sem := make(chan struct{}, limit)
	var wg sync.WaitGroup
	results := make([]toolExecResult, len(toolCalls))

	var clientCallIdxs []int // 客户端工具下标，串行执行（见设计文档第五节）

	// 本批只要含不可信内容来源，就按 tainted 门控整批写操作：
	// 同轮并行时结果还没返回，但写调用已经生成——不能等结果回来才置位。
	batchTainted := state.tainted
	for i := range toolCalls {
		if untrustedContentSource(toolCalls[i]) {
			batchTainted = true
			break
		}
	}
	// task 的执行 taint 只看「本批之前」的 state + 非 task 的不可信来源；
	// content/browser 组是 task 自己要读的来源，不能反过来把 worker 的合法写拦断。
	taskTainted := state.tainted
	for i := range toolCalls {
		if toolCalls[i].Tool == "task" {
			continue
		}
		if untrustedContentSource(toolCalls[i]) {
			taskTainted = true
			break
		}
	}

	for i, tc := range toolCalls {
		if clientIdx[tc.Tool] {
			clientCallIdxs = append(clientCallIdxs, i)
			continue
		}
		registry.FillDisplay(&tc)
		tcJSON, _ := json.Marshal(tc)
		select {
		case events <- &llm.StreamEvent{Type: "tool_call", Content: string(tcJSON)}:
		default:
		}

		// 主循环执行级白名单：请求体收窄之外再兜一层，防止幻觉/旧历史调用 document/html/web 等重工具。
		if o.enforceMainLoopTools && !model.ModeRestrictsTools(mode) && !mainLoopAllowsServerTool(tc.Tool) {
			log.Printf("[orch] main-loop tool guard: %s.%s not allowed", tc.Tool, tc.Function)
			results[i] = toolExecResult{tc: tc, result: &tool.Result{Success: false, Error: fmt.Sprintf("主循环无权调用工具 '%s__%s'（重内容工具必须通过 task worker）", tc.Tool, tc.Function)}}
			continue
		}

		// tainted 时服务端持久化写先拦断，让模型先问用户（客户端工具另由确认条门控）。
		if batchTainted && isTaintedServerWrite(tc) {
			log.Printf("[orch] tainted write blocked: %s.%s", tc.Tool, tc.Function)
			results[i] = toolExecResult{tc: tc, result: &tool.Result{Success: false, Error: taintedWriteBlockedError(tc)}}
			continue
		}

		wg.Add(1)
		go func(idx int, call tool.ToolCall) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			var r *tool.Result
			func() {
				defer func() {
					if p := recover(); p != nil {
						log.Printf("[orch] tool exec panic: %s.%s panic=%v", call.Tool, call.Function, p)
						r = &tool.Result{Success: false, Error: fmt.Sprintf("工具执行异常: %v", p)}
					}
				}()
				// task 只继承「本批之前」的 taint：content/browser 组会在预扫里把 batchTainted 置位，
				// 但那是任务本身要读的来源，不能反过来把 worker 自己的合法写拦断。
				execTainted := batchTainted
				if call.Tool == "task" {
					execTainted = taskTainted
				}
				ec := &tool.ExecuteContext{Ctx: ctx, UserID: userID, ConvID: convID, TurnID: turnID, ToolCallID: call.ID, Mode: mode, Events: events, ClientTools: clientTools, UserImageIDs: state.userImageIDs, Tainted: execTainted}
				r = registry.ExecuteByName(ec, call.Tool, call.Function, call.Args)
			}()

			log.Printf("[orch] tool exec: %s.%s success=%v", call.Tool, call.Function, r.Success)
			results[idx] = toolExecResult{tc: call, result: r}
		}(i, tc)
	}

	for _, idx := range clientCallIdxs {
		tc := toolCalls[idx]
		if state.clientToolsUnavailable {
			// 本次 Run 内客户端已断连/超时，快速失败，避免每次调用都白等一个超时周期
			results[idx] = toolExecResult{tc: tc, result: &tool.Result{Success: false,
				Error: "客户端本地工具不可用（本轮对话中已发生断连或超时），已跳过 " + tc.Tool + "." + tc.Function + "。请不要再调用客户端本地工具，直接告知用户即可。"}}
			continue
		}
		// —— 计划模式拦截：plan 下仅放行服务端白名单内的客户端只读函数（fs.glob/grep/read）
		// 不依赖 IsReadOnly（浏览器把部分写操作也标成只读），执行在客户端，服务端在此拦断。
		if model.ModeRestrictsTools(mode) && !planAllowsClientTool(tc.Tool, tc.Function) {
			results[idx] = toolExecResult{tc: tc, result: &tool.Result{Success: false,
				Error: fmt.Sprintf("当前处于计划模式，本模式仅允许只读操作，禁止执行 %s.%s。请仅进行方案讨论；如需执行操作，请让用户退出计划模式。", tc.Tool, tc.Function)}}
			continue
		}
		if !model.ModeRestrictsTools(mode) && o.enforceMainLoopTools && !mainLoopAllowsClientToolFor(tc.Tool, tc.Function, o.subAgentOnlyClientTools) {
			log.Printf("[orch] main-loop client guard: %s.%s not allowed", tc.Tool, tc.Function)
			results[idx] = toolExecResult{tc: tc, result: &tool.Result{Success: false,
				Error: fmt.Sprintf("主循环无权调用客户端工具 '%s__%s'（写操作/浏览器必须通过 task worker）", tc.Tool, tc.Function)}}
			continue
		}
		r, unavailable := o.executeClientTool(ctx, events, userID, convID, turnID, tc, mode, mainOwner(convID), batchTainted)
		if unavailable {
			state.clientToolsUnavailable = true
		}
		results[idx] = toolExecResult{tc: tc, result: r}
	}

	wg.Wait()
	return results
}

// executeClientTool 将工具调用经桥中转到客户端执行，阻塞等待 HTTP 回传。
// 第二个返回值表示客户端不可用（断连/超时），调用方据此对本次 Run 内后续客户端工具快速失败。
// 实现委托共享的 clientToolCaller（orchestrator / MiniReAct 共用，见 client_tools.go）。
func (o *Orchestrator) executeClientTool(ctx context.Context, events chan<- *llm.StreamEvent, userID, convID, turnID string, call tool.ToolCall, mode string, owner string, tainted bool) (*tool.Result, bool) {
	if o.clientBridge == nil {
		// 接线 bug：请求携带了 client_tools 却没有注入桥，炸在明处
		panic("[orch] clientBridge is nil but client tool call dispatched")
	}
	cc := &clientToolCaller{bridge: o.clientBridge, timeout: o.clientToolTimeout, activity: o.activity}
	return cc.Call(ctx,
		func(evt *llm.StreamEvent) bool {
			// 指令事件必须送达：阻塞发送 + 超时兜底。
			// chat 侧 orch.Run 用 context.Background()，客户端断连不会取消 ctx，
			// 断连后 events 无人消费会填满，靠 time.After 防止 goroutine 永久阻塞。
			select {
			case events <- evt:
				return true
			case <-time.After(5 * time.Second):
				return false
			case <-ctx.Done():
				return false
			}
		},
		func(evt *llm.StreamEvent) { o.sendEvent(events, evt) },
		userID, call, mode, owner, convID, turnID, tainted) // 标签归属：主循环 mainOwner(convID)，子任务 "subagent:<convID>"
}

// —— DB 保存 ——

// nativeToolCallsToInternal 将原生 function calling 的 ToolCall 转为内部 tool.ToolCall。
// 按 "__" 拆分函数名，得到 tool 名和 func 名。
func nativeToolCallsToInternal(tcs []llm.ToolCall) []tool.ToolCall {
	out := make([]tool.ToolCall, len(tcs))
	for i, tc := range tcs {
		toolName, funcName := splitToolFuncName(tc.Function.Name)
		out[i] = tool.ToolCall{
			ID:       tc.ID,
			Tool:     toolName,
			Function: funcName,
			Args:     json.RawMessage(tc.Function.Arguments),
		}
	}
	return out
}

// splitToolFuncName 按 "__" 拆分名称，返回 (toolName, funcName)。
func splitToolFuncName(name string) (string, string) {
	idx := strings.LastIndex(name, "__")
	if idx < 0 {
		return name, name
	}
	return name[:idx], name[idx+2:]
}
