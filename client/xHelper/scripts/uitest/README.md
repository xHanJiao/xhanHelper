# 后台 UI 驱动探针（P0a）

对比 **Peekaboo** 与 **agent-desktop** 在 macOS 上后台驱动 xhanHelper 的能力：
不抢前台、不动鼠标、能点 SwiftUI 按钮、能截窗口图。结论用于决定后续测试底座用哪个。

> 这是 P0a 探针，不是最终测试框架。最终框架的协议与安全边界见
> `docs/design/mac-apps/browser-uitest-harness/design.md`。

## 前置

- xhanHelper 已在运行，**右侧栏浏览器已打开**，当前是 http(s) 页面（引擎切换按钮才可用）。
- 如果同时开了 release + Debug（同名 App），用 `--pid` 指定目标；探针不会猜实例。
- 宿主进程（Terminal / OpenCode）已有 **辅助功能** 与 **屏幕录制** 权限。
- 安装两个工具：
  ```bash
  npm install -g agent-desktop
  npm install -g @steipete/peekaboo
  ```
  Peekaboo 也可以走 `brew install openclaw/tap/peekaboo`（本机 GitHub 不通时 npm 更快）。

## 运行

```bash
# 仓库根目录
python3 client/xHelper/scripts/uitest/probe_background.py --dry-run   # 只检查环境
python3 client/xHelper/scripts/uitest/probe_background.py            # 双工具对比
python3 client/xHelper/scripts/uitest/probe_background.py --pid 74136 # 指定 Debug 实例
python3 client/xHelper/scripts/uitest/probe_background.py --tool peekaboo
python3 client/xHelper/scripts/uitest/probe_background.py --include-menu  # 会抢前台
python3 client/xHelper/scripts/uitest/probe_background.py --self-test     # 纯逻辑自检
```

输出默认在 `.opencode/html/uitest-probe/<时间戳>/`（已 gitignore）：

- `report.html` — 带浅/深色与字号切换的阅读报告（截图已内嵌）
- `report.md` / `report.json` — 同一份数据
- `*-window.png`、`menu-open.png` — 证据截图
- `*-click.json` — 工具的原始 click 载荷（排查用）

## 多实例（P0a.5）

一个 worktree = 一个实例：Debug bundle id 后缀、数据根、端口、CEF 缓存、偏好域都独立。

```bash
# 构建 + 后台启动；首次会复制共享 SwiftPM 缓存
client/xHelper/scripts/uitest/build_instance.sh uitest-probe --launch
```

- 实测（本机 8GB M1）：冷 DerivedData 89s、no-op 7s、改 Swift 21–26s、改 `.mm` 12s、
  后端打包 10s。构建加 `-disableAutomaticPackageResolution` + 共享 `SourcePackages`，
  本机 GitHub 不通也能离线构建。
- 后端产物缺失/过期才重打；缺 `front-end/node_modules` 会明确报错并给 symlink / `npm ci` 提示。
- 实例清单：`.opencode/uitest/instances/<slug>.json`（commit、app、bundle id、实际 pid/端口）。
- 数据：`~/Library/Application Support/xhanHelper-dev-<slug>`（DB/CEF/图片/埋点）；
  日志：`~/Library/Logs/xhanHelper-dev-<slug>`；偏好：`xhanx.cn.xHelperMac.dev.<slug>`。
- 测试实例强制走自己的本地后端；不读 Keychain（token/密钥用测试值），CEF 加
  `--use-mock-keychain` —— 不会弹「Chromium Safe Storage」系统授权框。
- `open -g` 不会创建窗口：脚本正常启动，4–8s 内把前台还原成原 App。启动瞬间会闪一次前台。

跨 worktree 锁（stdlib `fcntl`，无第三方依赖）：

```bash
python3 client/xHelper/scripts/uitest/locks.py run build -- xcodebuild ...
python3 client/xHelper/scripts/uitest/locks.py run focus -- <菜单/对话框用例>
python3 client/xHelper/scripts/uitest/locks.py sem 2 -- pytest -n 2
python3 client/xHelper/scripts/uitest/locks.py self-test
```

锁目录 `~/Library/Caches/xhanHelper-uitest/locks`；命名约定 `build` / `instance:<slug>` /
`focus` / `mouse`。已知：CEF 面板刚打开时 agent-desktop 的全局窗口清单可能短暂不稳定
（`TIMEOUT`，`global_window_inventory_unstable`），等 2–3s 重试一次即可。

## 它做什么

默认只做一组 **可逆** 动作，每个工具各跑一遍：

1. 读 AX 树，找到引擎切换按钮（help 文案以 `当前：` 开头）。
2. 后台点一下（CEF ↔ WK）。App 会**新开并激活**一个 tab，原 tab 不动。
3. 等新 tab 的 help 文案变化；状态一变化就记下这颗 tab 关闭按钮的坐标（Peekaboo 再叠加标题）。
4. 只关掉**刚新开的那个 tab**：之后只关坐标 ±2 且标题匹配的唯一一颗，找不到/多个/关不掉都停手，
   绝不按“最右侧”猜。关后核对这颗已消失。agent 点在窗口边缘被裁掉的按钮会失败，
   脚本用 Peekaboo 兜底收尾（报告里标 `cleanup_fallback`）。
5. 记录前台 App、鼠标位置、进程数 / RSS / CPU，再截一张窗口图（清理后的状态；
   切换证据在 `report.json` 的 click / wait_samples 里）。
6. 每跑完一个工具就恢复一次站点引擎偏好；全部结束再兜底恢复一次。

`--include-menu` 额外把窗口缩到 980pt 宽，让顶栏出现 `⋯`：

- agent-desktop：点 `⋯` 预期 `POLICY_DENIED`（headless 不允许打开菜单）。
- Peekaboo：实测可以后台打开菜单，且**前台仍是原 App**（Debug 复跑，OpenCode 未变）。
  关闭优先用后台 Escape，被拒才前台 Escape，之后把原前台 App 还回去。
- 菜单证据用 `screencapture -l <window>`，因为 `peekaboo see --path` 的窗口截图不含 popup。

## 安全边界

- **不启动 App**；只操作已在运行的实例。
- 引擎切换会按 App 既有逻辑写站点引擎偏好。脚本在开跑前快照 `xhan_engine_preferences_{prod,dev}`，
  结束时用 `defaults write/delete` 恢复并回读校验。
- 每次点击都由脚本自己触发；不启动 App、不杀进程、不改数据库。
- 菜单测试会打开真实菜单，可能抢前台；默认关闭。
- 如果测试期间有人动电脑，前台/鼠标检查记为 ⚠️（warn），不误判成工具问题。

## 已知限制（实测）

- **agent-desktop 拒绝后台键盘**：`press cmd+w` 报 `ACTION_FAILED`（窗口不持有键盘焦点，
  需要 `--headed`）。所以后台关 tab / 按 Escape 只能靠点按钮。
- **agent-desktop 拒绝会弹菜单的控件**：`⋯` 直接 `POLICY_DENIED`。这是它的安全策略，不是 bug。
- **agent-desktop 的 snapshot 不带 `help`**：引擎状态只能靠按钮的 `name`
  （`地球仪键` = CEF，`Safari浏览器` = compat），无法按 tooltip 区分两个地球仪按钮。
- **agent-desktop 在窗口边缘点不到被裁掉的控件**：Debug 窗口 1379pt 时曾出现新 tab 关闭按钮
  x=1391.5 被裁、agent 点击无效；脚本用 Peekaboo 兜底关掉（`cleanup_fallback=peekaboo`）。
  无人干扰复测时 agent 自己关成功，说明与窗口宽度/裁切有关，兜底仍保留。
- **Peekaboo 的 AXPress 可能「返回成功但没执行」**：脚本会记录 click 载荷、等待状态变化；
  失败时把原始载荷留在 `*-click.json` 里，方便对照。首轮曾把「兼容模式的 help 也含主引擎」
  误判成 CEF，已修（按 `当前：` 前缀判断）；Debug 复跑两个工具都 PASS。
- 偏好是走 `defaults` 改文件 + 回读校验；运行中的 App 走 cfprefsd，理论上仍可能晚一步
  覆盖。真发现恢复失败，用 App 设置页的「清除站点内核偏好」兜底，再重启 App。
- 屏幕锁定 / 显示器休眠时，AX 与窗口截图都会失效（`CGSSessionScreenIsLocked=true`）。
  跑探针前先唤醒并保持屏幕常亮（`caffeinate -dims`）。
- 菜单是否真的打开，以 `screencapture -l` 的 `menu-open.png` 为主证据（能拍到 popup）；
  脚本另外对比 `agent-desktop snapshot --surface menu|popover` 的前后差异（`menu_surfaces`），
  但 popup 不一定出现在这两个 surface 里，所以该对比是 info，不作为门槛。P0b 用 bridge 的
  `state` 直接读菜单/面板状态，不靠截图猜。
