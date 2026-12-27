# 主动任务投递会话显示「暂无消息」的空会话

> 2026-12-26 · 发现于测试环境点击「待查看」打开主动任务结果会话时

## 问题表现

点击待查看后创建了会话（标题「主动任务」/ 服务端会话名「主动任务结果（2 条）」），服务端 `POST /api/proactive/deliveries/open` 200、`messages-v2` 200、DB 里也确有一条 assistant 消息，但客户端显示「暂无消息」的空会话。

## 根因

`MessageRepo.ListByConversationCursorByRounds`（`messages-v2` 轮级分页）只以 `role='user'` 消息作为轮锚点：
- `listRoundsNoCursor` 找不到 user 消息时直接返回空 `CursorResult`；
- 即使后来用户第一次回复，范围查询从最旧 user 消息时间开始，也会漏掉它前面的 assistant 开场消息（主动任务投递会话首条就是 assistant）。

## 最终方案

`server/internal/service/message_repo.go`：
- 无 user 消息的会话：`listRoundsNoCursor` / `listRoundsWithCursor` 改走 `loadLatestMessagesBefore`，按消息时间返回正常非 tool 消息并正确设置游标 / has_more；
- 最早已选轮为首轮（或 cursor 前无 user）时，范围从会话起点（`from=nil`）拉取，保留首条 user 之前的 assistant 开场消息；
- 新增 `existsMessageBefore/After` 给无 user 分支判定 has_more。
- 不改变普通含 user 会话的分页结果；新增三条 `message_repo_test.go` 回归测试（纯 assistant、assistant 开场+首轮、assistant 开场跨页）。
