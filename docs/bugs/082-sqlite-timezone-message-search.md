# 082 · SQLite 时区比较导致时间检索错窗（CI 从上线起全红）

## 问题表现

- GitHub Actions backend job 的 `go test ./...` 在 Ubuntu（TZ=UTC）下稳定失败：
  `TestSearchByTime_AbsoluteTime: should not include message from 24h ago`。
- 本机（东八区）一直绿，所以 pre-push 与 `--ship` 都没拦住；CI 的 5 次运行全部红在同一个步骤。
- 产品面：本地版跑在非东八区的 Mac 上时，`message_search` / `note` / `get_summary`
  的绝对时间范围会整体偏移（本地 SQLite）。

## 根因

- SQLite 把 `time.Time` 序列化成带时区偏移的字符串，范围查询按字符串比较。
- `parseTimeString` 把用户输入解析成 `config.BJ`（+08:00），而消息 / 笔记 / 摘要的
  `CreatedAt` 写入用的是 `time.Now()`（进程本地时区）。CI 的 Local=UTC，边界字符串比
  写入大 8 小时，窗口整体右移，24 小时前的消息落进 [50h, 30h] 的区间。
- MySQL 用 DATETIME 比较不受影响；本地 SQLite 且进程时区=东八时也不显现。

## 修复

- `internal/tool/search_helpers.go::parseTimeString` 统一返回 `t.In(time.Local)`，与写入侧
  对齐；`message_search`（搜索 / 计数 / 游标）、`note`（搜索 / 游标）、`get_summary`
  共用此解析器，一处修复全生效。
- `make ci` 的 test 加 `TZ=UTC`，本地门与 GitHub Actions 对齐；
  `TestParseTimeString` 增加 `Location()==time.Local` 断言钉住这个约定。
- 回归：`TZ=UTC go test ./...`；推分支后 GitHub CI 验证。

## 验证

- 修复前：`TZ=UTC go test ./...` 只有 `TestSearchByTime_AbsoluteTime` 失败。
- 修复后：`TZ=UTC go test ./...` 全绿，CI backend job 绿。

## 影响文件

- `server/internal/tool/search_helpers.go`
- `server/internal/tool/search_helpers_test.go`
- `server/Makefile`
