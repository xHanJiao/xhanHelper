# 091 · 「更多」菜单里的管理员项对所有人可见（2026-12-08）

## 问题表现

右栏首页「更多」菜单里的**监控看板**与**诊断日志**，非管理员也能看到并点开：

- 监控看板：菜单项无条件显示；点开后 `/admin` 页面和 `/api/admin/*` 由后端 `AdminOnly`
  中间件拦截，非管理员会看到 403 或空白页。
- 诊断日志：纯客户端 sheet（`LogDiagnosticView`），没有任何角色校验；设置页里也有一个入口。
- 帮助改版期间确认：帮助只面向非管理员，监控看板与诊断日志不再写进帮助内容；但菜单项本身
  仍然是可见的（本 bug 的范围）。

## 根因

- 后端有角色：`/api/admin/*` 经过 `AdminOnly`；登录/注册响应带 `is_admin`。
- Web 前端有角色：auth store 保存 `isAdmin`，`/admin` 路由有 admin 校验。
- **Swift 客户端没有角色**：`AuthResponse` 只解析 `token` / `user_id`，`DeviceManager` 不保存
  `isAdmin`；`HomeMoreMenu` 因此无条件渲染「监控看板」。
- 诊断日志入口（`SidebarHomeView` 的更多菜单、`SettingsView` 的「浏览」分组）同样没有角色判断。

## 最终方案（待做）

1. `AuthResponse` 解析 `is_admin`；`DeviceManager` 保存/恢复，刷新接口补返回（或从登录响应持久化）。
2. `HomeMoreMenu` 与 `SettingsView` 按 `isAdmin` 隐藏「监控看板」「诊断日志」。
3. 诊断日志若包含敏感信息，再加服务端权限或客户端二次校验（先确认日志内容边界）。

## 验证（待做）

- 非管理员登录：更多菜单与设置页都看不到两项。
- 管理员登录：两项可见；监控看板可打开。
- 客户端的 admin 判定只在 UI 隐藏，不替代后端 `/api/admin/*` 的 `AdminOnly`。

## 回归 / 复发防线

- 新增管理员专属入口时，Swift 侧必须走同一个 `isAdmin` 判定；不能只靠后端 403。
- 帮助内容是静态的，不按角色过滤；帮助只写非管理员会用到的功能。
