# Worker thinking 模式强制收敛轮缺少 reasoning_content 导致 400

> 2026-12-24 · 线上数据复盘（2026-12-23 dump）发现 · 状态：待修复

## 问题表现

worker 在 thinking 模式下跑满 `max_iterations - 1` 轮工具调用、进入强制收敛轮时，LLM 请求立即返回 400：

```
The `reasoning_content` in the thinking mode must be passed back to the API.
```

线上数据：

- 2026-12-23：6 次 failed 实际运行全部为强制收敛轮快速失败（`80aade0a`、`1f642210`、`5ecebaa3`、`fe17b020` 保留错误文本；`d658aff9`/`badca4ac` 首次运行同签名，后因续跑成功覆盖了 `sub_agent_result`）。每例都是 19 次 LLM 调用成功 + 第 20 次 <150ms error。
- 12-20 16 次、12-21 4 次、12-22 1 次，全部发生在 12-20 `low thinking` 上线后、强制收敛轮处。
- 任务只要触及轮次上限就必然失败，无法收敛出结果；`worker_result state="failed"`，部分成果只能靠人工/主循环续跑。

## 根因

`server/internal/agent/mini_react.go`：

1. 正常轮把 assistant 响应加入内存历史时（`:248`）没有携带 `ReasoningContent`：
   `msgs = append(msgs, llm.Message{Role: "assistant", Content: resp.Content, ToolCalls: resp.ToolCalls})`
   —— 与续跑从 DB 加载历史（含 `reasoning_content`）不一致。
2. 强制收敛轮（`:268`）追加一条无 `reasoning_content` 的 assistant 消息：
   `msgs = append(msgs, llm.Message{Role: "assistant", Content: m.finalRoundPrompt})`
   thinking 模式下发送该请求即 400。

## 同源路径（2026-12-24 评审补充）

评审发现主循环也有两条会构造“无 reasoning 的 assistant 历史”的路径，deep mode（自动 `Thinking=true`）下同样会 400：

- `server/internal/agent/orchestrator_react.go` `runFinalRound` 追加 `llm.Message{Role:"assistant", Content: finalRoundPrompt}`；改为 `Role: "user"`。
- `server/internal/agent/orchestrator_verify.go` verify 不通过重试时追加 `llm.Message{Role:"assistant", Content: msg.Content}` 未带 `ReasoningContent` / `EncryptedContent`；补齐两字段回传。
- `server/internal/agent/mini_react.go` 内存历史与 `MsgSink.SaveAssistantMsg`（工具轮 / 收敛轮）同步保留 `EncryptedContent`，覆盖方舟/doubao 思考模型要求回传 `encrypted_content` 的路径。

## 修复方案

- `:248` 追加 assistant 消息时保留 `ReasoningContent: resp.ReasoningContent`。
- 强制收敛提示改为 `role: "user"` 追加（与重试路径的 `[系统] 强制收敛轮禁止...` 一致），不再构造无 reasoning 的 assistant 消息；tools 字节保持不变，不破坏前缀缓存。
- 主循环收尾轮同样改 `role: "user"`；verify 重试注入的 assistant 草稿保留 `ReasoningContent` / `EncryptedContent`。
- 回归测试：
  1. 在 test LLM 客户端里模拟 DeepSeek 规则：`Thinking=true` 时请求中任何 assistant 消息缺 `reasoning_content` 就返回 400。
  2. 新建运行 `MaxIterations=3`：2 轮 tool_call + 1 轮强制收敛 → 请求全部通过、收敛成功；断言第二轮请求中的 assistant tool_calls 消息带 `reasoning_content`，第三轮最终收敛消息为 `user` 且 tools JSON 字节与上一轮一致。
  3. 强制收敛轮返回 tool_calls 触发 retry 的路径同样通过（thinking 开启，历史合法）。
  4. 续跑路径（`InitialMessages` 含带 `reasoning_content` 的 assistant 历史）跑到强制收敛轮通过。
  5. 主循环 deep mode 收尾轮：请求 `Thinking=true`，所有 assistant 历史带 reasoning，末尾收尾指令为 user。
  6. 主循环 verify 不通过重试：注入草稿保留 `ReasoningContent`/`EncryptedContent`，下一轮 deep mode 请求合法。
