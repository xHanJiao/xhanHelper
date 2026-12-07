# 输入框发送历史召回（macOS）

## 要解决什么

输入框里想改发上一条消息，只能重新打一遍。macOS 客户端（普通输入胶囊 + 全屏输入）
支持裸 `↑` / `↓` 召回本机最近发送的 50 条文字，行为对齐 opencode 的 prompt history。

## 交互

- **↑**：草稿为空、或光标在全文开头（无选区）时进入历史，填最新一条；已在历史里继续往旧走，到头停住。
- **↓**：只在浏览历史时接管；回到最新一条再按一次，还原进入前的草稿（可能是空）。
- 不接管、原样放行：带 `⌘/⌥/⇧/⌃` 的方向键、输入法组词中、已有待发图片时。
- 回填后光标落到末尾；发送 / 清空 / 切换会话 / 新会话时退出浏览状态。
- 只记录从输入框发出的文字（含流式中排队、语音转写后按 Enter 确认的那条）。纯语音直发（C 模式/长按）与接力等系统 prompt 不记。
- 普通输入胶囊和全屏输入共用同一份草稿与同一套按键处理；PiP 复用 `ChatView`，自动生效。

## 存储

`PromptHistoryStore`：UserDefaults key `xhan_prompt_history`，字符串数组、最新在前、最多 50 条；
空串跳过；相同内容只保留一份（再次发送时移到最前）。跨会话、重启保留。

`PromptHistoryNavigator`：纯状态机（未浏览 / 第 N 条 / 进入前草稿），不依赖 AppKit，供 `swift test` 覆盖。

## 接线

| 文件 | 改动 |
|---|---|
| `Shared/Services/PromptHistory.swift` | Store + Navigator |
| `ChatViewModel.swift` | `sendDraft` 记录；`navigatePromptHistory(up:atDocumentStart:)`；清空/加载会话/新会话复位 |
| `InputBar.swift` / `ExpandedComposer.swift` | `.onKeyPress(.upArrow/.downArrow)`、IME/修饰键闸门、光标开头判定与回填后移末尾 |
| `ChatView.swift` | 两处输入面接同一闭包；`clearDraft` 复位 |
| `xHelperMac/ShortcutGuideView.swift` | 聊天输入组补 ↑/↓ 两行 |
| `Package.swift` + `Tests/PromptHistoryCoreTests/` | 纯逻辑单测 |

## 测试

- `swift test`：Store（最新在前 / 去重 / 空串 / 50 条上限 / 持久化）与 Navigator
  （进入条件 / 到头停住 / 回草稿 / 复位 / 空历史不接管）。
- UI 门：`test_native_07_prompt_history` —— 发送一条唯一标记 → 清空 → 真键盘 ↑ 召回 → ↓ 回空草稿；
  计入 `baseline/suite.json`，属于侵入档（需要窗口在前台）。
- 真机：↑/↓、多行编辑、输入法组词、带图附件不接管。

## 已知边界

- SwiftUI `TextEditor` 的 `.onKeyPress` 截方向键依赖宿主实现；真机若截不到，退化方案是在
  `ChatView` 装 `NSEvent` keyDown 监听（用 `ChatInputFocus.isFocused` 判定聊天输入聚焦）。
- 浏览历史时编辑召回内容再按 ↑/↓ 会丢弃这次编辑（与 shell 一致）。
- 光标「在全文开头」只在 `NSTextView` 无选区且 `location == 0` 时成立；单行草稿光标在中间时
  第一次 ↑ 只把光标移到行首，第二次才召回。

## AGENTS.md 影响

- 客户端 · UI 改动验收：native UI 用例 6→8（本轮并入页面全屏 + 输入框历史召回），`README.md` 计数同步；
  `AGENTS.md` 的验收门条数（53）需 release 对账。
