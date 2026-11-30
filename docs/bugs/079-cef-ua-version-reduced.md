# 079 · CEF 的 UA 版本形态不对（+ Accept-Language 不跟系统）

## 问题表现

CEF 标签页的 UA 是 `Mozilla/5.0 … Chrome/156.0.8078.88 Safari/537.36`，且 `Accept-Language` 恒为 `en-US,en`（系统是 zh-CN）。用户反馈 CEF 下进抖音偶尔会被拦验证码，以前 WKWebView（Safari UA）不会。

## 根因

1. **UA 版本没有做 reduction**。Chrome 101 起，UA 字符串里的 Chrome 版本只报 `major.0.0.0`；完整版本（`156.0.8078.88`）只出现在 UA-CH 的 `sec-ch-ua-full-version-list` / `navigator.userAgentData.getHighEntropyValues()` 里。`CefDisguise.h::UserAgent()` 直接拼了 `ChromeVersion()`，发出的是任何真 Chrome 都不会产生的形态；`cef-regression.sh` 又把这条错误形态写成了 PASS 断言，所以一直没暴露。
2. **CEF 的 `accept_language_list` 默认是 `en-US`，不跟系统**。真 Chrome 在同机上是 `zh-CN,zh`（`navigator.languages` 也是 `["zh-CN","zh"]`），中文系统 + 国内站点上这是一层额外的异常信号。

实测对照（同机，`--cef-probe` + 真 Chrome 158 CDP）：

| 项 | 修复前 CEF | 真 Chrome |
|---|---|---|
| UA | `Chrome/156.0.8078.88` | `Chrome/158.0.0.0` |
| Accept-Language / languages | `en-US,en` | `zh-CN,zh` |

## 方案

- `CefDisguise.h::UserAgent()` 只用 `Major()` 拼 `major.0.0.0`；`ChromeVersion()` 继续给 `fullVersionList` / `uaFullVersion` 用。
- 新增 `CefDisguise.h::AcceptLanguageList()`：取 `NSLocale.preferredLanguages` 首选，去掉 script 子标签（`zh-Hans-CN` → `zh-CN`），补基础语言（`zh-CN,zh`），在 `CefBridge.mm` 设给 `CefSettings.accept_language_list`。**设置值只给语言码，不能带 q 值**——CEF 的契约是语言码列表，请求头的 `;q=0.9` 由 CEF 生成时自己补（评审时踩过：带 q 会把 `navigator.languages` 污染成 `["zh-CN","zh;q=0.9"]`）。
- 探针加 `navigator.language/languages`；`cef-regression.sh` 断言 UA 精简形态、`Accept-Language` 与 `navigator.languages` 一致、且跟随系统首选语言（期望值用同样的规则算）。

## 回归 / 复发防线

- `scripts/cef-regression.sh` 每次升级 CEF / 改伪装后必跑；UA 精简形态这条就是钉 `ChromeVersion()` 被误用回 UA 的。
- 语言跟随系统只能在真机构建后用探针验，`settings.accept_language_list` 删掉时脚本会红。
- 抖音验证码不列为验收：风控还看 IP / 登录态 / cookie，UA 只是其中一层。
- 后续 UA-CH / Intl / `window.chrome` 的残差见 `docs/bugs/080-cef-fingerprint-residuals.md`。
