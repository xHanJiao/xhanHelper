# 083 · SQLite 聚合时间列扫描失败（StatsByType / GetUserStats）

## 问题表现

本地版（SQLite）调用以下两个查询时返回错误，MySQL 正常：

- `service.DelayedTaskRepo.StatsByType`：
  `Scan error on column index 2, name "next_at": unsupported Scan, storing driver.Value type string into type *time.Time`
- `service.UserRepo.GetUserStats`：
  `MAX(created_at) AS last_at` 同样扫不进 `*time.Time`。

影响：HookStatus 看板的延迟队列统计、admin 用户列表的活跃度统计在本地版拿不到数据
（调用方降级为 0/空，不崩，但数字是错的）。

## 根因

SQLite 的 `MIN()` / `MAX()` 对 DATETIME 列返回 **TEXT**，MySQL 返回 **DATETIME**。
GORM 的 `Scan` 按目标字段类型 `time.Time` 取值，SQLite 驱动无法把 TEXT 直接扫进去，
于是整条查询报错。

## 最终方案（待做，不属 2026-12-04 覆盖率轮）

在 repo 层做方言无关的处理，例如聚合列先按 `sql.NullString` 接住再解析，
或改用 `MIN(datetime(process_at))` 并显式解析；补一条 SQLite 下的回归测试。
在那之前，测试里的 `t.Skipf` 引用本文，不把失败写成「预期行为」。

## 发现方式

2026-12-04 补 `internal/service` 覆盖率时，用内存 SQLite 跑到这两个查询；
MySQL 路径不受影响。
