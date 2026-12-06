# 可观测性 / Monitor 模块设计

> 2026-05-14 | 更新 2026-12-05（LLM 统计迁往成本中心）

## 概述

为管理员提供 `/api/admin/health` 端点 + Web 管理页面，暴露服务运行状态、工具/管线耗时、向量存储规模、内存占用与队列状态。

核心原则：

- 调用方侵入 ≤ 2 行
- 所有逻辑收在 `internal/monitor/`，不散落各处
- 不持久化，重启归零（个人助手场景够用）
- 单端点 `/api/admin/health` 全量返回
- Snapshot 函数签名为 `func() any`
- **LLM 调用次数 / token / 成本 / 耗时 / 失败率不在这里统计**，统一由 `llmcost` + `llm_cost_details` 提供，页面见 `docs/design/monitor-v2/design.md`

## 目录结构

```
internal/monitor/
├── monitor.go       ← 主体：Counter + LatencyTimer + Gauge + Snapshot 注册表
├── handler.go       ← HTTP handler: GET /api/admin/health
└── middleware.go    ← 管理员鉴权
```

## 指标清单

### 计数器（Counter）

| 指标 | Labels | 上报点 |
|------|--------|--------|
| `tool_calls` | tool, function, success | LoggingWrapper |
| `panic_counts` | location | util.PanicHandler |

### 耗时（LatencyTimer — 样本 + P99/P50/avg）

| 指标 | Labels | 上报点 |
|------|--------|--------|
| `pipeline_latency` | step | pipeline.Run |
| `tool_latency` | tool, function | LoggingWrapper |
| `embedding_latency` | — | embedder.Embed |
| `request_latency` | — | orchestrator run loop |

### 快照（Gauge / 实时计算）

| 指标 | 来源 |
|------|------|
| `sse_connections` | chat handler |
| uptime_seconds | 进程启动时间 |
| goroutines | `runtime.NumGoroutine()` |
| heap_alloc_mb | `runtime.ReadMemStats()` |
| os_rss_mb | OS 级 RSS（Linux 读 `/proc/self/status`，macOS 返回 -1） |
| vector_store | vectorStore.Stats() |
| active_conversations | convRepo.CountActive(ctx, 1h)；查询失败返回 `null` |
| debug_json_queue | debug JSON 队列 Stats |
| llm_cost_queue | llmcost.DBRecorder.Stats()（queued / dropped / written / failed） |
| local_backup | backup.Service.Stats() |

## 核心设计

### LatencyTimer — 样本存储

```go
type LatencySample struct {
    Timestamp time.Time
    Ms        int64
}

type LatencyTimer struct {
    samples  []LatencySample  // 环形缓冲
    maxAge   time.Duration    // 默认 7 天
    mu       sync.RWMutex
}

func (t *LatencyTimer) Record(ms int64)
func (t *LatencyTimer) Stats() map[string]interface{}
```

- 驱逐：`Record` 时自动丢弃超过 `maxAge` 的样本
- 内存监控：`Stats()` 同时返回样本估算字节数

### 侵入点

**工具耗时**（LoggingWrapper，复用已有 elapsed）：

```go
monitor.IncToolCallWithLatency(w.Name(), funcName, !result.Success, int64(elapsed))
```

**Embedding 耗时**（embedder.Embed 内 2 行）：

```go
start := time.Now()
// ... embedding call ...
monitor.RecordEmbedding(time.Since(start).Milliseconds())
```

**请求端到端耗时**（orchestrator run loop，1 行 defer）：

```go
defer func() { monitor.RecordRequestLatency(time.Since(loopStart).Milliseconds()) }()
```

### API 响应格式（节选）

```json
{
  "uptime_seconds": 531000,
  "goroutines": 142,
  "memory": {"heap_alloc_mb": 86.4, "os_rss_mb": -1},
  "counters": {
    "sse_connections": 3,
    "tool_calls": {"document": {"list": {"calls": 342, "errors": 4}}},
    "panic_counts": {}
  },
  "latency": {
    "pipeline": {"autoRoute": {"avg_ms": 1520, "p50_ms": 1400, "p99_ms": 3000, "count": 156, "recent": []}},
    "tool": {"document": {"list": {"avg_ms": 120, "p50_ms": 100, "p99_ms": 280, "count": 342, "recent": []}}},
    "embedding": {"avg_ms": 186, "p50_ms": 160, "p99_ms": 420, "count": 100, "recent": []},
    "request": {"avg_ms": 3200, "p50_ms": 2800, "p99_ms": 8400, "count": 100, "recent": []}
  },
  "snapshots": {
    "active_conversations": 12,
    "vector_store": {"total_entries": 12480, "by_type": {"memory": 6200}, "estimated_bytes": 90177536},
    "llm_cost_queue": {"queued": 0, "dropped": 0, "written": 12480, "failed": 0},
    "local_backup": {"runs": 12, "last_run": "2026-12-04T03:00:00+08:00", "last_err": ""}
  }
}
```

## 前端管理页面

页面结构与四个 Tab 的最终形态见 `docs/design/monitor-v2/design.md` 与 `mockup.html`。本模块只负责：

- 概览健康条：运行时间 / goroutines / 堆内存 / 活跃会话 / SSE / Panic
- 延迟趋势：请求端到端 + Embedding
- 工具调用 Top 5 与工具耗时
- 向量存储 / 调试与写入队列

LLM 场景表、成本明细、耗时与失败率全部由成本中心提供。

## 配置

样本保留时长固定为 7 天（`defaultSampleMaxAge`），暂不提供配置项。

## 不确定的项

- **OS RSS 跨平台**：macOS 没有 `/proc/self/status`，返回值填 `-1`。
- **持久化**：现阶段不做。Counter + LatencyTimer 全内存，重启归零。

## 后续变更

- **2026-12-05**：LLM 调用计数 / 延迟 / token 从 monitor 移除，统一归 `llmcost`；删除 `llm_wrapper.go` / `MonitoredLLMClient`，`/api/admin/health` 不再返回 `counters.llm_calls`、`counters.llm_tokens`、`latency.llm`。新增 `snapshots.llm_cost_queue`，`active_conversations` 查询失败改为 `null`。影响文件：`internal/monitor/*`、`internal/app/init_llm.go`、`internal/agent/orchestrator.go`、`cmd/xhan-helper/main.go`。
