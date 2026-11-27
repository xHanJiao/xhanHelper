# 077 · 原生 macOS 语音：麦克风被系统打断后静默失聪

**日期**：2026-11-26
**影响面**：macOS 客户端（`client/xHelper`）。连续对话、长按说话、全局热键共用
`VoiceAudioEngine.shared`，三条都受影响；iPhone 走 PWA，不涉及原生语音入口。

## 现象

切耳机 / 合盖再唤醒 / 换音频设备之后，录音还在「进行」，但：

- 波形不动，日志里 `capture stats: buffers` 不涨；
- 界面照常显示「听」，没有任何提示；
- 说完松手识别为空，或只有前半句；
- 日志只有一行 `engine config changed: running=false capturing=true`，之后没有任何恢复动作。

## 根因

1. `AVAudioEngineConfigurationChange` 只打日志，不自停重建（`docs/bugs/063` 的「已知未修」）。
2. 采集看门狗只在开录后 2 秒看一次 `buffers == 0`，且**只写日志**：录到一半死掉没人发现。
3. `inputVPIO` / `outputVPIO` 是只增不减的缓存标记：设备被系统换掉后标记仍是 true，
   下次重建会跳过 VPIO 重开（表现为引擎起来了但 AEC 没重开，或租约以为在采、tap 已停）。
4. 服务层没有任何「零帧」判据：提示都挂在异常/回调上（权限、转换失败、busy），
   「tap 在出帧但全是 0 / 干脆不出帧」这条路完全静默。

## 修法

1. 引擎加 1 秒一跳的采集健康监控（`stallTimer`）：静音也有 tap 帧，连续 2 秒没新 buffer →
   先 `onStalled`（界面变红）+ 就地 `rebuildCapture()`（重开 VPIO、按新采样率重建 converter、
   重装 tap、重启引擎）；重建后 2 秒还没帧 → `onError` 让上层收口，别让人继续说给空气听。
   「本次停顿已重建」要**连续健康出帧 5 秒**才复位：同一次采集里再切设备还能自愈，
   掉线抖动的设备（挤进一帧又死）不会被单帧骗成无限重建。
2. `AVAudioEngineConfigurationChange`：采集中、**本段已出过帧**、且距上次重建 > 2 秒 → 直接重建；
   空闲且引擎已停 → 清掉 VPIO 缓存标记，下次开图重开。开录初期开 VPIO 自己也会发这条通知，
   此时还没出帧就先不重建（交给 1 秒监控），免得把开头的音吞掉（docs/bugs/057 那类）。
3. `tapInstalled` / `rebuilding` / 2 秒冷却：防 `removeTap` 打在没 tap 的 bus 上、
   防重建自身触发的配置变更回环。
4. 引擎回调新增 `onStalled`（非致命）：服务层发布 `isMicStalled`，波形变红；
   收到下一帧电平自动复位，重连失败仍走原有 `fail` 收口 + toast。
5. 重建要停引擎，会连带丢掉正在播的 TTS：先把播放按「被抢占」收尾（作废代次、回调
   `interrupted=true`），否则上层 `isSpeaking` 挂死、麦克风门永远关着，等于再次静默失聪。
6. `VoiceWaveLine` / `VoiceHUDContent` 增加 `stalled` 红态（语音条与全局热键浮层同步）。

## 验收

- 播放/录音中切耳机：日志 `engine config changed` → `capture rebuild` → `capture rebuilt`，
  这一轮后面说的话还在。
- 合盖再唤醒后继续说：同上；真恢复不了则 2 秒内波形变红、4 秒内报「麦克风没有声音了」并结束本轮。
- 正常静音按住想 3 秒：不误报（静音也有帧）。
- 全链路回归：连续对话 / 长按说话 / 全局热键 / 播报期打断。

## 已知未覆盖

- TTS 播放被引擎重建打断的那一轮按「被抢占」收尾（停止朗读），不从头补播。
- 原生语音入口只在 macOS；iPhone 走 PWA（见 `docs/bugs/076`）。

## 影响文件

- `client/xHelper/xHelper/Shared/Services/VoiceAudioEngine.swift`
- `client/xHelper/xHelper/Shared/Services/VoiceChatService.swift`
- `client/xHelper/xHelper/Shared/Services/AppShortcutBridge.swift`
- `client/xHelper/xHelper/Shared/Services/VoiceHotKeyController.swift`
- `client/xHelper/xHelper/Shared/Views/VoiceOrbView.swift`
- `client/xHelper/xHelper/Shared/Views/VoiceHUD.swift`
- `client/xHelper/xHelper/Shared/Views/ChatView.swift`
- `client/xHelper/scripts/voice-capture-probe.swift`（`onStalled` 打一行）

## 补充（2026-11-27 真机反馈：蓝牙耳机没电）

**现象**：蓝牙耳机连着但没电，系统仍把它当默认输入 →
`capture start failed: … 错误-10875` / `capture failed: 没有可用的麦克风输入`，
提示只报「没有可用的麦克风输入」，看不出是耳机的问题；摘下来也不会立刻恢复
（「摘下」不等于断开，系统要等设备掉线/超时才切回内置麦）。

**处置**：输入格式无效时不再抛裸错误，改为 `VoiceAudioEngineError.inputUnavailable(device:)`，
用 CoreAudio 读当前默认输入设备名，提示「输入设备「AirPods」不可用（可能没电、被占用或已断开），
请在系统设置 → 声音 → 输入里切回内置麦克风再试」；`startEngineIfNeeded` 起不来时也带上当前输入设备名。

**继续测试的临时操作**：系统设置 → 声音 → 输入 → 选「MacBook Air 麦克风」（或先在蓝牙里断开耳机）。
