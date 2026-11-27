# 078 · CEF 消息泵停摆：页面全部白屏、浏览器建不出来

**日期**：2026-11-27
**影响面**：macOS 客户端 CEF 引擎（主引擎）。WK 兼容引擎不受影响；重启 app 才能恢复。

## 现象

- 用了一段时间后，所有 CEF 标签都打不开：白屏，或 agent 报「浏览器未创建」。
- 同一台机器切 WK / Safari 完全正常；CEF 的 network service、renderer 进程都还活着。
- CEF 自己的 `Default/History` 里没有新记录；`chrome_debug.log` 干净，没有崩溃。
- 重启 app 立刻恢复，所以长期被当成「偶发」。

这次的时间线：app 从 11-26 08:27 起连续运行约 28 小时，经历 **145 次睡眠/唤醒**；
最后一次 CEF 浏览器创建于 11-26 22:58:44（`data:text/html` 占位页），23:18 起开始报
「浏览器未创建」，到 11-27 白天仍无任何新导航。网络 / DNS / 代理 / profile / CEF 二进制
均已用独立探针排除（同一份 framework + 同一份 profile 副本能正常加载百度）。

## 根因

`external_message_pump = true` 本身没错，错在**只靠回调驱动**：

1. `XHCefBrowserProcessHandler::OnScheduleMessagePumpWork` 收到通知后，只装一个
   **一次性** `NSTimer`，timer 里循环调 `CefDoMessageLoopWork()` 若干次；timer 烧完就没了。
2. CEF 的 `MessagePumpExternal::Run()` 每轮最多跑 10ms：

   ```cpp
   if (delta.InSecondsF() > max_time_slice_) {
     break;   // 这里没有 ScheduleWork()
   }
   ```

   如果 break 时 `DoWork()` 还有 `more_immediate_work = true`，CEF 不会重新通知宿主。
3. 更关键的是：`MessagePumpExternal::Run()` break 时不会重新 `ScheduleWork()`；
   如果之后没有新的跨线程任务来触发一次 `ScheduleWork()`，UI 线程队列就再也没人
   drain。（CEF 156 实测。早期怀疑的 `WorkDeduplicator` 在 master 的
   `MessagePumpExternal::ScheduleWork()` 里查不到，不再作为排查依据。）
4. 于是 UI 线程队列里还有任务（例如 `CreateBrowser` 排进来的那一条），但再也没有人调
   `CefDoMessageLoopWork()` 去 drain。network / renderer 是独立进程，所以「进程都在、页面不动」。

CEF 的约定是：**即使没有任何回调，宿主也要定期泵**（`cefclient` 的 external pump 同样有
周期驱动）。旧的「一次调度循环 100 次」只是在掩盖「单次泵处理不完一波任务」，没有解决
「之后没人再来泵」——所以它能在启动时把页面推出来，却挡不住运行中某次时间片边界后的永久停摆。

> 源码对照：CEF 的 `libcef/browser/main_runner.cc` 里，`CefMainRunner::DoMessageLoopWork()`
> 就是 `base::RunLoop run_loop; run_loop.RunUntilIdle();`。`MessagePumpExternal` 的 10ms
> 时间片在 Chromium `base/message_loop/` 中（CEF 二进制内置），本次按 156 的行为实测复现。

## 修法

1. `CefInitialize` 成功后起一个常驻的 **33ms repeating `NSTimer`**（`NSRunLoopCommonModes`，
   tolerance 5ms），无条件调 `CefDoMessageLoopWork()`。33ms ≈ 30Hz，输入延迟够低，又比 60Hz
   省一半唤醒。
2. `OnScheduleMessagePumpWork(delay_ms)` 只保留 `delay_ms <= 0` 的「立刻补一拍」路径，用来
   降低输入延迟；正延迟交给心跳覆盖（最多晚 33ms），不再装一次性 timer。
3. 加 `g_pumping` 防重入：CEF 禁止在 `CefDoMessageLoopWork()` 的调用栈里再泵一次。
4. 把每拍 100 次的循环收成「最多 4 拍 + 5ms 预算」：`CefDoMessageLoopWork` 内部是
   `base::RunLoop::RunUntilIdle`，但 `MessagePumpExternal` 每轮最多跑 10ms 就 break；
   单拍要 10ms 时只补 1 拍，快返回时最多补 4 拍。旧的 100 次在负载高时能把主线程钉住
   约 1s，5ms 预算把最坏情况压到一拍的量级，剩下的交给 33ms 心跳继续推进。

同批补的三处硬化（都不是本次白屏的根因，但会让下一次故障更难查）：

- `OnRenderProcessTerminated`：renderer 被 OOM/信号杀掉时收尾 loading，走 tab 错误页 +
  「重试」，agent 正在等的那次加载立即失败，不再干等超时。
- `OnLoadError`：把 `errorCode / errorText / failedUrl` 传给 Swift（`loadDidFail`），错误页
  从「加载失败」变成 `加载失败：net::ERR_NAME_NOT_RESOLVED` 这类可定位的文案。
- `reload()`：browser 还没建出来时回退成重发 `_startURL`，错误页上的「重试」不再是空按钮。

## 验收

- 真机冷启动：CEF 标签打开百度 / 维基，`Default/History` 有记录。
- 合盖 > 1 分钟再唤醒：已有 CEF 标签 `reload` 正常，新开 CEF 标签也能加载。
- `client/xHelper/scripts/cef-regression.sh` 通过（探针 17/17：14 项伪装 + H.264/AAC/MSE）。
- 空闲 5 分钟 Activity Monitor 看 CPU：不应持续高于个位数百分比；超标就把心跳降到 100ms。
- 断网 / 访问不存在的域名：错误页显示具体的 `net::ERR_*`，不再是笼统的「加载失败」。
- `kill -9` 一个 CEF renderer：tab 出现「渲染进程崩溃」错误页，点「重试」能重新加载。
