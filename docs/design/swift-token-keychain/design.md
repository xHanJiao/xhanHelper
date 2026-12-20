# Swift 云端登录 token 迁 Keychain

估算（开工）：6 面 / 1 缝 / 1 次真机往返 / 0 个待拍决定 · ~1–2h
估算（定稿）：5 面 / 1 缝（真机 Keychain ACL / 签名行为只能 Xcode 实测）/ 1 次真机往返 / 0 个待拍决定 · ~1–2h

## 问题

`client/xHelper/xHelper/Shared/Services/DeviceManager.swift` 把 Swift 云端登录 token 明文存在 UserDefaults（`xhan_user_token`）。
macOS 上 app 未沙箱，UserDefaults plist 同用户下任何进程 / 脚本可读；iOS 上未加密备份里也是明文。
Web 端已收进 HttpOnly Cookie，Swift 端是认证链上的短板。

## 方案

- **`LocalKeychain` 扩到双平台**：去掉 `#if os(macOS)` 包裹，复用同一套 `SecItem` 封装；新增 `cloudTokenDev` / `cloudTokenProd` 两个 account 与 `cloudTokenAccount`（按 `LocalPaths.isDev` 选）。service 名沿用 `xhanx.cn.xHelperMac.local`（勿改：macOS 本地密钥 / 本地 token 已存在该 service 下）。
- **新增 `CloudTokenStore`**（`Shared/Services/CloudTokenStore.swift`，纯逻辑，Keychain / 旧值 / 日志全部注入）：只暴露 `load() -> String?`、`save(_:)`、`clear()`。迁移与失败规则集中在这里，SwiftPM 单测用内存假后端，不碰真实钥匙串。
- **`DeviceManager` 只换存储**：启动读、登录 / 注册写、登出 / 401 删三处改调 `CloudTokenStore`；网络流程、登录 UI / 流程、其它 UserDefaults 键（userId / username / deviceID 等）不动。唯一视图侧改动：`LoginView`（iOS）与 `LoginMacView`（macOS）挂 `onAppear` / `scenePhase` 生命周期钩子调用 `verifySessionOnForeground()`，作为钥匙串瞬时读失败（`failed` 且 token 为空）的重试触发点（`ContentView` 只在已登录时挂载，登录页必须自己触发）。
- **测试实例口径**：`LocalPaths.instanceSlug != nil` 时走 `legacyOnly`（直接读写 UserDefaults），避免 `dev_auth.py` 每轮注入的新 token 和上一轮留在 Keychain 的旧 token 打架（同 `LocalSecretsStore` 的测试实例口径）。

## 迁移与失败规则

| 场景 | 行为 |
|---|---|
| Keychain 有值（非空） | 以 Keychain 为准；若存在旧 UserDefaults 值则删旧键 |
| Keychain 无值 + 旧 UserDefaults 有值 | 写入 Keychain；写成功才删旧键并返回 token |
| Keychain 写失败（迁移时） | 打告警；保留旧 UserDefaults 值并返回它（本次仍可用，下次启动重试） |
| Keychain 读 `denied` / `failed` | 打告警；不写不删；有旧值用旧值兜底，没有则返回 nil（不清 Keychain 项）。`failed` 且无旧值标记可重试，`LoginView` / `LoginMacView` 的 `onAppear` 与 `scenePhase == .active` 会调 `verifySessionOnForeground()`，按 5 分钟节流重读一次（`denied` 不自动重弹授权） |
| 登录 / 注册 `save` | 写 Keychain，成功则清旧键；写失败打告警并降级写 UserDefaults（本次可用，下次启动重试迁移）；空 token 拒写并告警 |
| 登出 / 401 `clear` | 删 Keychain 项 + 删旧键；删除失败打告警但不阻断旧键清理 |

## 测试

- SwiftPM 单测 `Tests/CloudTokenStoreCoreTests`：全新、迁移幂等、Keychain 优先并清旧键、空值忽略、读 denied/failed 兜底与不清旧值、failed 可重试标记、迁移写失败保留旧值下次重试、save 成功/失败降级/空 token、clear 清两处及删除失败、删除 notFound 归一、legacyOnly 模式。
- `swift test` + macOS / iOS `xcrun swiftc -typecheck`（真机编译由用户 Xcode ⌘B）。
- 手工真机清单见交付消息（旧版登录态覆盖升级、重开、登出、401、连续重编 ACL 提示、dev/prod 隔离、iOS 覆盖安装 / 卸载重装、uitest 回归）。
- 测试实例走 `legacyOnly` 的分支由 uitest 登录 / 登出用例覆盖（`dev_auth.py` 注入 UserDefaults token）。
- iOS 卸载重装口径：Keychain 项不随卸载清除，重装后 `load()` 命中旧 token 会自动恢复会话；`userId` / `username` 等 UserDefaults 元数据已随卸载丢失（设置页可能显示空），属已接受的降级，需重新登录补回元数据，不做额外清除逻辑。

## 不做

- 不改本地后端密钥 / 本地 token 的存储逻辑。
- 不加生物识别 ACL、不做通用凭据协议 / 多后端抽象。
- 不动服务端 token 刷新语义、登录接口与登录 UI / 表单流程（仅在两个登录视图挂生命周期钩子触发上面的重试）。

## AGENTS.md 影响

- 客户端（client/）约定：Swift 云端登录 token 存 Keychain（`CloudTokenStore`，旧 `xhan_user_token` 自动迁移；测试实例走 UserDefaults），`LocalKeychain` 已双平台编译。
- UI 预览与设计 token：无需变更。
