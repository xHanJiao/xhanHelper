# 084 · DeepSeek 流式首字节假死，客户端空等 60s+

## 问题表现

2026-12-05 07:55，macOS Debug（dev，:8080）聊天里发「我是说生成这张图的提示词」后，
界面一直显示省略号（正在回复），约 67 秒后才弹「服务出错：AI 服务暂时不可用，请重试」。
用户感受是「卡死」。

服务端日志（`server/logs/dev-2026-12-05.log`）：

```
07:55:17  [orch] run start: model=deepseek-flash, msgs=8
07:55:17  [deepseek-flash] stream request: msgs=10 tools=2 temp=1.0 max_tok=30000
07:55:57  [chat] client disconnected, keep running: conv=0fed6efd-d3fc-4274-ad0e-7c49b513a723
07:55:57  GET /api/chat/stream ... turn=dnccrg1ojomw&from=1   (62ms, 无数据)
07:56:12  GET /api/chat/stream ... turn=dnccrg1ojomw&from=1   (14.8s, 无数据)
07:56:24  [orch] round 1 LLM error: stream request:
          Post "https://api.deepseek.com/chat/completions":
          read tcp 192.168.31.15:63598->111.12.215.79:443: read: operation timed out
07:56:24  POST /api/chat 200 duration=67s
```

客户端在 07:55:57 的断线是切前后台（日志里有 `client.focus.gained`）导致的正常断开，
续传接口本身工作正常，最终 `error` 事件通过续传连接送达并结束了流式状态。
问题只在于：**从发出请求到报错的 67 秒里，模型侧一个字节都没回，用户没有任何进度反馈。**

## 根因

- `llm.baseClient` 的 `http.Client.Timeout` 是总超时（Flash 120s / Pro 600s），
  只保证「最终会失败」，不保证「首字节及时」。
- 这次是上游 TCP 连接假死，操作系统先报 `read: operation timed out`（约 67s），
  比 Go 的 120s 总超时更早。DeepSeek 服务本身在事后探测正常（TCP 30ms、TLS 200）。
- 服务端在等待期间只发 SSE 心跳（`ping` 注释行），客户端只能显示「正在回复」，
  无法区分「模型在长时间思考」和「连接已经假死」。
- 当前没有首字节超时，也没有「零输出失败后重试」的逻辑。

## 影响

- 单轮最多空等 60–120 秒；用户容易手动点停止或重复发送。
- 只有 Flash 日常对话受影响最明显；Pro（思考模式）本来就允许较长首字节，不能简单套同一阈值。
- 不是死锁，也不是 SSE 续传 bug：断线重连、错误下发、`finishStreaming` 都正常。

## 修复方案（待做）

优先级从高到低：

1. **首字节超时 + 一次重试**（治本）
   - 在 `internal/llm/deepseek.go` 的 `readSSEStream` / `callStreamAPI` 增加
     「首个 `text_delta` / `reasoning` / `tool_call` 到达前最多等 N 秒」的定时器；
     超时则取消本次请求。
   - 仅当**零输出**时重试一次，避免重复输出和重复计费；已有 token 后绝不重试。
   - Flash 建议 20–30s；Pro 保持更长或不启用，按模型区分（配置项）。
   - 注意 `http.Client.Timeout` 是总超时，不能直接拿来当首字节超时；
     `Transport.ResponseHeaderTimeout` 也不覆盖响应体首字节。

2. **等待提示**（治标，改动小）
   - 等待超过 15s 时由服务端发一条 `status` 事件（如「模型响应较慢，仍在等待」），
     客户端已有 `status` 渲染，不改协议。

3. **客户端明确提示**
   - 续传中长时间无事件时，把省略号换成「仍在等待模型响应…」，避免看起来像卡死。

验收口径：

- 用「接受连接但永不写响应体」的 httptest 服务复现，确认首字节超时在 N 秒内触发；
- 零输出失败只重试一次，且第二次成功时只产生一份输出；
- 已经收到任意 token 后断流，不重试，按现有 `error` 路径结束；
- 正常慢响应（例如 Pro 思考 30s+）不被误杀。

## 发现方式

2026-12-05 用户在 macOS Debug 聊天中反馈「卡死」；对照服务端日志与客户端
`~/Library/Caches/com.xhan.xhanHelper/logs-dev/current.log` 定位为上游读超时。
当时会话 `0fed6efd-d3fc-4274-ad0e-7c49b513a723`，用户 `49a9ea63-11a5-4e63-a86d-f46741c79bc6`。
未改代码，仅记录。
