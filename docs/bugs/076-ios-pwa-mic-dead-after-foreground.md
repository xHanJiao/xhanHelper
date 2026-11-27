# 076 · iOS PWA 切后台回来，长按麦克风空录（波形不动、说完才发现）

**日期**：2026-11-26
**影响面**：网页端 / PWA（`front-end/`）。语音条「长按说话」与输入卡「按住说话」共用
`beginHoldCapture`，两条都受影响；用户报的场景是收起输入卡后用底部麦克风按住说。
iOS Safari / PWA 必现（只要切 app / 锁屏再回来），桌面不受影响。

## 现象

切到别的 app（或锁屏）几秒再回来，第一次长按麦克风：

- 状态栏橙色录音点亮着，手指也按着，但**波形一动不动**；
- 说完松手什么也不出（或只有一句「说话时间太短」）；
- 顶部闪过一丝「麦克风好像没工作，松手后再按一次」，不留意就漏了；
- **再按一次就好了**，所以看起来像「偶现」。

## 根因

`holdCtx` 是跨次复用的（`ensureHoldGraph`），且**不看 `state`**：

1. 切后台时 iOS 重配 audio session，把还挂着的 `AudioContext` 打成 `interrupted`
   （Safari 专有状态）。`resume()` 救不回来（`docs/bugs/071` 已经记过同一机制）。
2. 回前台 `ChatView.onVisibilityChange` 只取消「正在录的那一段」、做数据 `resumeOrSync()`，
   **没有丢图**。于是回来后第一次长按复用的就是那张死图。
3. 死图的 `getUserMedia` 照样成功、橙点照样亮，但 `AudioWorklet` 不跑 → 零帧。波形是直线，
   和「安静没说话」长得一样。
4. 松手时一帧都没有才走「capture stalled」→ `resetHoldGraph()`，**恢复动作比用户晚一步**，
   所以表现为「松手后再按一次」。

同源的两条岔路：缓存图是 `suspended` 时，`ctx.resume()` 写在 `await ensureHoldWorklet(ctx)`
之后，已不在手势任务里，可能凝住；回前台后 `getUserMedia` 偶尔给出已 `mute/ended` 的 track，
之前没有任何监听。连续对话档的 `audioCtx` 同样只在退出/出错时释放，回前台会静默失聪，
只有 30 秒空闲收口用「30 秒没有听到说话」兜底。

## 修法

1. `ensureHoldGraph()` 按 `graphAction(state)` 处置：`interrupted/closed` → 丢掉并在本次
   `pointerdown` 手势里重建；`suspended` → 当场 `resume()`（仍在手势任务内）。
2. 回前台调 `resetMicGraph()`：不在录音时丢掉长按图；连续档 `audioCtx` 已不在 `running`
   （`interrupted`/`suspended`/`closed`）就直接收口并提示「请重新点麦克风」（没有手势可 resume、
   也没有帧心跳），1 秒空闲心跳里同样兜底，覆盖来电/Siri 这类不触发 `visibilitychange` 的打断。
   连续档另有帧心跳：`handleWorkletMessage` 记 `lastChunkAt`，1 秒一跳、连续 5 秒没有采集包
   （设备仍报 `running` 但不出帧）也收口并明确提示。
3. 更早发现：`holdCtx.onstatechange`（变 `interrupted/closed`）与 `track.onmute/onended`
   直接判定死麦，不等 0.8 秒心跳；但事件驱动只置红态，toast 交给 0.8 秒心跳确认后才发，
   避免起录瞬间的会话重配（几十毫秒后帧就到）误报。
4. 反馈升级：0.8 秒零帧只把提示条变红（「麦克风没工作，松手重按」），2.5 秒仍零帧自动收掉
   本次录音并放开麦克风；松手时零帧**一律**报「没录到音」，不再因为看门狗提示过就静默丢弃。
5. 心跳后来才起来（重建图慢了几百毫秒）会撤销红态，避免误报。

## 验收

- iPhone PWA：切 app / 锁屏几秒 → 回来第一次长按就有波形，重复 10 次；日志出现
  `hold ctx interrupted, rebuilding`（新增），不应再出现「第一下空录」。
- 录音中接电话 / 喊 Siri：提示条 0.8 秒内变红；继续按住到 2.5 秒自动收口并弹 error。
- 安静按住想 3 秒不说话：不误报（静音也有心跳帧）。
- 桌面 Chrome：录音中切 tab 不取消、不误报。
- 连续档：开会话 → 切后台 5 秒 → 回来提示重新开麦，不再假「听」。

## 影响文件

- `front-end/src/composables/useVoiceChat.js`
- `front-end/src/views/ChatView.vue`
- `front-end/src/utils/audioGraph.js`（新，纯函数 + 单测）
