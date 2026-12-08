package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"time"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/tool"
)

// exposeToolsDefinition 返回唯一常驻工具 expose_tools 的完整定义（供请求体 tools 字段）。
// 优先取注册表中的函数定义；未注册（测试/降级场景）回退内置定义，避免 schema 文案重复维护。
func (o *Orchestrator) exposeToolsDefinition() llm.ToolDefinition {
	t := o.registry.Get("expose_tools")
	if t == nil {
		fallback := tool.NewExposeToolsTool()
		fns := fallback.Functions()
		funcs := make([]llm.FuncDef, len(fns))
		for i, f := range fns {
			funcs[i] = llm.FuncDef{Name: f.Name, Description: f.Description, Parameters: f.Parameters}
		}
		return llm.ToolDefinition{Name: fallback.Name(), Description: fallback.Description(), Functions: funcs}
	}
	fns := t.Functions()
	funcs := make([]llm.FuncDef, len(fns))
	for i, f := range fns {
		funcs[i] = llm.FuncDef{Name: f.Name, Description: f.Description, Parameters: f.Parameters}
	}
	return llm.ToolDefinition{Name: t.Name(), Description: t.Description(), Functions: funcs}
}

// exposedFuncTools 从扁平暴露集（"组名.函数名"）推导去重后的组名集合（供 GetLLMToolsFiltered 使用）。
func exposedFuncTools(exposed []string) []string {
	seen := make(map[string]bool, len(exposed))
	names := make([]string, 0, len(exposed))
	for _, e := range exposed {
		name := e
		if i := strings.IndexByte(e, '.'); i >= 0 {
			name = e[:i]
		}
		if !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	return names
}

// filterExposedFuncDefs 按函数级暴露集过滤工具定义：每个 def 只保留 "组名.函数名" 在 exposed 中的
// FuncDef；过滤后无函数的 def 丢弃。exposed 为空时返回 nil。
func filterExposedFuncDefs(defs []llm.ToolDefinition, exposed []string) []llm.ToolDefinition {
	if len(exposed) == 0 {
		return nil
	}
	keep := make(map[string]bool, len(exposed))
	for _, e := range exposed {
		keep[e] = true
	}
	out := make([]llm.ToolDefinition, 0, len(defs))
	for _, d := range defs {
		kept := make([]llm.FuncDef, 0, len(d.Functions))
		for _, fn := range d.Functions {
			if keep[d.Name+"."+fn.Name] {
				kept = append(kept, fn)
			}
		}
		if len(kept) > 0 {
			d.Functions = kept
			out = append(out, d)
		}
	}
	return out
}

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
		eventJSON := resJSON
		if err != nil {
			// 只记一次：事件里同样塞不进 id（同一根因），客户端退回 FIFO 配对。
			log.Printf("[orch] tool result marshal error: %v", err)
			resJSON = []byte(fmt.Sprintf(`{"success":false,"error":"marshal failed: %s"}`, res.Error))
			eventJSON = resJSON
		} else if b, eventErr := json.Marshal(toolResultEvent{Result: *res, ToolCallID: nativeTCs[i].ID}); eventErr != nil {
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
}

// —— 并发执行 ——

type toolExecResult struct {
	tc     tool.ToolCall
	result *tool.Result
}

// makeExposeFn 构造 expose_tools 的回调：组级校验（存在/未隐藏/未排除/非 expose_tools 自身，
// 客户端工具组按上报的 server_name 识别）+ 函数级校验（函数名存在于该组 Functions()），
// 合法函数写入 state.exposedTools（并发安全）。
// 组级失败以组名入 Rejected，函数级失败以 "组名.函数名" 入 Rejected。返回结果含可用组全集，供 LLM 纠正。
func (o *Orchestrator) makeExposeFn(state *reactState, clientGroups map[string]map[string]bool) func(specs []tool.ExposeSpec) *tool.ExposeResult {
	excludes := o.runExcludes(state)
	excluded := make(map[string]bool, len(excludes))
	for _, n := range excludes {
		excluded[n] = true
	}
	// 已隐藏/本轮排除的组不进 available：否则模型看到一个「可启用」却永远被拒的组，白费一轮。
	available := make([]string, 0, len(o.registry.VisibleToolNames())+len(clientGroups))
	for _, n := range o.registry.VisibleToolNames() {
		if !excluded[n] {
			available = append(available, n)
		}
	}
	for g := range clientGroups {
		if !excluded[g] {
			available = append(available, g)
		}
	}
	sort.Strings(available)
	return func(specs []tool.ExposeSpec) *tool.ExposeResult {
		res := &tool.ExposeResult{Enabled: []string{}, Rejected: []string{}, Available: available}
		state.expMutex.Lock()
		defer state.expMutex.Unlock()
		for _, spec := range specs {
			g := spec.Tool
			switch {
			case g == "expose_tools":
				res.Rejected = append(res.Rejected, g)
			case excluded[g]:
				res.Rejected = append(res.Rejected, g)
			case o.registry.Has(g) && !o.registry.IsHidden(g):
				o.exposeServerGroup(res, state, spec, g)
			case clientGroups[g] != nil:
				for _, fn := range spec.Functions {
					key := g + "." + fn
					if !clientGroups[g][fn] {
						res.Rejected = append(res.Rejected, key)
						continue
					}
					state.exposedTools[key] = true
					res.Enabled = append(res.Enabled, key)
				}
			default:
				res.Rejected = append(res.Rejected, g)
			}
		}
		return res
	}
}

// exposeServerGroup 校验并暴露一个服务端注册表工具组的函数。
func (o *Orchestrator) exposeServerGroup(res *tool.ExposeResult, state *reactState, spec tool.ExposeSpec, g string) {
	defined := make(map[string]bool)
	for _, f := range o.registry.Get(g).Functions() {
		defined[f.Name] = true
	}
	for _, fn := range spec.Functions {
		key := g + "." + fn
		if !defined[fn] {
			res.Rejected = append(res.Rejected, key)
			continue
		}
		state.exposedTools[key] = true
		res.Enabled = append(res.Enabled, key)
	}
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

	clientGroups := clientToolGroupMap(filterSubAgentOnlyClientToolInfos(clientTools, o.subAgentOnlyClientTools))

	// 本批只要含不可信内容来源，就按 tainted 门控整批写操作：
	// 同轮并行时结果还没返回，但写调用已经生成——不能等结果回来才置位。
	batchTainted := state.tainted
	for i := range toolCalls {
		if untrustedContentSource(toolCalls[i]) {
			batchTainted = true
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
				ec := &tool.ExecuteContext{Ctx: ctx, UserID: userID, ConvID: convID, TurnID: turnID, ToolCallID: call.ID, Mode: mode, Events: events, ClientTools: clientTools, Expose: o.makeExposeFn(state, clientGroups), UserImageIDs: state.userImageIDs, Tainted: batchTainted}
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
