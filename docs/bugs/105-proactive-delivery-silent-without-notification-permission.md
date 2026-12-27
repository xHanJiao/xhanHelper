# 主动任务投递在通知权限被拒时完全静默

> 2026-12-26 · 发现于测试环境（dev）验证主动任务投递时

## 问题表现

手动触发主动任务 / 定时任务成功并生成了 `ProactiveDelivery`（DB 中 `state=pending`），客户端也持续轮询 `/api/proactive/pending-deliveries` 返回 200，但用户界面没有任何通知、卡片或待查看入口；投递只能在 7 天后静默过期。

客户端日志（`logs-dev/current.log`）：
`[Proactive] notification permission denied; pending kept for overview`

## 根因

- `NotificationManager.syncProactiveDeliveries` 只在首次需要通知时调用 `requestAuthorization()`；通知权限一旦被拒（或系统权限框中点拒绝），后续每轮直接 `guard granted else { log; return }`，只写本地日志。
- 首版设计里「待查看入口」只有概念（`docs/design/proactive/tech-design.md` D5），实际没有 UI；通知是唯一出口。
- 两个 opt-in 入口（设置页「主动发现」开关、聊天里确认创建/修改主动任务）都不预先检查或请求通知权限，用户不知道权限缺失。Debug 版与正式版 bundle id 不同（`xhanHelper dev` vs `xhanHelper`），权限也不共享。

## 最终方案

- 新增 `ProactivePendingCenter`：`ProactiveClientService.tick()` 每轮把 `pending-deliveries` 发布为客户端状态；`NotificationManager` 暴露 `proactiveAuthState`（重试/刷新）。
- 应用内通知：主窗口整窗顶部水平居中的通用通知卡（`InAppNoticeCenter` / `InAppNoticeDeck`）；一个投递/任务一张淡蓝霜面卡（标题用 `delivery.title`，为空则隐藏；正文摘要脱敏最多 3 行）；多条纵向叠卡（1 条单卡、2 条前卡+1 层卡背、≥3 条最多 3 层，点底部卡背条展开全部），15 秒自动收起（每进程每个投递只弹一次，重启可再弹），自动收起/关闭不标记 `opened`；展开后暂停自动消失、8 秒无操作自动收回叠卡并重新计时。通知权限被拒时卡底右对齐显示「系统通知未开启，去系统设置」（白底胶囊按钮，点击记录日志并深链系统设置，失败逐级兜底）。
- 右栏首页问候行首位：有 pending 时把原本的「备忘 N」替换为「待查看 N」（同排同字号，不新增悬浮胶囊）；点击不跳会话，而是用当前 pending 重新弹出并展开卡片列表；无 pending 自动回退「备忘」入口。点卡片正文才走 `ProactiveTapCoordinator` → `POST /api/proactive/deliveries/open` 链路（与系统通知点击共用）。
- 手动关闭卡片 X = 持久 dismiss：`InAppNotice.dismiss(id:)` 触发 `onManualDismiss` → 本地立刻从待查看计数/卡片移除并调 `POST /api/proactive/deliveries/dismiss`（服务端 `pending` → `dismissed`，幂等、仅本人、不动 opened/expired）；自动收起/自动回收不触发。失败记日志，下一轮 poll 对齐。
- 2026-12-27 首页统计行去掉「图片 N」，仅保留待查看/备忘 + 本月支出。
- 打开待查看会话前若右栏处于 PiP 最大化（中栏隐藏），先 `autoExitPip` 退出，避免点击后只见卡片消失、看不到会话。
- 系统通知在前台且有可见窗口时抑制 banner，避免与 App 内通知卡双重提醒；后台仍走系统通知。
- 设置页「主动发现」增加「系统通知」状态行：`已开启` / `未开启（去系统设置）` / 未决定（`开启通知`）；拒绝时开启开关下常驻橙色说明，仍允许开启（策略 A）。请求权限时机：打开主动发现开关、确认创建/修改主动任务、首次有结果需要通知时；UI 测试实例跳过系统权限框。
- 服务端无改动；不新增表/接口。

## 验证边界

- `swift test` 覆盖 `ProactiveInAppCardPlanner` 与新展示字段；macOS / iOS `swiftc -typecheck` 通过。
- 真实系统通知权限、前台/后台切换与点击跳转需真机（Xcode 构建）验证；UI 套件未在本 worktree 跑。
