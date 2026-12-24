# Worker 父上下文取消时子会话结果未落库

> 2026-12-24 · 线上数据复盘（2026-12-23 dump）发现 · 状态：待修复

## 问题表现

主会话请求被用户中断/取消（如停止当前轮、发送新消息）后，worker 子会话的 `sub_agent_result` 为空，主会话也没有对应 task tool 结果：

- `4c831c76`（2026-12-23 10:06:20 创建，10:07:32 LLM 调用 `cancel`）：子会话 `extra` 无 `sub_agent_result`，无 `<worker_result>`，主会话无 tool 消息。
- `d21c3c0e`（2026-12-20 04:38:20 创建，04:38:26 cost `cancel`）：同上。

影响：中断后子会话没有终态，无法区分“从未完成/被取消”，污染后续运行统计与续跑判断；不影响主流程继续对话。

## 根因

`server/internal/agent/subagent.go` 中 `RunSubAgent` 的结果写回 defer 使用父请求的 `ctx`：

```go
if uerr := o.subConvRepo.UpdateExtraField(ctx, subConv.ID, func(extra *model.ConversationExtra) {
    extra.SubAgentResult = &model.SubAgentResult{State: endState, Error: errMsg, EndedAt: time.Now()}
}); uerr != nil {
    log.Printf("[worker] persist result state error (conv=%s): %v", subConv.ID[:8], uerr)
}
```

父 `ctx` 取消后 `UpdateExtraField(ctx, ...)` 直接失败（`context canceled`），只留下一条日志，子会话结果丢失。超时场景（`subCtx` 超时、父 `ctx` 仍有效）不受影响，因此线上只在取消样本出现。

## 修复方案

- 结果写回改用 `context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)`：脱离父取消但仍带 5s 写库上限，失败照常 `log.Printf` 记录（错误只打一次）。
- 回归测试：
  1. 模拟父 `ctx` 在 worker `ChatSync` 期间被取消（自定义 LLM client 调用 cancel 后返回 `ctx.Err()`）；`RunSubAgent` 返回失败（`state=failed`、error 含 `context canceled`）。
  2. 用新的 `context.Background()` 读取子会话 `extra`：`SubAgentResult != nil`、`State == "failed"`、`Error` 含 `context canceled`、`EndedAt` 非零。
  3. 既有超时兜底测试（`TestRunSubAgent_TimeoutSalvagesPartial`）继续通过。
