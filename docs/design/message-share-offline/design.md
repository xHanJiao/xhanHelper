# 消息分享下线与分享链接 30 天过期

估算（开工）：4 面 / 0 缝 / 1 次真机往返 / 0 个待拍决定 · ~1.5–3h
估算（定稿）：4 面 / 0 缝 / 1 次真机往返 / 0 个待拍决定 · ~1.5–3h

## 做什么

1. **消息分享暂下线**（保留表与历史数据，后续可恢复）：
   - 后端删创建路由 `POST /api/conversations/:id/share-messages`、公开路由 `GET /api/share/messages/:token`，删 `MessageShareHandler` / `MessageShareRepo` 与 router / repos 接线；更新 `routes.golden`。
   - Web 删「分享…」菜单、分享选择态（`SelectionActionBar.vue`、ChatView 中 selection mode 状态/provide、MessageBubble 中选中/分享逻辑）与公开消息分享页的拉取逻辑；保留 `/s/messages/:token` 公开路由，改为「消息分享已下线」提示页（避免旧链接白屏）。
   - Swift 删用户消息右键/长按菜单的「分享」、分享选择态/底部条/二维码结果弹窗与 `ShareResultView`、`APIClient.createMessageShare`。
2. **文档分享 / 灵阅产物分享 token 30 天过期**：
   - `service.ShareTokenTTL = 30 * 24h`、`ShareTokenExpired(expiresAt, now)`（nil 或已到期均视为失效）。
   - 文档分享：`Create` 写入 `ExpiresAt = now + 30d`；`GetByToken` 过期返回 `ErrShareExpired`（controller 404「分享链接已过期」）；`GetByDocumentID` 过期按未分享（`gorm.ErrRecordNotFound`），GET 分享状态 404 后 Web 端 `ensureDocumentShareUrl` 会重新 POST 创建新 token；`Create` 事务删旧建新并重新计时。
   - 灵阅产物：`Artifact` 新增可空列 `ShareTokenExpiresAt`（AutoMigrate 自动加列，兼容 SQLite 老库）；`SetShareToken` 同时写过期时间，`ClearShareToken` 同时清空 token/过期时间；`GetByShareToken` 对过期或 `nil`（历史数据）返回 `gorm.ErrRecordNotFound`；`CreateArtifactShare` 用 `GetShareState` 判断：有效期内复用原 token（不续期、不作废旧链接），过期/无过期时间则生成新 token 并重计时。公开页与分享图随之 404。
   - 文案同步：Web 文档分享弹窗「链接长期有效」→「链接 30 天内有效，过期后可重新分享」；Web 灵阅分享与 Swift 文档/灵阅分享 toast 补「30 天内有效」。
3. 同步相关设计文档与 `.opencode/html/professional-gap-map/{summary.html,notes.md}`（保留 `认证与 token 生命周期` P1 评级，状态 `部分`→`已有`；`公开分享接口` 记录本次已修项，剩余缺口为错误日志明文打印分享 token）。

## 不做什么

- 不删 `message_shares` 表/历史数据；保留 `model.MessageShare`、`init_db` 的 AutoMigrate 注册与 `conversation_repo` 的级联/无痕清理。
- 不动 `/s/messages/:token` 的公开免认证属性，不做 301 跳转或后端兜底 JSON 路由。
- 不修「错误日志明文打印分享 token」等其它缺口；不做过期数据的定时物理清理（读路径按失效处理，重新分享/撤销时覆盖或清空）。
- 不改 `认证与 token 生命周期` 的 P1 评级；不提交、不推送、不部署。

## 关键文件

- 后端删除：`server/internal/controller/message_share.go`、`server/internal/service/message_share_repo.go`、`service/message_share_repo_test.go`
- 后端修改：`controller/router.go`、`appinit/router.go`、`app/init_repos.go`、`model/message_share.go`（注释）、`model/document_share.go`、`model/artifact.go`、`service/document_share_repo.go`、`service/artifact_repo.go`、`controller/document_share.go`、`controller/artifact.go`、`controller/testdata/routes.golden`、新增 `service/share_token.go`
- Web：`components/MessageBubble.vue`、删除 `components/SelectionActionBar.vue`、`views/ChatView.vue`、`views/SharedMessagesView.vue`、`views/{DocumentsView,DocumentReadView,ArtifactDetailView}.vue`
- Swift：`Shared/Views/MessageListView.swift`、`Shared/Services/APIClient.swift`、`Shared/Services/{DocumentSelectionCoordinator,ArtifactOpenCoordinator}.swift`
- 测试：`service/document_share_repo_test.go`、`service/artifact_repo_test.go`、`controller/{handlers_batch,artifact,artifact_full}_test.go`
- 预览：`docs/design/message-share-offline/mockup.html`；图在 `.opencode/html/message-share-offline/`（gitignored）

## 验收

- 旧 `/api/share/messages/:token` 与 `POST .../share-messages` 路由不存在；Web/Swift 分享入口消失，`/s/messages/:token` 显示下线提示页且不请求后端。
- 文档/灵阅新分享 30 天有效；把过期时间改到过去后公开页/分享图 404、owner 查询按未分享、重新分享生成新 token 且旧 token 不复活；历史无过期时间的分享按失效处理。
- `make ci`、`make ci-frontend`、`swift test`、macOS/iOS `swiftc -typecheck` 通过。

## AGENTS.md 影响

- 数据模型 / API 表：`/api/share/messages/:token` 与 `POST /api/conversations/:id/share-messages` 已移除；公开分享只剩 `/api/share/:token`（文档）与 `/api/share/artifacts/:token`（灵阅）；文档/灵阅分享 token 30 天过期（`artifacts.share_token_expires_at` 新列）。
- 客户端（client/）：Swift 消息分享入口/选择态/结果弹窗与 `APIClient.createMessageShare` 已删除；文档/灵阅分享 toast 标 30 天有效。
- 数据模型：`message_shares` 表与 `MessageShare` 模型保留（历史数据，随会话级联/无痕销毁清理）。
